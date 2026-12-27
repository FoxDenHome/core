# Security notes

Every root-side feature is listed here with its justification (PLAN.md §11 rule 6).

## Process and privilege layout

| Component | Runs as | Talks to |
|---|---|---|
| `plsrdpd` | `plsrdp` system user, systemd-sandboxed | the network; `/run/plsrdp-helper.sock`; agents via `/run/plsrdp/agent.sock` |
| `plsrdp-helper` (main) | root | accepts on `/run/plsrdp-helper.sock` only |
| `plsrdp-helper --worker` | root, then the PAM session leader | one request on stdin |
| `plsrdp-oauth` (with OAuth only) | `plsrdp-oauth` system user | the OAuth provider's token endpoint; one request on stdin |
| session (`plsrdp-session` → Plasma) | the user | — |
| `plsrdp-agent` | the user (user unit) | connects to `/run/plsrdp/agent.sock`; KWin |
| `plsrdp-pam-hook` | root, inside the display manager's PAM stack (`pam_exec`) | logind; the user's systemd manager |
| `plsrdp-guard` (takeover only) | root, system unit | the console (`/dev/tty0`, one VT); PAM; logind; the display manager over D-Bus |

## plsrdp-helper

**Why root:** PAM authentication (reading shadow through `pam_unix`), `pam_open_session` (pam_systemd registers the session with logind, pam_loginuid writes `loginuid`) and switching to the user (`initgroups`/`setgid`/`setuid`). No other root-side work happens.

**Who can talk to it.** The socket is `root:plsrdp 0660`, so other users cannot connect (tested in `vm-auth`). The helper additionally checks `SO_PEERCRED` and accepts only the `plsrdp` uid, which also rejects root (tested).

**Parsing.** One postcard-encoded `HelperRequest`. The length prefix is checked against an 8 KiB limit before any allocation, and every field is validated (`HelperRequest::validate`: username charset and length, password length and no NUL, OAuth code, verifier and nonce length and printable ASCII, rhost printable ASCII, resolution range) before PAM sees it. The read times out after 10 s.

**One process per request.** The main process only accepts, checks the peer and execs a fresh worker (`/proc/self/exe --worker`, connection on stdin). The worker is single-threaded, so `fork` after PAM is safe, and one request cannot corrupt another's state.

**Secrets.** The password lives in a `Zeroizing` buffer. The PAM conversation copies it into malloc'd memory that PAM frees. The worker's copy is wiped right after `pam_authenticate`, and freed reply buffers are wiped. Passwords are never logged (asserted in `vm-auth` by grepping the journal).

**Order of checks.** Validate → PAM authenticate + account → `allowedUsers` (only after authentication, so the allow-list cannot be probed without a valid password) → per-user lock → logind conflict/reuse rule (docs/spikes/S4.md, with takeover S7) → open session.

**OAuth logins** (`services.plsrdp.oauth`, off by default). Instead of a user name and password, plsrdpd passes on an authorization code, its PKCE verifier and a nonce. The helper never takes plsrdpd's word for who someone is: it has the code redeemed itself, and the user name is the provider's `preferred_username`. A code is single use, so a compromised plsrdpd could use the logins that pass through it (as it could with passwords), but not make one up.
- **The exchange** is done by `plsrdp-oauth`, which the worker starts as the `plsrdp-oauth` user with an empty environment, so no TLS, HTTP or JSON from the network is handled as root. It is not plsrdpd's user, which could otherwise tamper with it. It posts only to the configured HTTPS endpoint (system CAs, no redirects, no proxy), within 15 s, and reads at most 256 KiB.
- **The ID token** comes straight from the token endpoint over verified TLS, which vouches for it (OpenID Connect Core 3.1.3.7, item 6), so its signature is not checked. Issuer, audience, expiry and nonce are.
- **Who may log in:** the name must pass the same check as a typed one (so `alice@example.org` is refused, not shortened), be an existing user, and be in `allowedUsers`. An empty list allows nobody here, unlike with passwords: an account at the provider named like a service account of this machine would otherwise get a session as it.
- **PAM:** the account phase still runs (expired accounts, nologin), and the session is opened as for a password. Only `pam_authenticate` is skipped, as sshd does for public keys. So a user whose password is locked (`!`) can log in, as over SSH.
- **Trust:** whoever controls the provider, or an unlocked browser signed in to it, can log in as the listed users, and with takeover continue their unlocked desktop.

