# plsrdp: pre-login remote Plasma Wayland sessions over HTTPS

> This is the design and build plan for Claude Code.
> Read it fully before starting. Follow the "Workflow rules" section at the end on every change.

## 1. Goal

A Rust system service for NixOS that does for KDE Plasma (Wayland) what xrdp does for X11:

- Starts at boot. Reachable from a browser over HTTPS **before anyone has logged in**.
- A user logs in through a web login page. The service authenticates with **PAM** and creates a **real logind session** (`Type=wayland`, `Class=user`, `Remote=yes`, no seat). `user@.service` therefore runs, and so do the user's systemd units: ssh-tpm-agent, ssh-agent, gpg-agent and KWallet.
- Inside that session it runs a **headless KWin + Plasma** and streams it to the browser as RDP, using IronRDP's WASM web client.
- Disconnecting leaves the session running. Reconnecting attaches to the same session.

### Non-goals for v1
- Native RDP clients on :3389. This would later need RDP server redirection, the way gnome-remote-desktop does it (*done:* `services.plsrdp.rdp`, see §10).
- X11, GNOME, other compositors.
- Audio, multi-monitor, USB or drive redirection. Audio comes after v1 (*done:* §4, Audio).
- Sharing the physical console. That is a different product.

### License
AGPL-3.0-or-later (it is a network service). Every crate sets `license = "AGPL-3.0-or-later"`, and the Nix packages set `meta.license = lib.licenses.agpl3Plus`.

### Target platform
NixOS (nixos-unstable), Plasma 6 (`services.desktopManager.plasma6.enable`), x86_64-linux. Everything is built and tested with Nix flakes.

---

## 2. Architecture

```
 Browser ──HTTPS/WSS──▶ plsrdpd (unprivileged user `plsrdp`)
                          │  login page, PAM via helper, tokens, WebSocket↔socket relay
                          │  unix socket (SO_PEERCRED checked)
                          ▼
                        plsrdp-helper (root, tiny)
                          │  PAM authenticate/open_session, fork+setsid, drop privs
                          ▼
                 ┌──── logind session (Remote=yes, Type=wayland, no seat) ────┐
                 │ kwin_wayland --virtual  ──  Plasma shell, user apps         │
                 │ plsrdp-agent (as user): KWin screencast → PipeWire → encode   │
                 │                       fake_input/libei ← input              │
                 │                       ironrdp-server over socket from plsrdpd │
                 └─────────────────────────────────────────────────────────────┘
```

### Components (Cargo workspace)

| Crate | Runs as | Role |
|---|---|---|
| `plsrdpd` | `plsrdp` system user | TLS (rustls), HTTP (axum), login page, rate limiting, session registry, WebSocket/RDCleanPath gateway, byte relay to agent. Never touches PAM directly. |
| `plsrdp-helper` | root (systemd socket-activated or child of unit) | Minimal attack surface. One job: given (user, password, size), run the PAM conversation and spawn the session. Keeps the PAM handle and parent process alive until the session ends, then runs `pam_close_session`. |
| `plsrdp-agent` | the session user | Capture, encode, input injection, RDP server (IronRDP) for connections handed to it. |
| `plsrdp-ipc` | lib | Message types for daemon↔helper and daemon↔agent (serde + postcard), fd passing helpers (`nix` `SCM_RIGHTS`). |
| `plsrdp-web` | build-time | Packages IronRDP's web client (WASM + TS) plus our login page as static assets embedded in `plsrdpd`. |
| `xtask` | dev | Optional convenience wrappers around nix commands. |

Suggested crates: `tokio`, `rustls`, `tokio-rustls`, `axum`, `tokio-tungstenite`, `ironrdp-server`, `ironrdp-rdcleanpath`, `pam-client` (or `pam` / FFI), `zbus` (logind D-Bus), `nix`, `wayland-client`, `wayland-protocols-plasma`, `pipewire`, `reis` (libei), `openh264`, `serde`, `postcard`, `tracing`.

### Connection flow

