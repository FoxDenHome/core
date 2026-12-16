# plsrdp

Remote Plasma 6 Wayland desktops in the browser, from the login screen on. Open
`https://your-host/`, log in with a system account, and get a full Plasma session of
your own. It is created on demand, sized to the browser window, and keeps running when
you close the tab, so you can come back to it later.

- **Pre-login:** no local session or desktop sharing needed. plsrdp creates a real
  logind session (PAM, `systemd --user`, Plasma) for the user, headless on KWin's
  virtual backend.
- **Browser client:** IronRDP's web client, served by plsrdp itself over HTTPS. It
  needs no plugins and no separate gateway.
- **RDP inside:** the browser speaks RDP through a WebSocket (RDCleanPath) to an agent
  running inside the user's session. Video is H.264 when the browser can decode it,
  and RemoteFX otherwise. Keyboard, mouse, sound, plain-text clipboard and resizing
  work.
- **Native clients too (optional):** FreeRDP and Remmina can connect on port 3389,
  log in with the same password and get the same session. See
  [Native RDP clients](#native-rdp-clients).
- **NixOS module:** one `services.plsrdp.enable = true;` sets up the units, the PAM
  service and the session plumbing.

Status: working end to end, covered by NixOS VM tests (`tests/vm-*.nix`). Not yet
released; expect option changes. Only `x86_64-linux` and nixos-unstable are tested.

## How it works

```
browser ──HTTPS/WSS──▶ plsrdpd ──▶ plsrdp-helper (root: PAM, logind session)
FreeRDP ──RDP/TLS───────▶ │ (optional, :3389, redirected)
                          │
                          └──socketpair──▶ plsrdp-agent (in the user's session)
                                             KWin screencast → H.264 / RemoteFX
                                             fake input, clipboard, output resize,
                                             PipeWire sink → RDP audio
```

1. `plsrdpd` (unprivileged) serves the page and takes the login form.
2. `plsrdp-helper` (root, socket-activated) checks the password with PAM. It then reuses
   the user's plsrdp session or starts a new one: a logind session that runs headless
   Plasma as the user.
3. `plsrdpd` issues a one-time token. The page connects with it over a WebSocket, and
   `plsrdpd` hands the connection to the session's agent.
4. The agent (a `systemd --user` unit in the session) runs the RDP server. It captures
   KWin's output, injects input, syncs the clipboard and resizes the output to the
   browser window.

Details and the reasoning behind each privilege are in [docs/security.md](docs/security.md);
the design is in [PLAN.md](PLAN.md).

## Installation

plsrdp lives in FoxDen/core. Every FoxDen host imports its module
(`nix/modules/nixos/plsrdp.nix`, which sets the packages from `nix/packages/plsrdp`), so a host
only enables it:

```nix
{
  services.desktopManager.plasma6.enable = true;
  services.plsrdp = {
    enable = true;
    allowedUsers = [ "alice" ];
    openFirewall = true;
  };
}
```

Then open `https://<host>/` and log in as `alice`. With no certificate configured,
plsrdp generates a self-signed one, and the browser warns about it once. See
[TLS](#tls).

Plasma 6 must be enabled (`services.desktopManager.plasma6.enable`); plsrdp does not
pull it in by itself. A display manager is not needed.

## Options

All options are under `services.plsrdp`.

| Option | Default | Description |
|---|---|---|
| `enable` | `false` | Enable plsrdp. |
| `listenAddress` | `"0.0.0.0"` | Address the HTTPS server listens on (IPv6 addresses without brackets). |
| `port` | `443` | HTTPS port. |
| `openFirewall` | `false` | Open `port` (and `rdp.port` when `rdp.enable` is set) in the firewall. |
| `rdp.enable` | `false` | Also accept native RDP clients on `rdp.port`. See [Native RDP clients](#native-rdp-clients). |
| `rdp.port` | `3389` | TCP port for native RDP clients. Listens on `listenAddress`. |
| `tls.certFile`, `tls.keyFile` | `null` | PEM certificate chain and key. Both `null`: a self-signed certificate in `/var/lib/plsrdp`. |
| `allowedUsers` | `[ ]` | Users allowed to log in. Empty allows every user PAM accepts except root, which must be listed by name. **Restricting it is recommended.** Refused users are told their password was wrong. |
| `defaultResolution.width`, `.height` | `1920`, `1080` | Session size when the browser does not report one. Sessions follow the browser window afterwards. |
| `idleLogoutMinutes` | `null` | Log a session out once no client has been connected for this many minutes. `null`: sessions stay until the user logs out. |
| `clipboard.enable` | `true` | Plain-text clipboard sync between the session and the browser. Off: no clipboard channel, and the page may not touch the clipboard. |
| `audio.enable` | `true` | Play the session's sound in the browser. The session gets a "Remote audio" output (a PipeWire sink) whose sound is sent as 16-bit stereo PCM at 48 kHz, about 1.5 Mbit/s while something plays. Needs PipeWire, which Plasma enables. |
| `h264.enable` | `true` | Send H.264 video to browsers that can decode it (WebCodecs); others get RemoteFX bitmaps. |
| `h264.bitrateKbps` | `10000` | Target H.264 bitrate in kbit/s. |
| `h264.encoder` | `"auto"` | `"vaapi"`: encode on the GPU with VA-API. `"software"`: OpenH264 on the CPU. `"auto"`: VA-API when the device works, OpenH264 otherwise. See [GPU encoding](#gpu-encoding). |
| `h264.vaapiDevice` | `"/dev/dri/renderD128"` | The DRM render node used for VA-API. |
| `softwareRendering` | `true` | Let sessions render with llvmpipe on hosts without a GPU (makes `/dev/udmabuf` usable by sessions without a seat). |
| `conflictPolicy` | `"refuse"` | What to do when the user already has a local graphical session. Only `"refuse"` exists. |
| `package`, `webPackage` | `pkgs.plsrdp`, `pkgs.plsrdp.web` | The server package and the static web client. |

### GPU encoding

With a GPU that encodes H.264 through VA-API, sessions encode on it instead of the CPU.
The default `h264.encoder = "auto"` uses it when it works and OpenH264 otherwise; the
agent log says which (`H.264 encoder: VA-API` or `H.264 encoder: OpenH264`). Mesa's
driver (AMD; enabled with `hardware.graphics.enable`, which plsrdp turns on) needs
nothing more. Intel GPUs need their driver:

```nix
hardware.graphics.extraPackages = [ pkgs.intel-media-driver ];
```

Render nodes are open to every user (mode 0666), so sessions need no extra group.
Frames are still converted to YUV on the CPU before they are uploaded.

### Native RDP clients

With `services.plsrdp.rdp.enable = true;`, plsrdpd also listens on port 3389 for
ordinary RDP clients:

```sh
xfreerdp /v:desk.example.org /u:alice /sec:tls
```

Every client connects twice. On the first connection plsrdpd checks the user name and
password the client sends, exactly like the web login (PAM, `allowedUsers`, rate
limits), and starts or finds the session. It then sends an RDP *server redirection*:
reconnect here with a one-time token and a one-time password. The client does that by itself and the second
connection goes to the session's agent, as a browser's would. This is how
gnome-remote-desktop's system mode works too.

Limits:

- **TLS security only, no NLA.** NLA (CredSSP) would need the password's NT hash, and
  PAM can only check a password. The client must allow TLS security and send the
  password inside the connection: FreeRDP `/sec:tls`, Remmina "TLS protocol security".
  Windows' Remote Desktop Connection insists on NLA unless that is turned off on the
  client, so it is not supported.
- **The client must follow redirections.** FreeRDP and Remmina do (tested with FreeRDP
  3 in `vm-native`). A wrong password ends the first connection with "insufficient
  privileges".
- Both connections use the certificate from [TLS](#tls), so clients that check
  certificates see the same one as browsers.

### TLS

Use a real certificate wherever people other than you will connect. For example, with
the ACME module:

```nix
security.acme.certs."desk.example.org".group = "plsrdp";
services.plsrdp.tls = {
  certFile = "/var/lib/acme/desk.example.org/fullchain.pem";
  keyFile = "/var/lib/acme/desk.example.org/key.pem";
};
```

`plsrdpd` runs as the `plsrdp` user, which must be able to read both files. It reads
them at startup, so restart `plsrdpd.service` after a renewal, for example with
`security.acme.certs.<name>.reloadServices = [ "plsrdpd.service" ];`.

To put plsrdp behind a reverse proxy instead, proxy `/` and the `/rdp` WebSocket to it
over HTTPS. The page must stay same-origin with `/rdp`.

## Using it

- **One client per session.** Connecting from a second browser takes the session over,
  and the first is told so. Each user has at most one plsrdp session.
- **Closing the tab** disconnects but keeps the session; logging in again reattaches.
  Log out from Plasma to end it, or set `idleLogoutMinutes`.
- **Local sessions:** a user who is logged in locally (on a physical seat) is refused,
  because Plasma cannot run twice for one user. Other users are not affected.
  The reverse wins: logging in at the computer's SDDM login screen ends that user's
  remote session first, without asking (unsaved work in it is lost, as with a logout).
- **Clipboard:** Chromium-based browsers sync both ways and ask for clipboard permission
  once. Only plain text is synced.
- **Sound:** applications play to the session's "Remote audio" output, which the
  browser plays back with a fraction of a second of buffering. A remote session has no
  seat, so the computer's own sound cards are not available in it.
- **Native clients** take the session over like a second browser does, and the other
  way round.
- **Browsers:** the VM tests use Chromium. The web client also targets Firefox and
  Safari; H.264 needs WebCodecs H.264 decoding, and without it the picture falls back
  to RemoteFX.

## Troubleshooting

| Where | Command |
|---|---|
| Web server, logins, gateway, native RDP logins | `journalctl -u plsrdpd` |
| PAM and session creation | `journalctl -u plsrdp-helper` |
| The session's agent (capture, H.264, audio, input, clipboard) | `journalctl _UID=$(id -u alice) _SYSTEMD_USER_UNIT=plsrdp-agent.service` |
| Plasma inside the session | `journalctl _UID=$(id -u alice)` |
| Logins at SDDM ending a remote session | `journalctl -t plsrdp-pam-hook` |
| plsrdp sessions | `loginctl list-sessions` (service `plsrdp`) |

- *"You are already logged in on this computer"*: the user has an active local
  graphical session; log it out first.
- *Black or frozen picture:* check the agent log for screencast errors. On hosts without
  a GPU, `softwareRendering` must stay on.
- *Login rate-limited:* after 10 failures in 15 minutes for an address or a user, logins
  from it or for them are refused until the oldest failure is 15 minutes old.
- *"Wrong username or password" with the right password:* the user is not in
  `allowedUsers`, or is root. `journalctl -u plsrdp-helper` says which.
- *"Log in from this server's own page":* the login came from a page on another site (or
  through a proxy that changes the origin). Open plsrdp's own address.

## Development

```sh
nix develop ../nix#plsrdp          # Rust toolchain and tools
cargo fmt --all --check
cargo clippy --workspace --all-targets -- -D warnings
cargo nextest run --workspace
nix build ../nix#plsrdp.tests.vm-browser -L    # one VM test (needs KVM)
nix build ../nix#plsrdp.spikes.s1-s4 -L        # the spike runs behind docs/spikes
```

The crates are `plsrdpd` (web server and gateway), `plsrdp-helper` (root PAM and session
helper), `plsrdp-agent` (in-session RDP server), `plsrdp-ipc` (their protocols) and
`plsrdp-testclient` (an RDP client for the VM tests). The tests are in `tests/vm-*.nix`;
design notes and findings from spikes are in `docs/`.

## License

AGPL-3.0-or-later. The vendored IronRDP web client is MIT OR Apache-2.0. H.264 is encoded
with OpenH264 built from source (BSD-2-Clause), or on the GPU through FFmpeg (LGPL/GPL,
linked dynamically). Cisco's patent licence for H.264 covers only Cisco's own binaries;
where that matters, set `h264.encoder = "vaapi"` (the GPU vendor's encoder, never
OpenH264) or `h264.enable = false`.
