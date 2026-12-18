# FoxDen VPN

A WireGuard client manager for macOS and Linux, plus a small self-service portal for registering devices.

- **`foxden-vpnd`** is the root daemon. It owns the device key, brings the tunnel up when away from home and down when at home, and keeps the endpoint fresh.
- **`foxden-vpnd tray`** is the menu bar / system tray applet. It is the same binary as the daemon (`foxden-vpn-tray` is a link to it), so the two never drift apart. On macOS it is a native `NSStatusItem`, and on KDE Plasma a StatusNotifierItem. Its dialogs are native too. On Linux they are Kirigami windows run with Qt 6's `qml` tool, and folders are picked through the XDG desktop portal (KDE's file dialog on Plasma). Where those are missing, `kdialog` or `zenity` stand in.
- **`foxden-vpn-portal`** runs on islandfox. Users log in with Kanidm and add, replace or remove their own devices.
- **`foxden-vpn-edge`** runs on islandfox too. It publishes local ports of registered devices, like ngrok (see **Exposing local ports**).

## How it fits together

```
 laptop                                   islandfox                         gateway
┌──────────────────────┐   Kanidm login  ┌───────────────────┐  UniFi API  ┌──────────────────┐
│ tray ──unix socket── │ ──────────────▶ │ foxden-vpn-portal │ ──HTTPS────▶│ UniFi console    │
│        foxden-vpnd   │                 └─────────┬─────────┘             │ (unifi)          │
│          │     ▲     │                           │ Fastly API            │  wg-vpn peers =  │
│          │     │     │                           ▼                       │  the database    │
│          │     └─────┼──── GET blob ───── cdn.foxden.network             └────────▲─────────┘
│          └───────────┼──────────── WireGuard (vpn.foxden.network:13231) ──────────┘
└──────────────────────┘
```

**The gateway's `wg-vpn` peers are the only database.** These are the WireGuard users of the UniFi console's `wg-vpn` server. UniFi peers have no comment field, so a portal-managed peer carries its owner in its name, `<device>@<user>`. `@` appears in neither device names nor user names. Its addresses are the peer's interface addresses (`interface_ip`, `interface_ipv6`). The portal talks to the console like `unifi/` does: a local admin session against the APIs the Network web UI uses, never the cloud.

**Provisioning goes through the CDN, not the portal.** For every peer, the portal publishes a blob to the `vpn_peers` Fastly dictionary at `https://cdn.foxden.network/vpn/peers/<sha256(pubkey)>`. The blob is a NaCl box from the `wg-vpn` server key to the device key; WireGuard keys are plain Curve25519 keys, so no extra key material is involved. It holds everything the client needs:

- its addresses
- the server key and port
- DNS servers and domains
- the per-VLAN prefixes and LAN resolvers (each UniFi network's subnets and gateway addresses), plus static networks such as `s2s` (the sites behind the gateway's `wg-s2s` tunnel, 10.99.0.0/16)

Only the device can open its blob, and only the holder of the `wg-vpn` key can have made it. The client pins that public key (`-server-key`). UniFi never hands out a server's private key, so the portal gets it from its secrets (`WG_VPN_PRIVATE_KEY`, the same key as `unifi/secrets/wireguard.yaml`). The portal checks it against the public key the console serves before sealing anything, so a stale key publishes nothing rather than blobs that won't open.

### What keeps working when things are down

| Down | Effect |
|---|---|
| Kanidm | Nobody can register or change devices. Every existing device keeps connecting. |
| islandfox / the portal | Same as above. Peers live on the gateway, blobs live on Fastly, and clients also cache their blob locally. Changes made on the gateway directly reach the CDN once the portal is back. |
| Fastly | Clients keep their cached configuration. Only never-provisioned devices are stuck. |
| gateway | Nothing connects. The gateway is a single box: there is no backup to fail over to. |

Only changes need Kanidm. As an admin breakglass, you can still add a peer in the UniFi UI (Settings → VPN → VPN Server → wg-vpn) by hand. `unifi/unifi.py` never touches `wg-vpn` peers.

## Client behaviour