1. Browser `GET https://host/`: login page (username, password, desired resolution from `window.innerWidth/Height * devicePixelRatio`).
2. `POST /login`: `plsrdpd` rate-limits, then forwards the credentials to `plsrdp-helper`.
3. The helper runs PAM `authenticate` and `acct_mgmt`.
4. After authentication the **helper** (not `plsrdpd`; decided in M2, so the check is authoritative and race-free under a per-user lock) asks logind for an existing `plsrdp` session belonging to that user, using the rule in `docs/spikes/S4.md`.
   - **Exists**: reuse it.
   - **User has an active local graphical session**: refuse with a clear error (policy `conflictPolicy = "refuse"` for v1; see §8 S4). *Later:* `"takeover"` holds the seat instead and streams that session (S7).
   - **Else**: the helper creates a session (§3).
5. `plsrdpd` issues a one-time token (random 256-bit, 60 s TTL, bound to the session ID) and returns the web client page.
6. The web client opens `wss://host/rdp` with RDCleanPath. Username is the user, password is the token.
7. `plsrdpd` creates a `socketpair`, sends one end plus the token to that session's agent over the agent control socket (`SCM_RIGHTS`), and relays bytes between the WebSocket and its end. **Decided in M4:** the agent connects *to* plsrdpd's registry socket `/run/plsrdp/agent.sock` (`SOCK_SEQPACKET`) and is identified by its `SO_PEERCRED` uid; plsrdpd forwards the client's X.224 request and the agent's confirm itself (RDCleanPath, S5 Q7 option b). See `docs/security.md`.
8. The agent runs `ironrdp-server` on its end: TLS (self-signed internal cert is fine; the gateway reports it to the client), validates the token, then streams.
9. On disconnect the agent stops encoding but the session stays up. On idle timeout (configurable, default off) the agent asks Plasma to log out.
   - *Done in M7:* `idleLogoutMinutes` counts from when the last client left (or the agent started), never while one is connected. The agent then calls `org.kde.Shutdown.logout` on the session bus, the same logout a user picks from the menu, and retries after another full period if the session is still there (`vm-idle`).
   - *Decided in M6:* when the agent ends a connection itself it tells the client why, as RDP does (Set Error Info, then MCS Disconnect Provider Ultimatum): `DISCONNECTED_BY_OTHERCONNECTION` when a newer client takes over, `LOGOFF_BY_USER` when it is stopped along with `graphical-session.target` (logout), `RPC_INITIATED_DISCONNECT` when it is stopped or restarted on its own, and `SERVER_DWM_CRASH` when KWin or the screencast goes away. The web page turns these into plain messages. ironrdp-server neither sends these nor exposes the MCS channel IDs, so the agent writes the PDUs itself on a duplicate of the connection fd, using the acceptor's fixed IDs (1003/1002, share ID 0).

---

## 3. Session creation (plsrdp-helper): the critical part

PAM service `plsrdp`, defined by the NixOS module:

```nix
security.pam.services.plsrdp = {
  startSession = true;     # pam_systemd → logind session + user@.service
  setLoginUid = true;
  kwallet.enable = true;   # verify option name on current nixpkgs; unlocks KWallet
  # faillock/lockout: add if available
};
```

Sequence, in a forked child of the helper:

1. `pam_start("plsrdp", user)`, conversation returns the password, `pam_set_item(PAM_RHOST, client_ip)`, `PAM_TTY` unset.
2. Before `open_session`, set PAM env: `XDG_SESSION_TYPE=wayland`, `XDG_SESSION_CLASS=user`, `XDG_SESSION_DESKTOP=KDE`, `XDG_CURRENT_DESKTOP=KDE`, `XDG_SEAT` **unset**.
3. `pam_authenticate`, `pam_acct_mgmt`, `pam_setcred(ESTABLISH)`, `pam_open_session`.
4. `fork`. The parent holds the PAM handle and waits. The child calls `setsid`, `initgroups`, `setgid`, `setuid`, sets HOME/USER/SHELL/PATH plus `pam_getenvlist()`, and `chdir $HOME`.
5. The child execs the session launcher. **Decided by S1 (`docs/spikes/S1.md`):** `PLSRDP_SESSION=1 PLSRDP_WIDTH=W PLSRDP_HEIGHT=H plasma-dbus-run-session-if-needed startplasma-wayland`, plus a module-installed drop-in on `plasma-kwin_wayland.service` that adds `--virtual --width --height` when `PLSRDP_SESSION` is set. The original sketch below is superseded. Target shape:
   `kwin_wayland --virtual --width W --height H --xwayland --exit-with-session <plasma session script>`
   The launcher also starts `plsrdp-agent`, either via `--exit-with-session` wrapper script or as a `systemd --user` unit started with `systemctl --user start plsrdp-agent@<sessionid>`. Prefer the user unit, which gets clean logs and restart.