**Takeover** (`conflictPolicy = "takeover"`, docs/spikes/S7.md). Only after all of the above may the helper hand someone the user's desktop that is on the machine's seat: it starts `plsrdp-guard` and waits until the session is off the monitors before it unlocks the session's screen for the remote client. If the guard does not take the seat in time, the login fails and the session stays locked. It refuses when another user's desktop on the seat is in front. A new session goes on the seat only when no other user has a desktop there. Such a session is opened with `XDG_SEAT`/`XDG_VTNR` and without `PAM_RHOST` (logind: `Remote=no`). It starts locked (`kwin_wayland_wrapper --lockscreen`), and the helper waits for the lock screen before it starts the guard and unlocks. If anything fails, the session is terminated.

**root.** uid 0 may only log in when `allowedUsers` names it explicitly; an empty list allows everyone else, not root. The check is on the uid, so another name for uid 0 is refused too.

**Privilege drop.** In the forked child: `setsid`, `initgroups`, `setgid`, `setuid`, verify that real and effective ids changed, reset `SIGPIPE` and the signal mask (Rust ignores `SIGPIPE`, and exec would inherit that), stdin to `/dev/null`, then `execve` with a constructed environment (PAM env plus `HOME`/`USER`/`LOGNAME`/`SHELL`/`PATH`/`PLSRDP_*`).

**No systemd sandboxing, on purpose.** User sessions are descendants of the helper. Namespaces (`ProtectSystem`, `PrivateTmp`, …), `NoNewPrivileges`, seccomp filters and capability bounding sets are inherited across fork/exec and would break the user's session (for example no setuid `sudo`, a read-only `/usr`). Like `login` and `sshd`, the helper runs unsandboxed and stays small instead. `KillMode=process`: workers that hold sessions sit in the session scope and must survive a helper restart.

## plsrdp-pam-hook