- **First start** generates a key in the state directory (`/var/lib/foxden-vpn`, or `/Library/Application Support/FoxDen VPN`). The tray then offers **Log In and Register…**: you log in to the portal with Kanidm, pick which of your devices this is (or name a new one), and the device configures itself right away, without waiting for the CDN. Once registered, the tray offers:
  - **Register as a Different Device…**, to fix a misclick: the key moves to the device you pick, and the entry it came from is removed.
  - **Regenerate Key…**, which makes a new key and registers it as the same device. The old key keeps working until the portal has accepted the new one.

  The portal changes nothing until the device proves it holds the key. It redirects to a one-shot listener of the tray on `127.0.0.1` with a short-lived signed token and a challenge sealed to the key. The daemon opens the challenge and only then does the portal register the key, returning the device's sealed configuration. A link carrying someone else's key therefore cannot register it: the challenge lands on your machine, which cannot open it. **Show Public Key…** and **Copy Public Key** remain for registering by hand. Until a device is registered, the daemon checks for its blob every 30s. **Refresh Configuration** checks immediately, shows "Refreshing…" while it runs, and reports the result as a notification.
- **LAN or WAN.** The laptop counts as at home only when both of these hold:
  - it has an address in a FoxDen VLAN
  - that VLAN's own resolver (for example `10.2.0.1`) answers `vpn.foxden.network` with an internal address

  The query is bound to the physical interface and bypasses `/etc/hosts`, so a hotel that also uses `10.2.x.x` can't fool it. Detection reruns on every change of network attachment (polled every 2s) and every 30s.
- **At home the tunnel stays up.** The other VLANs, such as the BMCs on mgmt, are only reachable through it, so they are limited to registered devices. The VLAN you are plugged into is reached directly and never tunneled; the tray marks it "you are here". The VPN subnet is not tunneled at home either: the gateway already routes it, and tunneling it would send replies to other VPN clients into the tunnel with a LAN source address, which the gateway drops. For the same reason, on Linux, packets from your address in the VLAN you are plugged into always leave directly: they are replies to other VLANs reaching you there (Home Assistant pinging the PC, shutdownd), which the gateway would drop in the tunnel. At home the tunnel always runs as split, even with Full Tunnel selected. It still dials the public endpoint, since the gateway's WireGuard only listens on its WAN address. You count as home when you hold an address in a FoxDen VLAN and that VLAN's resolver names its own address under `foxden.network` (a PTR lookup), which a network that merely reuses our address ranges won't do.
- **Endpoint tracking.** Away from home, `vpn.foxden.network` is re-resolved every 60s and on every network change. Internal answers are dropped: the tunnel's own split DNS returns those. If only internal answers come back, public resolvers are tried, and the last good endpoint is kept. IPv4 candidates come first. If a handshake fails for 20s while traffic is waiting, the client rotates to the next candidate and re-resolves.
- **Split tunnel** is the default. It routes only the VPN subnet and the enabled VLANs, over IPv4 and IPv6 (ULA and public prefixes), and sets per-domain DNS: `foxden.network` plus the reverse zones. It is on demand: there is no keepalive, so WireGuard only handshakes when traffic needs it. After `-idle-timeout` (5m) without traffic, the session is dropped completely, and the next packet brings it back.
- **Full tunnel** routes `0.0.0.0/0` and `::/0` and sends all DNS through the tunnel, with a 25s keepalive.
  - Linux uses wg-quick-style fwmark policy routing (split mode does too, so the tunnel never carries its own packets).
  - macOS uses /1 routes plus a host route for the endpoint via the physical gateway. Split mode adds the same host route whenever the endpoint is inside a tunneled prefix.
- **Networks.** Each VLAN, `s2s` and `containers` can be toggled for split mode under **Networks**. All are on by default.
- **Backends.**
  - Linux: kernel WireGuard via netlink, falling back to embedded wireguard-go if the module is missing.
  - macOS: wireguard-go on a `utun`.
- **DNS.**
  - Linux: systemd-resolved, via `resolvectl` on the tunnel link.
  - macOS: `/etc/resolver/<domain>`. In full tunnel mode it also overrides `networksetup` DNS, saving the old values to disk so a crash gets undone on the next start.

`foxden-vpnd status` dumps the daemon state. `foxden-vpnd pubkey` prints the key.