6. When the launcher exits, the parent runs `pam_close_session` and `pam_setcred(DELETE_CRED)`, then reports to `plsrdpd`.

**Acceptance check**, scripted in the VM test: `loginctl show-session $ID -p Type -p Class -p Remote -p Seat -p Active` gives `wayland`, `user`, `yes`, empty seat. `systemctl --user -M user@ is-active ssh-tpm-agent.service` gives `active`.

GPU (M2 finding): a seatless session gets no `uaccess` ACLs. Without a GPU render node, KWin's llvmpipe device needs `/dev/udmabuf`, so the module option `softwareRendering` (default on) makes it 0666. Otherwise KWin falls back to QPainter, cannot screencast and crashes on screenshots. `Remote=yes` comes from pam_systemd seeing a non-`localhost` `PAM_RHOST` (string check, so `127.0.0.1` counts as remote). GPU: a headless session has no DRM master. KWin virtual backend renders with EGL on the render node (`/dev/dri/renderD128`, group `render`) or llvmpipe. Tests use llvmpipe.

---

## 4. Capture and input (plsrdp-agent)

- **Capture**: KWin private protocol `zkde_screencast_unstable_v1`, `stream_output` (or `stream_virtual_output` if better suited) gives a PipeWire node. Consume with `pipewire` crate. Prefer DMA-BUF, falling back to SHM. Cursor as metadata, sent as an RDP pointer update rather than burned into the frame.
- **Input**: `org_kde_kwin_fake_input` (simple, keyboard and pointer, absolute motion) for v1. Evaluate libei via KWin's EIS for v2.
- **Authorization** (superseded by S2: KWin 6.8 only refuses these to Flatpak/Snap clients; no `.desktop` file needed): KWin only grants these protocols to clients whose `.desktop` file lists them in `X-KDE-Wayland-Interfaces` and whose executable matches. Ship `share/applications/plsrdp-agent.desktop` in the Nix package. Spike S2 confirms how KWin matches on NixOS store paths.
- **No portals.** A portal would show a consent dialog nobody can click.
- **Encoding**: start with whatever `ironrdp-server` supports out of the box (bitmap/RemoteFX). Add H.264 (EGFX AVC420) via `openh264` next, then VA-API later. Tests always use software.
  - *Done in M7:* when the client opens the graphics pipeline and offers AVC420, a thread per connection encodes whole frames with OpenH264 (built from source, screen-content mode, BT.601 limited range, rate-controlled to `services.plsrdp.h264.bitrateKbps`, default 10 Mbit/s). It sends them on one surface the size of the session, honouring the client's frame acknowledgements. A resize is a ResetGraphics plus a new surface, with no reactivation. Clients without AVC420 keep getting RemoteFX bitmaps; the display handler stops sending them while H.264 runs. Not yet: damage regions (every frame is encoded whole), AVC444. Patent note: building OpenH264 ourselves means Cisco's H.264 patent licence (which covers their binaries only) does not apply; `services.plsrdp.h264.enable = false` turns it off.