**Why root:** it runs inside SDDM's PAM stack (`pam_exec`, account phase), which is root, after `pam_unix` accepted the password typed at the greeter. If the user who just authenticated there (`PAM_USER`) has a plsrdp session, it is ended before SDDM starts their local Plasma: both would run in the same systemd user manager (S4), and a headless session cannot move to the monitors (S6). It stops `graphical-session.target` in that user's manager (Plasma's units are `PartOf` it), terminates their plsrdp sessions with `loginctl terminate-session`, and waits up to 30 s for their KWin and plasmashell to exit. Unsaved work in the remote session is lost, as with any logout; logging in at the machine always wins.

With takeover, a session of `PAM_USER` on the seat that the display manager will not reuse itself (a plsrdp session on the seat, an autologin session) is brought to the front and unlocked instead (the user just typed their password), and the hook exits 1 so the display manager does not start a second Plasma for that user. That is the only case in which it refuses a login, and the user is in their own desktop then.

It touches only sessions of `PAM_USER` (service `plsrdp`, or `*-autologin` on the seat), reads only `PAM_USER`/`PAM_TYPE` and logind (it never sees the password), and serialises with plsrdp-helper through the same per-user lock file. Otherwise it exits 0, also on errors: a broken plsrdp must not lock anyone out of the machine. Errors go to syslog (`journalctl -t plsrdp-pam-hook`). A wrong password never reaches it (tested in `vm-local-login`).

## plsrdp-guard

Only with `conflictPolicy = "takeover"`. While a desktop on the seat is used remotely, it keeps that desktop off the monitors and away from local input (docs/spikes/S7.md).

**Why root:** `VT_LOCKSWITCH`/`VT_UNLOCKSWITCH` need `CAP_SYS_TTY_CONFIG`, checking a password typed at the machine needs PAM (shadow), and handing the seat over needs `loginctl activate`/`unlock-session` on other users' sessions. It is started only by plsrdp-helper (`systemctl start`), after a successful remote login.

**What it does.**
- It puts its own VT in front and locks VT switching. The kernel then refuses every switch: keys, `chvt`, logind, display managers.
- It marks the seat as held (`/run/plsrdp-guard/holding`). Ctrl+Alt+Del starts `plsrdp-ctrl-alt-del.target` (`systemd.ctrlAltDelUnit`), which reboots only without that mark, and `CtrlAltDelBurstAction=none` keeps systemd from force-rebooting on 7 presses. Like the VT lock, the mark survives a crashed guard; only a release removes it.
- It reads a user name and password on its VT, without echo and without signals from the keyboard (no `ISIG`). A failed attempt costs 2 s.
- **Handover:** the right password is accepted only if every desktop it holds belongs to that user. It unlocks switching, activates the session, waits until it is in front and unlocks its screen. If the session does not come to the front, it locks again.
- **Fails closed:** the switch lock is kernel state. If the guard dies or is stopped while it holds desktops, switching stays locked (the unit restarts it, and the new guard adopts its VT). It unlocks only after a handover, or when no desktop is left on the seat (it then gives the seat to the display manager).
- The password lives in a `Zeroizing` buffer and is never logged. Failed attempts are logged with the user name.
- **Recovery** when plsrdp itself is broken: `systemctl stop plsrdp-guard` and `plsrdp-guard --unlock` (root) unlock switching. They are reachable only with root on the machine, for example over SSH.

## plsrdpd

Unprivileged with full systemd hardening (see `nix/module.nix`).

**Rate limiting.** 10 failed authentications per client IP or per username in 15 minutes give 429, even for the correct password. An attempt counts as a failure from the moment it starts and is only taken back once the helper answers with something other than a failed authentication, so many attempts sent at once cannot slip past the limit while PAM is still checking the first ones. At most 16 logins (web and native together) are checked at once; more get 503 rather than a root worker each.

**No password oracle.** A user who authenticates but may not log in (`allowedUsers`, root) gets the same 401 `auth_failed` as a wrong password, and it counts as a failure. Otherwise plsrdp would confirm passwords of accounts it excludes. The journal has the real reason.

With OAuth, the user name is not known before the provider is asked, so only the address is limited. A refused user is told so (403 `not_allowed`): they know who they logged in as at the provider, and no password is being tested.

**OAuth on the page.** The page runs the authorization code flow with PKCE itself and keeps `state`, nonce and verifier in the tab's `sessionStorage`; plsrdpd holds no state for it and never contacts the provider. On `/oauth/callback` (the same static page) it takes the code out of the address bar and posts it to `/login/oauth` only if `state` is the one this tab started with, so a link cannot log someone in to another person's desktop. A login always starts with a click.

**Cross-site requests.** `POST /login` (and `/login/oauth`) is refused (403) when the browser says it came from another site: `Sec-Fetch-Site` other than `same-origin`, or, from browsers that do not send it, an `Origin` that is not this server. Otherwise any web page could make an intranet visitor's browser try logins against a plsrdp the attacker cannot reach. Non-browser clients send neither header and are not affected.

### Web client

Static files come from the `plsrdp-web` Nix package (`PLSRDP_WEB_DIR`). They are our page (`web/`) plus IronRDP's prebuilt npm modules, pinned by SRI hash (docs/spikes/S5.md). Every response carries:

- `Content-Security-Policy`:
  - `default-src 'none'`, with `'self'` for scripts, styles, images and connections.
  - `script-src` adds `'wasm-unsafe-eval'` for the inlined WASM.
  - `connect-src` adds `data:`, because the WASM is fetched from a `data:` URL.
  - `img-src` adds `data:` and `blob:` for remote cursors.
  - `style-src` adds `'unsafe-inline'` for the web component's inline styles.
  - `frame-ancestors 'none'`, `base-uri 'none'`, `form-action 'self'`.

  No inline scripts.
- `Permissions-Policy` denying camera, microphone and geolocation, and allowing the clipboard to the page itself only when clipboard sync is on (`services.plsrdp.clipboard.enable`); when it is off it is denied too, because the web component probes the clipboard on load and browsers would prompt.
- `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`, and `Cache-Control: no-cache` unless the handler set its own.
- `Strict-Transport-Security: max-age=31536000`, only with a configured certificate (`services.plsrdp.tls`). With the self-signed one, browsers would no longer let users accept its warning.

The login form has no native `action`. It stays hidden until `app.js` (from `web/app.ts`) handles submission, so the JSON with the token is never shown as a page.

### One-time tokens

A successful `POST /login` returns a token: 256 bits from the system RNG (aws-lc via rustls), hex-encoded, single use, valid for 60 s, bound to the uid, user name and session ID (`crates/plsrdpd/src/tokens.rs`). Each token also carries the RDP password its client must use, which plsrdpd hands to the agent with the connection: for the web client the token itself, for native clients a separate random secret (below). Lookups compare every live token in constant time (`subtle`). At most 4096 unredeemed tokens are kept; the oldest is evicted first. The response carries `Cache-Control: no-store`. Tokens are never logged (asserted in `vm-isolation`).

### RDP gateway (`GET /rdp`)

WebSocket, RDCleanPath without RDP-level TLS (docs/spikes/S5.md, Q7 option b): the browser leg is protected by WSS, and the agent leg is a local socketpair.

- The request must start with a DER SEQUENCE and be at most 16 KiB, and it must arrive within 15 s. Anything else is dropped without a reply.
- `proxy_auth` is redeemed as a token. Invalid, expired or reused tokens get an RDCleanPath HTTP 401. `destination` is ignored: the token alone decides the target, so a client cannot pick another user's agent.
- plsrdpd forwards the X.224 Connection Request and reads exactly one TPKT back (at most 4 KiB, within 30 s), then relays bytes. It never parses RDP beyond that (native RDP logins are the exception, below).
- No `Origin` check: the WebSocket carries no ambient credentials (no cookies), and without a token it is refused.

### Native RDP (`services.plsrdp.rdp`, off by default)

plsrdpd listens on TCP (3389). This is the one place where it parses RDP from unauthenticated clients, so it does as little as possible (`crates/plsrdpd/src/native.rs`):

- The X.224 Connection Request must arrive within 30 s and be at most 4 KiB. At most 512 connections are open at once, sessions included; more are dropped.
- **With a routing token** (`Cookie: msts=<token>`): the token is redeemed exactly like `proxy_auth` on `/rdp`. Invalid, expired or reused tokens close the connection, and so does an agent that does not choose TLS. Then plsrdpd forwards the request, sends the agent's confirm back, does the TLS handshake with its own certificate, and relays the plain RDP inside to the agent. The agent never sees the key.
- **Without one** (a login): IronRDP's acceptor runs the server side with TLS security only, up to the Client Info PDU. At most 64 logins run at once (more are dropped), and each gets 2 minutes. The user name and password from the Client Info PDU go through the same `authenticate` function as `POST /login`: the same username check, rate limiter (`AuthFailed` counts) and helper request. On success the reply is a Server Redirection PDU carrying a fresh one-time token as the routing token and a separate one-time password, and the connection closes. On failure the reply is a Set Error Info PDU and a disconnect. The Demand Active PDU is never sent, so no session data reaches a client that has not authenticated.
- NLA is not offered: CredSSP needs the NT hash, and PAM only verifies passwords. The password therefore travels inside TLS, as with the web form. Clients that verify certificates are protected by the same certificate as the web page.
- The token in the redirection is a one-time token with a 60 s lifetime, like the web login's. Native clients are as isolated from each other as browsers: the token alone decides the agent.
- **The routing token is not the password.** The client sends the routing token in its X.224 Connection Request, before TLS starts, so anyone on the network path can read it. Its password is 256 other random bits that only travel inside TLS (the redirection), and the agent accepts the connection only with that password. Someone who reads or steals the routing token can at most use it up, which makes the real client's reconnect fail; they cannot log in with it.

### Agent registry (`/run/plsrdp/agent.sock`)

The agents connect to plsrdpd, not the other way round. This avoids shared directories where one user could squat another user's socket name, and plsrdpd never needs access to `/run/user/<uid>`.

- The socket is `SOCK_SEQPACKET`, mode 0666, in plsrdpd's `RuntimeDirectory` (`plsrdp:plsrdp 0755`). Any local user may connect. plsrdpd keys the registration by the kernel-reported `SO_PEERCRED` uid, so a user can only ever register as themselves (tested in `vm-isolation`). One registration per uid; the newest one wins, so an agent that restarts takes over at once.
- **Deviation from the plan:** plsrdpd does not check the agent's pid with logind `GetSessionByPID`. The agent is a unit of the user's systemd manager (`user@.service`), not part of the session scope, so logind has no session for its pid. plsrdp-helper allows at most one plsrdp session per user (docs/spikes/S4.md), so the uid identifies the session. A process of the same user outside the session could register instead of the agent. It would then receive that user's own connections, which gives it nothing it does not already have.
- A redeemed token's connection goes to the registration for its uid as one end of a fresh socketpair (`SCM_RIGHTS`), together with the token. If no agent is registered yet (Plasma still starting), plsrdpd waits up to 60 s and then answers 503.
- The agent checks that the registry socket's peer uid owns `/run/plsrdp` and that the directory is not group- or world-writable. Only plsrdpd can have created the socket.
- Messages are single packets of at most 4 KiB. Truncated packets or fds are errors. Received fds are `O_CLOEXEC`, and at most 4 are accepted per packet; extra ones are closed.

## Host changes made by the module

- `hardware.graphics.enable` (mkDefault). Needed for Mesa EGL; a display manager would normally enable it.
- With SDDM enabled: an `account required pam_exec.so quiet plsrdp-pam-hook` line in `/etc/pam.d/sddm`, after the included `login` stack (see [plsrdp-pam-hook](#plsrdp-pam-hook)).
- `services.plsrdp.softwareRendering` (default on): loads `udmabuf` and makes `/dev/udmabuf` mode 0666. KWin's llvmpipe device needs it, and remote sessions get no seat `uaccess` ACLs. Exposure is the same class as GPU render nodes, which are already 0666. Turn it off on hosts with a GPU render node.
- PAM service `plsrdp` with `startSession`, `setLoginUid`, `kwallet`.

## Session-side access

KWin 6.8 grants screencast, fake-input and data-control to every non-Flatpak/Snap client in the session (docs/spikes/S2.md). The agent therefore has no special privilege. Any process of the user inside the session already had the same access.

## plsrdp-agent

Runs as a user unit of the session user, only in sessions plsrdp created (`ExecCondition` on `PLSRDP_SESSION`). It is unprivileged; a compromised agent can do what the user can already do in their session.

It listens on nothing. Its only RDP connections are the socketpairs plsrdpd hands it. It checks the RDP credentials of every connection: the user name must be the session user, and the password must equal, in constant time, the password plsrdpd sent with that connection (the token itself for web clients, the redirection's separate password for native ones). For web clients this is defence in depth; for native clients it is the check of the secret that never crossed the network unencrypted. CredSSP/NLA is never enabled, because it would bypass this validator. Only one client is served at a time: a new connection ends the previous one. When a connection ends, the agent releases every key and button that client still held, so a dropped client cannot leave e.g. Alt stuck.

When it ends a connection itself (a newer client, logout, being stopped), it sends the client the standard RDP disconnect PDUs with the reason. These carry no data beyond the reason code. On SIGTERM it waits up to 3 s for that, then exits.

It resizes the session's output on the client's request (`kde_output_management_v2`). The size is clamped to 200..=8192 per side, so a client cannot make KWin allocate an absurd framebuffer; a session has one client at a time, so there is nobody else to disturb.

Clipboard sync (`services.plsrdp.clipboard.enable`, on by default) moves plain text only (`CF_UNICODETEXT`) between the session's clipboard (`ext-data-control-v1`) and the client. Session text is read only when the client asks for it, with a 5 s timeout and an 8 MiB cap, and client text is capped at 8 MiB too. Text the client copied stays in the session clipboard after it disconnects, like any other copy there. A later client of the same user is offered it, but that client is the same user anyway. Turning it off removes the channel and denies the page clipboard access (see plsrdpd above).

H.264 (`services.plsrdp.h264.enable`, on by default) adds the graphics pipeline channel. The agent parses only the client's capability advertisement and frame acknowledgements on it (ironrdp-egfx), and the encoder (OpenH264, C++) sees only the agent's own captured frames, never client data. Unacknowledged frames are capped, so a client that stops acknowledging stalls its own picture instead of growing a queue. Encoding costs CPU in the session; an authenticated client can make the agent encode at most 30 frames per second. With `services.plsrdp.h264.encoder` set to `auto` or `vaapi` the agent opens the VA-API render node (already 0666) and encodes with FFmpeg's `h264_vaapi`. FFmpeg (C) and the GPU driver likewise see only the agent's own frames; nothing from the client reaches them.

Audio (`services.plsrdp.audio.enable`, on by default) adds a null sink to the session's own PipeWire ("Remote audio", `plsrdp-sink`) and records its monitor. Only what applications play to that sink leaves the session, never a microphone or another device, and only while a client has negotiated the RDPSND channel; otherwise buffers are dropped. On RDPSND the agent parses only the client's format list, quality mode and confirmations (ironrdp-rdpsnd) and offers one format, 16-bit PCM, so no codec touches client data. The sink is not lingering: it disappears with the agent.

Its user unit is sandboxed as far as works without namespaces: `NoNewPrivileges`, `AF_UNIX` sockets only, a `@system-service` seccomp filter without `@privileged`, no W+X memory, no realtime, SUID/SGID or namespace creation, and umask 077 (`vm-stream` checks NoNewPrivs and seccomp in `/proc`). Mount or user namespacing is left out on purpose: in a user unit it requires a user namespace, which would map the owner of `/run/plsrdp` to `nobody`, and the agent checks that owner before trusting the registry.

With `services.plsrdp.idleLogoutMinutes` set, the agent logs the session out once no client has been connected for that long, through Plasma's own logout (`org.kde.Shutdown`). It never does so while a client is connected.

Fuzz targets for the helper's request framing and validation, the registry messages and the gateway's RDCleanPath parsing are in `fuzz/`; they are run by hand.

The M3 test-only direct socket (`services.plsrdp.testing.agentDirectSocket`) is removed.