**Kerberos:** once registered, the tray keeps a Kerberos ticket for the device's owner (`user@FOXDEN.NETWORK`) in the desktop session's default credential cache, so SMB works without a password: Dolphin/gvfs `smb://nas.foxden.network` or `mount.cifs -o sec=krb5` on Linux, Finder's **Connect to Server** or `mount_smbfs` on macOS.
- **How the ticket is obtained:** PKINIT. The tray has its own key in `~/.local/share/foxden-vpn/`. The daemon proves the device to the portal with its WireGuard key, using the same sealed challenge as enrollment, and the portal signs a 24h client certificate for the owner the gateway has on record. `kinit` then runs with that certificate.
- **Revocation:** removing or replacing a device in the portal stops new certificates, and the last one expires within a day.
- **Renewal:** tickets renew every 18h, and "Get New Ticket" in the **Kerberos (SMB)** submenu renews immediately.
- **Requirements:** `kinit` from krb5 on Linux. macOS uses its own Heimdal `/usr/bin/kinit` (never one from Homebrew or Nix, whose cache the SMB client would not read), with an RSA session key. The tray sets the per-user default `org.h5l.hx509 AllowHX509Validation`, because otherwise Apple's Heimdal checks the KDC's certificate only against the keychain's CAs and ignores the PKINIT CA it is given. The KDC is found through the `_kerberos` SRV records, so the device needs the VPN or the LAN.
- **Trust setup:** the KDC (`services/auth/kerberos.nix`) trusts the PKINIT CA in `nix/files/kerberos/pkinit-ca.pem`. The CA key lives in sops for the portal only. The KDC's own certificate is `pkinit-kdc.pem`, with its key in sops for the KDC.

**NAS shares:** the **NAS Shares** submenu has a toggle for each SMB share the device's owner may use: the public `share`, plus their own home share. The list comes from the NAS's ksmbd config, through the portal, inside the device's sealed configuration.
- **Toggling:** the first toggle asks for a folder. If the folder isn't empty, the share goes into a subfolder named after it. After that it's an on/off toggle, and **Change Folder** moves a share.
- **Re-mounting:** enabled shares are mounted again at login, every minute while missing, and after each new Kerberos ticket. The folders and toggles live in `~/.config/foxden-vpn/mounts.json` (`~/Library/Application Support/foxden-vpn/mounts.json` on macOS).
- **How it mounts on macOS:** the tray runs `mount_smbfs -N //<user>@<host>/<share>` itself, as you: macOS lets users mount onto folders they own, and the SMB client only sees your own Kerberos ticket. There is no SMB Direct; macOS uses multichannel by itself.
- **How it mounts on Linux:** the daemon mounts as root with `sec=krb5,cruid=<you>`, so the kernel's `cifs.upcall` uses your Kerberos ticket. You need `cifs-utils`.
  - It mounts only onto an empty folder you own, without symlinks, and identifies you by the control socket's peer credentials.
  - It only unmounts CIFS mounts made for your uid.
  - Mounts are always `nosuid,nodev`, and home shares get private modes.
- **Mount options on Linux, best first:** SMB 3.1.1, then
  1. SMB Direct with multichannel
  2. SMB Direct
  3. TCP with multichannel
  4. plain TCP

  SMB Direct is only tried at home, with an `ACTIVE` RDMA port, against the NAS's RDMA host. The menu shows which transport won.

**Features:** optional parts of the daemon, switched on per device under **Features** in the tray. The choice is device state, kept in the daemon's settings (`features`); every feature starts out off. They live in `internal/features`.