- **Audio** (after v1): *Done:* the agent creates a PipeWire null sink in the session ("Remote audio", `plsrdp-sink`, `priority.session` 3000 so it is the default output) and records its monitor with a passive stream (`stream.capture.sink`), so nothing runs while nothing plays. Buffers go out over RDPSND (ironrdp-server's sound factory) as 16-bit stereo PCM at 48 kHz, the only format offered: the IronRDP web client plays nothing but PCM (48/44.1/22.05 kHz) and does so with Web Audio in our page. Only the newest connection receives audio. `services.plsrdp.audio.enable` (default on) switches the agent and the page together. A seatless session has no sound card access, so without the sink it has no output at all (`vm-audio`).
  - *Done (Later, VA-API):* `services.plsrdp.h264.encoder` (`auto`, the default, tries VA-API and falls back to OpenH264; `vaapi`; `software`) and `h264.vaapiDevice`. The agent links the system FFmpeg (`ffmpeg-sys-next`, avcodec only) and uses `h264_vaapi`: frames are converted to NV12 on the CPU (the same BT.601 conversion) and uploaded, constrained baseline (main if the GPU lacks it), no B-frames, `async_depth=1` so each frame comes out at once, VBR at the configured bitrate, IDR on demand (`pict_type = I`) and every 3000 frames, SPS/PPS in-band. VM tests have no GPU and cover the fallback (`vm-browser`); `vaapi::tests::encodes_decodable_h264_on_the_gpu` runs on real hardware when `PLSRDP_TEST_VAAPI_DEVICE` is set (checked on an AMD RX 7900 XTX with Mesa 26.3: encodes, decodes with OpenH264, IDR where forced).
- **Resize**: the RDP display-control channel resizes KWin's virtual output (KScreen/output management D-Bus or `kscreen-doctor`). Spike S3.
  - *Decision (M6):* the agent speaks `kde_output_management_v2` v18+ directly: `set_custom_modes` with the wanted size, then `mode`. The Rust crate's copy of the protocol is too old, so the XML is vendored from plasma-wayland-protocols 1.23.0. A client is resized both at connect (`with_honor_client_desktop_size`, the agent resizes in `request_initial_size` before the first frame) and live (display control, then ironrdp-server's deactivate/reactivate). Sizes are clamped to 200..=8192 and the width is rounded down to a multiple of 8, because KWin builds CVT modes in 8-pixel cells; rounding down keeps the desktop no larger than the client's window, which ironrdp clients cannot draw otherwise. The web page asks for a new size 400 ms after the browser window stops changing.
- **Clipboard** (milestone 6): `ext-data-control` / `wlr-data-control` if KWin exposes it, otherwise KWin's clipboard via portal-less private API. Mapped to the RDP CLIPRDR channel.
  - *Decided in M7:* plain text only (`CF_UNICODETEXT`), via `ext-data-control-v1`, capped at 8 MiB. Text the client copies is fetched at once and offered as the agent's own selection (marked with a private MIME type so it is not echoed back), so it stays pasteable after the client leaves and is offered to later clients. `services.plsrdp.clipboard.enable` (default on) switches the agent, the page's `Permissions-Policy` and the web client together.

---

## 5. Web client

- Use IronRDP's web client (`ironrdp-web` WASM plus its TS/Svelte wrapper, as in Devolutions Gateway's standalone web client). Build it as its own Nix derivation (`wasm-pack`/`wasm-bindgen-cli` from nixpkgs, `buildNpmPackage` for the TS). If the Nix build is painful, temporarily vendor a pinned prebuilt bundle with a hash and leave a TODO.
- `plsrdpd` implements the **gateway side of RDCleanPath** using `ironrdp-rdcleanpath`. The client's "destination" field is ignored; the target is always the agent that owns the token.
- Login page: plain HTML/CSS. No framework. Shows errors (bad password, locked out, local session conflict).
- **Decided in M5:** the npm modules are vendored as in S5 (`fetchurl` with SRI hashes), and building from source is still a TODO. The page (`web/`) and the modules form the `plsrdp-web` package, which plsrdpd serves from `PLSRDP_WEB_DIR` instead of embedding them. That keeps the 6 MB module out of the Rust build, and `.gz` files are served precompressed.

---

## 6. Security

- `plsrdpd` runs as an unprivileged `plsrdp` user with systemd hardening (`ProtectSystem=strict`, `NoNewPrivileges`, `PrivateTmp`, `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`, and so on).
- `plsrdp-helper` socket is `0600 root` and checks `SO_PEERCRED` so only uid `plsrdp` may talk to it. Its request handling is a small, fuzzable parser (postcard plus length limits).
- Never log passwords or tokens. Zeroize password buffers (`zeroize`).
- Rate limit per IP and per username, plus `pam_faillock` if available.
- TLS: options for cert/key paths. Default to a generated self-signed cert in `/var/lib/plsrdp`. Works with ACME certs from `security.acme`.
- Agent control socket: ~~`/run/plsrdp/agent/<uid>.sock`, owned by the user; `plsrdpd` verifies the peer uid via `SO_PEERCRED` and that the peer PID belongs to the expected logind session (`GetSessionByPID`)~~. Superseded in M4: agents connect to plsrdpd's `/run/plsrdp/agent.sock` and are keyed by `SO_PEERCRED` uid. `GetSessionByPID` cannot work, because the agent runs in `user@.service`, outside the session scope (`docs/security.md`).
- Tokens: single use, 60 s TTL, compared in constant time.

---

## 7. NixOS module (`nixosModules.default`)

```nix
services.plsrdp = {
  enable = true;
  listenAddress = "0.0.0.0"; port = 443;
  tls.certFile = null; tls.keyFile = null;   # null = self-signed
  allowedUsers = [ ];                        # empty = any user that PAM accepts; recommend restricting
  defaultResolution = { width = 1920; height = 1080; };
  idleLogoutMinutes = null;
  conflictPolicy = "refuse";                 # v1 only
  openFirewall = false;
};
```

The module creates the `plsrdp` user, PAM service, units (`plsrdpd.service`, `plsrdp-helper.socket`/`.service`), the user unit template `plsrdp-agent@.service`, and installs the agent `.desktop` file system-wide.

---

## 8. Spikes (do these first; record findings in `docs/spikes/Sx.md`)

- **S1: Headless Plasma launch.** What exact command gives a full Plasma Wayland session on KWin's virtual backend at a chosen size? Inspect `startplasma-wayland` and `kwin_wayland_wrapper` in the nixpkgs Plasma 6 build. Prove it by hand in the VM: as `alice`, inside a PAM session opened via `machinectl shell` or `systemd-run --uid`, get a session where `plasmashell` runs. Screenshot via KWin screenshot D-Bus or spectacle CLI.
- **S2: KWin protocol authorization on NixOS.** How KWin matches `X-KDE-Wayland-Interfaces` against `/proc/<pid>/exe` when the binary lives in `/nix/store`. Prove the agent can bind `zkde_screencast_unstable_v1` and `fake_input`.
- **S3: Resizing the virtual output** at runtime.
- **S4: Conflict detection.** Reliable logind query for "user has an active local graphical session" (seat0, Type wayland/x11, State active/online).
- *Later:* **S6: Taking over a local session** (paused there), **S7: Holding the seat** (VT_LOCKSWITCH guard; sessions on the seat for remote logins; takeover both ways).
- **S5: IronRDP capabilities.** Confirm `ironrdp-server`'s codec support and the current state of the web client and RDCleanPath crates at the pinned version. Pin versions in `Cargo.toml` and note them in `docs/spikes/S5.md`.

Shortcut if S2 blocks: temporarily run `krdpserver` inside the session as the agent, proving milestones 2, 4 and 5 end to end, then replace it.

---

## 9. Testing: NixOS VM tests in QEMU, fully automatic

All integration testing uses the NixOS test framework (`pkgs.testers.runNixOSTest`). It boots QEMU VMs, drives them from a Python test script, and supports screenshots and OCR. Everything runs from `nix flake check`. No manual VM steps.

### Build setup
- Flake with `crane` for the Rust workspace. Dependency-only derivation is cached, so changing our code rebuilds only our crates.
- `devShells.default`: rust toolchain (`rust-overlay` or nixpkgs), `cargo-nextest`, `wasm-pack`, `nixfmt`, `clippy`.
- Checks: `checks.<system>.{clippy, fmt, unit, vm-*}`.

### Test VMs
Shared base module `tests/common.nix`:

```nix
{
  imports = [ self.nixosModules.default ];
  services.desktopManager.plasma6.enable = true;
  services.plsrdp = { enable = true; port = 443; };
  users.users.alice = { isNormalUser = true; password = "alicepw"; extraGroups = [ "tss" "render" ]; };
  users.users.bob   = { isNormalUser = true; password = "bobpw"; };
  virtualisation = { memorySize = 4096; cores = 4; diskSize = 8192; tpm.enable = true; };  # swtpm
  # ssh-tpm-agent as a user service for alice (package from nixpkgs; verify option/package name)
  environment.systemPackages = [ pkgs.ssh-tpm-agent ];
  systemd.user.services.ssh-tpm-agent = { /* ExecStart ssh-tpm-agent, wantedBy default.target */ };
}
```