- **shutdownd** (Linux): lets HomeAssistant shut the machine down on request. It is [shutdownd](https://github.com/FoxDenHome/shutdownd) built into the daemon, with the same protocol: mTLS on TCP 6666, `POST /shutdown` schedules a poweroff in a minute (`shutdown -P +1`), `POST /abort` cancels it. Only the holder of the certificate pinned in `internal/features/shutdownd-server.pem` gets in. The machine's own identity is `/var/lib/foxden-vpn/shutdownd/cert.pem` (0600). The host firewall must let TCP 6666 in. `foxden-vpnd -features shutdownd` makes it on by default until it is switched off in the tray; on NixOS workstations `foxDen.vpn.shutdownd = true` (`nix/profiles/workstation/vpn.nix`) passes that and opens the port.
  - **Replacing the standalone shutdownd:** at start the daemon looks for a `shutdownd.service` installed by shutdownd's `install.sh` or by older versions of the daemon (which downloaded it). It disables it and removes its unit files, polkit rule and `/usr/bin/shutdownd`, and switches the feature on if the old service was enabled or running. The feature takes over the old `/etc/shutdownd/cert.pem`, so HomeAssistant keeps trusting the machine. A unit from the Nix store is left alone (NixOS hosts used the removed module `foxDen.services.shutdownd`; its identity is taken over from `/var/lib/shutdownd` or, on impermanent hosts, `/nix/persist/system/var/lib/shutdownd`).

**Exposing local ports:** `foxden-vpnd expose` publishes a port of this machine until you stop it. Being residential, it offers two things:

```sh
foxden-vpnd expose http 3000             # https://<random>.tunnel.f0x.es -> localhost:3000
foxden-vpnd expose tcp 192.168.1.5:22    # tcp://tunnel.f0x.es:<random port> -> 192.168.1.5:22
foxden-vpnd expose -name demo http 8080  # ask for https://demo.tunnel.f0x.es
```

- **http:** the edge terminates TLS with a `*.tunnel.f0x.es` certificate and passes the plain bytes on, so the port normally serves HTTP/1.1. Plain HTTP is redirected to HTTPS.
- **tcp:** a random port in 30000-30199, passed through as is.
- **How it connects:** the edge's control service is not reachable from the internet, so the VPN has to be up. The device's configuration says where it is: port 4443 on the edge's LAN addresses, reached through the tunnel like the rest of lan, or directly at home. The CLI connects over QUIC and carries every public connection as a stream of that one connection, so the gateway never changes per tunnel. Each line it prints is one incoming connection, with the client's real address.
- **Who may:** the CLI runs as you and connects the streams itself; the daemon only vouches for the device. It proves the device to the portal with the WireGuard key, as for Kerberos, and hands the CLI a ticket that is good for 2 minutes. The edge asks the portal whose ticket it is. Up to 10 tunnels per device.
- **Lifetime:** a tunnel lasts as long as the CLI. If the connection drops, the CLI reconnects and gets the same name or port back: a closed tunnel's address stays reserved for its device for 10 minutes. Removing or disabling the device closes its tunnels within 5 minutes.
- **From the tray:** **Expose Local Port** lists the ports listening on this machine, with the owning process where it is one of yours (`/proc` on Linux, `lsof` on macOS). Ports in the kernel's ephemeral range are left out, because they belong to helpers such as an IDE's. Clicking one, or **Other Target…** for any port or `host:port`, opens a form to choose HTTPS or TCP. For HTTPS you can give a name; for TCP, a public port picked from the edge's range. Either is random if left at its default. Well-known non-HTTP ports such as 22 start out as TCP. The form is a Kirigami window on Linux and an `NSAlert` on macOS. The address is copied to the clipboard once the tunnel is up. Each published port then gets its own menu item below, showing where it forwards to, its state, its connection counts and the last client, with **Copy Address**, **Open in Browser** and **Disconnect**. The tunnels run in the tray, so quitting it closes them. When the tray restarts into a new version, it hands them over and they come back under the same addresses.

**Authorized SSH keys:** **Authorized SSH Keys…** in the tray shows which keys may log in to this machine over SSH, next to the keys the FoxDen servers accept for you.
- **This Machine** is your `~/.ssh/authorized_keys`. You can remove keys, paste new ones, or add one of the keys listed below it. Saving rewrites only this file. Comments, options and untouched lines stay as they were. Keys are checked before saving, and the file stays private (sshd's `StrictModes`). If the file is a symbolic link, for example from home-manager, it is shown but not changed.
- **Kanidm** lists your Kanidm SSH keys, by label, and marks the ones that are also authorized here. They are read only: the tray never changes Kanidm, so add or remove them there. They are read the way `kanidm-unixd` reads them on the servers, as Kanidm's anonymous account, from `-kanidm-url` (`https://auth.foxden.network`). Your Kanidm name comes from the device's Kerberos ticket, so the list appears once the device is registered.
- **Your Keys** are the public keys in `~/.ssh/*.pub`, offered for adding.
- **The dialog** is a Kirigami window on Linux. Without Kirigami, zenity shows the Kanidm keys and then opens the file in a text editor. On macOS it is an `NSAlert` with the same two parts.

**Updates:** the tray is the daemon's own binary, and the two stay in lock step. The daemon reports its build ID (a hash of its executable) and where its executable is, resolved through symlinks. Whenever the tray's build differs from the daemon's, the tray re-executes that file as `tray`, carrying its exposed ports over. A change to tray code alone counts too, since it changes the shared binary. It waits until the file on disk hashes to the daemon's build, so it never starts a half-written binary or one the daemon has not been restarted into. Any updater, including a future self-updater, only has to replace the binary and then restart the daemon. On Nix the reported path is the new store path.

## Install

Linux (systemd; members of `wheel` may control the daemon):

```sh
sudo make install-linux
```

macOS, built on a Mac because the tray links AppKit (members of `admin` may control the daemon). The one binary lives in `/Applications/FoxDen VPN.app`, where the tray has to run to stay out of the Dock. The daemon runs from there too, and `/usr/local/bin/foxden-vpnd` links to it:

```sh
sudo make install-macos
```

Nix: `pkgs.foxden-vpn` (`nix/packages/foxden-vpn`) contains `foxden-vpnd` (daemon and tray, with `foxden-vpn-tray` linking to it), `foxden-vpn-portal` and `foxden-vpn-edge`.

## One-time server setup

1. **Fastly:** `cdn/cdn.py apply`. This creates the `vpn_peers` dictionary and the VCL that serves it. `cdn/` only owns the dictionary; its items belong to the portal.
2. **UniFi user:** on the console (UniFi OS → Admins & Users), a local-access-only admin `vpn-portal` that may administer the Network app. It needs to read networks and to change the `wg-vpn` server's peers. The portal reaches the console at `router.foxden.network` (option `unifiHost`), and the system CAs verify its Let's Encrypt certificate.

3. **Secrets:** add a `foxden-vpn-portal` entry to `nix/secrets/islandfox.yaml`, in EnvironmentFile format:

   ```
   UNIFI_PASSWORD=...     # the vpn-portal admin's
   WG_VPN_PRIVATE_KEY=... # wg-vpn's private key, WG_VPN_PRIVATE_KEY in unifi/secrets/wireguard.yaml
   FASTLY_API_TOKEN=...   # a token with global scope on the cdn.foxden.network service
   SESSION_SECRET=...     # any long random string; if unset, sessions reset on restart
   ```

4. Deploy islandfox. The portal is `portal.foxden.network` (host `portal` in `nix/systems/x86_64-linux/islandfox/auth.nix`, Kanidm client `portal`). Login is limited to Kanidm's `login-users` (option `oAuthGroup`).

### Expose edge

`foxden-vpn-edge` runs on islandfox as host `tunnel` (`tunnel.f0x.es`, 10.2.11.43; `nix/modules/nixos/services/auth/vpn-edge.nix`).

- **Routing:** foxIngress sends `tunnel.f0x.es` and `_.tunnel.f0x.es` (every name below it) to the edge's PROXY ports 81/444. The gateway forwards TCP 30000-30199 to it directly (port forwards from nix, `unifi/unifi.py`). `*.tunnel.f0x.es` is a CNAME to `tunnel.f0x.es`, whose address dyndns keeps current. On the LAN, the gateway answers `tunnel.f0x.es` with the edge's internal addresses. UniFi takes no wildcards, so the names below it resolve through public DNS (see `unifi/README.md`).
- **Control service:** UDP port 4443 (QUIC) is neither forwarded nor behind foxIngress. VPN clients reach it like any LAN host. The portal puts its location into every device's configuration, along with the TCP port range, which the tray offers in its form.
- **Certificate:** the wildcard needs DNS-01. `_acme-challenge.tunnel.f0x.es` is a CNAME into the ClouDNS zone `tunnel-f0x-es.acme.foxden.network`, and lego's `cloudns` provider writes the challenge there as an API sub-user that may only edit that zone. The edge picks up renewals by itself.

To set it up:

1. `dns/dns.py apply --only cloudns`, which creates the CNAME, the ACME zone and the wildcard CNAME `*.tunnel.f0x.es` → `tunnel.f0x.es`.
2. `dns/acme-subusers.sh`, which makes the API sub-user for `tunnel-f0x-es.acme.foxden.network` and writes it into the `foxden-vpn-edge-acme` entry of `nix/secrets/islandfox.yaml`.

3. Run `unifi/unifi.py apply`: its `portforwards` and `dns` sections cover the port forwards and the LAN name, `apps` covers foxIngress.
4. Deploy islandfox.

### Existing peers

Peers created by hand (`fennec`, `capefox`, …) have no owner, so no one sees them in the portal. They still get provisioning blobs. To hand one to a user, rename it to `<device>@<user>` in the UniFi UI.

New devices get the first free address in `10.100.10.0/24`. The IPv6 address embeds the IPv4 one: `10.100.10.4` becomes `fd2c:f4cb:63be::a64:a04`. Using an existing device name replaces that device's key and keeps its addresses, which is what a reinstalled laptop wants.

## Development

```sh
make test   # unit tests, including the portal against a fake UniFi console and a fake Fastly API
```

The Linux tunnel code has been exercised end to end in unprivileged network namespaces (`unshare -rnm`), against a real WireGuard peer. That covered:

- kernel and userspace backends
- split routes and on-demand handshakes over IPv4 and IPv6
- network toggles and the idle drop
- full tunnel policy routing
- LAN detection, disable and clean shutdown

The macOS code paths compile but have not been run on a Mac yet.

The `wg-vpn` server key is `h+EFbAdOxcqVG1+hglSUam1AaDb2ly80bxBunYGvhWU=`.