Nodes:
- `server`: the machine under test.
- `client`: a minimal graphical VM (sway or cage + Chromium in kiosk mode, `enableOCR = true` on the test) for real browser tests.
- `plsrdp-testclient` (Rust binary in the workspace, built with `ironrdp` client crates plus `tokio-tungstenite`) installed on `client` for protocol-level assertions without a browser. It logs in via HTTP, connects over WSS/RDCleanPath, collects frames, can send input, and writes PNG frames plus JSON stats.

### Test matrix (one `checks` entry per file under `tests/`)

| Check | Proves | Key assertions |
|---|---|---|
| `vm-boot` | Service comes up pre-login | `server.wait_for_unit("plsrdpd.service")`; `curl -k https://server/` 200; no user sessions exist |
| `vm-auth` | PAM and rate limits | wrong password gives 401 and no session; 10 bad attempts give lockout/429; user not in `allowedUsers` gives 403 |
| `vm-session` | Real logind session | after login as alice: `loginctl show-session` gives Type=wayland, Class=user, Remote=yes, Seat empty; `plasmashell` running as alice; `systemctl --user -M alice@ is-active ssh-tpm-agent` |
| `vm-tpm-agent` | TPM agent usable in remote session | `ssh-tpm-keygen` as alice; `ssh-add -l` against the agent socket in that session lists the key |
| `vm-stream` | Capture, encode, protocol | `plsrdp-testclient` receives frames; frame is not uniform (Plasma desktop drawn); stats: ≥ N frames in T s |
| `vm-input` | Input injection | testclient sends keystrokes: KRunner (`Alt+Space`) → `konsole`, then `touch /tmp/plsrdp-marker`; `server.wait_for_file("/tmp/plsrdp-marker")` (as alice's path) |
| `vm-browser` | Real web client end to end | `client` Chromium opens `https://server/`, `client.send_chars` login, `client.wait_for_text` on text visible on the Plasma desktop/panel via OCR; screenshot saved |
| `vm-reconnect` | Persistence | connect, disconnect, reconnect: same logind session ID; marker window still open (OCR) |
| `vm-conflict` | Local + remote | enable SDDM autologin for alice on `server`; remote login as alice is refused with the conflict error; bob still works |
| `vm-logout` | Teardown | log out from inside Plasma via testclient input; session gone in `loginctl`; helper ran `close_session` (journal line); no leaked processes for alice |
| `vm-isolation` | Two users | alice and bob concurrently; each token only reaches its own agent; cross-token attempt rejected |
| `vm-resize` | Dynamic resize | testclient requests a new size; KWin virtual output and received frame size change |

Unit tests (`cargo nextest`, run inside `checks.unit`): IPC encode/decode and limits, token store (TTL, single use), rate limiter, RDCleanPath gateway state machine with a fake agent, PAM conversation with a mock.

Fuzz targets (`cargo fuzz`, not in CI by default): helper request parser, IPC framing. *Done in M7:* `fuzz/` (its own workspace) has `helper_request`, `agent_messages` and `rdcleanpath_request`; see `fuzz/README.md`.

### Commands
- Everything: `nix flake check -L`
- One test: `nix build .#checks.x86_64-linux.vm-session -L`
- Interactive debugging: `nix run .#checks.x86_64-linux.vm-session.driverInteractive`, then `start_all()`, `server.shell_interact()`, and so on.
- Test artifacts (screenshots, testclient PNG and JSON, `journalctl -o short-precise` dumps from each node) are copied into `$out` of the check. Every test script ends with, and on failure runs in a `try/finally`, a step that collects `journalctl -b`, `loginctl list-sessions`, `ps -eo user,pid,cmd`, and screenshots into `$out`.

### CI
GitHub Actions on `ubuntu-latest` with KVM enabled (`/dev/kvm` permissions step), `cachix/install-nix-action`, optional Cachix/magic-nix-cache. Runs `nix flake check -L`. Uploads `result*/` artifacts on failure.

### Speed
- Keep crane dependency caching working; never put `src = ./.` on the deps derivation.
- Most tests need only `server` plus the Rust testclient. Only `vm-browser` boots the graphical `client`.
- Before declaring a change done, run the specific relevant `vm-*` test, then `nix flake check`.

---

## 10. Milestones (each gated by tests)

| # | Deliverable | Must pass |
|---|---|---|
| M0 | Flake, workspace skeleton, devShell, crane build, NixOS module stub, `vm-boot` with a hello-world `plsrdpd` | `vm-boot`, `fmt`, `clippy`, `unit` |
| M1 | Spikes S1–S5 written up | n/a (docs) |
| M2 | `plsrdp-helper` and PAM session creation; `plsrdpd` login page and logind lookup; launcher starts headless Plasma | `vm-auth`, `vm-session`, `vm-tpm-agent` |
| M3 | `plsrdp-agent`: capture plus RDP server, testclient over a direct socket | `vm-stream` |
| M4 | Input, RDCleanPath gateway, token handoff, fd passing | `vm-input`, `vm-isolation` |
| M5 | Web client bundled and served | `vm-browser` |
| M6 | Reconnect, logout teardown, conflict policy, resize | `vm-reconnect`, `vm-logout`, `vm-conflict`, `vm-resize` |
| M7 | Hardening, H.264, clipboard, README/manual for the NixOS module | all |
| Later | Audio (PipeWire → RDPSND), native RDP on :3389 via server redirection, VA-API encode | new tests (`vm-audio`, `vm-native`; VA-API unit test gated on `PLSRDP_TEST_VAAPI_DEVICE`) |

*Done (Later, native RDP):* `services.plsrdp.rdp.enable` (off by default) makes plsrdpd listen on :3389. A connection without a routing token is a login: plsrdpd runs IronRDP's acceptor (TLS security only) up to the Client Info PDU, authenticates its credentials through the same code as `POST /login`, and answers with a hand-encoded Server Redirection PDU (ironrdp-pdu has none) carrying a one-time token as routing token and password. The reconnect is redeemed like `/rdp`, but plsrdpd terminates TLS itself and relays plain RDP to the agent. Findings:
- NLA is impossible without the NT hash, so clients must use TLS security (FreeRDP `/sec:tls`). mstsc defaults to NLA and is not supported.
- IronRDP's client connector ignores redirections, so `plsrdp-testclient native` reads the redirection PDU itself. FreeRDP 3 follows it (`vm-native`).
- FreeRDP rejects a GFX ResetGraphics PDU without monitors, which is what ironrdp-egfx sends by default. The agent now always sends one primary monitor; the web client never minded.

*Done (Later, takeover):* `conflictPolicy = "takeover"` and `seatSessions` (docs/spikes/S7.md). A remote login continues the user's desktop on the seat while `plsrdp-guard` (root) holds the monitors on a switch-locked VT; the user's password there brings it back. Remote logins without a desktop start one on the seat, locked on screen until the guard takes it. Tests: `vm-takeover` (SDDM autologin), `vm-seat-session` (Plasma Login Manager).

---

## 11. Workflow rules for Claude Code

1. Work milestone by milestone. Don't start M(n+1) until M(n)'s tests pass.
2. Write or extend the VM test **before or with** the feature. Every bug fix gets a regression assertion.
3. After any change: `cargo clippy --all-targets -- -D warnings`, `cargo nextest run`, then the relevant `nix build .#checks.x86_64-linux.vm-<name> -L`. On failure, read the artifacts in the result (journals, screenshots) before changing code.
4. Never weaken an assertion to make a test pass without writing down why in the commit message.
5. Anything uncertain in this plan (marked "verify" or covered by a spike) must be checked against the actual nixpkgs/KWin/IronRDP source at the pinned version, not assumed. Record findings in `docs/spikes/`.
6. Keep `plsrdp-helper` tiny. Any new root-side feature needs a justification in `docs/security.md`.
7. Small commits, conventional messages, and update this file if the design changes.
