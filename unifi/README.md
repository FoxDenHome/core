# unifi

Makes the UniFi gateway (a Dream Machine Pro Max) match nix. It replaced
`mikrotik/configure.py` and the two MikroTik routers. Plain Python, stdlib only, stateless like `dns/` and
`cdn/`: each run reads what's live, adds what's missing, fixes what differs
and deletes what nix doesn't declare.

```sh
./unifi.py plan [--only S]                 # diff the console against nix
./unifi.py apply [--only S] [--yes]        # APPLIES it (asks first)
python3 -m unittest                        # tests
```

| Section        | From (flake output)               | To                                     | API         |
| -------------- | --------------------------------- | -------------------------------------- | ----------- |
| `networks`     | `routers.json`                    | networks (VLANs, DHCP scopes, network boot, IPv6) | classic     |
| `mdns`         | `routers.json` (`mdns`)           | the mDNS reflector (all services) on those VLANs | classic, v2 |
| `vpn`          | `routers.json` + `vpn.py`         | WireGuard tunnels, s2s peers, route    | classic, v2 |
| `reservations` | `dhcp.json.router`                | client records with a fixed IP         | classic     |
| `dns`          | `dns.json` (`internal`)           | static DNS (records, forwarders)       | v2          |
| `portforwards` | `firewall.json.router` (`nat`)    | port forwards                          | classic     |
| `firewall`     | `firewall.json.router` (`filter`) | firewall policies, Internal → Internal/VPN | v2      |
| `firewall`     | `anubisSrc` (crawler lists)       | network lists, External → Internal blocks | classic, v2 |
| `ddns`         | `dns.json` (`dynDns` A), `dns.py dynamic-keys` | dynamic DNS: a ClouDNS DynamicURL per record | classic |
| `snmp`         | `unifi/secrets/dashboard.yaml`    | site SNMP v1/v2c community, every device's contact and location | classic |
| `ntp`          | `unifisync/ntp.py`                | the console's own NTP servers (tinytime by IPv4, pool.ntp.org) | classic |
| `apps`         | `udmApps`                         | foxIngress, foxMail, dashboard, network boot, … on the console | SSH      |

Sections run in that order, and each is planned again right before it's
applied, so reservations and policies can land on networks created by the
same run. `apply` refuses to delete more than `--max-deletes` (default 20).

## Setup

Environment:

| Variable                           | What                                                                                                                       |
| ---------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `UNIFI_HOST`                       | the console, `host[:port]`: `router.foxden.network`, whose Let's Encrypt certificate the system CAs verify |
| `UNIFI_CERT_SHA256`                | optional, pins a certificate instead (self-signed, or `UNIFI_HOST` an IP); breaks on renewal: `openssl s_client -connect $UNIFI_HOST </dev/null \| openssl x509 -noout -fingerprint -sha256` |
| `UNIFI_SITE`                       | classic site name, default `default`                                                                                       |
| `UNIFI_USERNAME`, `UNIFI_PASSWORD` | a local admin (UniFi OS → Admins, "Restrict to local access only"), with full Network access                              |

The WireGuard keys are in `secrets/wireguard.yaml` (sops): `WG_VPN_PRIVATE_KEY`,
`WG_S2S_PRIVATE_KEY`, `WG_CGHMN_PRIVATE_KEY` and `WG_CGHMN_PRESHARED_KEY`.
They're the old routers' own, so no peer or VPN client needed new keys.

Keys are only sent when a tunnel is created, never compared or re-sent. Until
the file exists the tunnels aren't created (UniFi would generate keys no peer
knows), and the rest of the run goes ahead.

Everything is local. It logs in to the console itself (`/api/auth/login`)
and uses the session with the APIs the Network web UI uses: the classic API
(`/proxy/network/api/s/<site>`) and v2 (`/proxy/network/v2/api/site/<site>`).
It never uses the official integration API (`/proxy/network/integration/v1`):
that only takes API keys, which need the console signed in to a UI.com
account, and it refuses sessions. Deploys have to work with the internet down.
Classic and v2 are undocumented; the endpoints and fields are the ones the
Network web UI sends (go-unifi and the community Terraform provider use the
same).

## Apps on the console

`apps` runs foxIngress, foxMail, the rack dashboard and an NTP server on the
console itself, as the routers did with containers. Nothing is installed on UniFi OS for it:

- nix (`nix/modules/lib/udm.nix`, flake output `udmApps`) builds each app as
  a static arm64 binary, with its config from the same flake outputs as
  before (`foxIngress.json.router`, `foxMail.json.router`,
  `dashboard/config.json`) and a hardened systemd unit.
- Each runs in a network namespace of its own, on a veth bridged into its
  VLAN's bridge (`br2`), at the address its host in
  `nix/landevices/udm-apps.nix` has: foxIngress
  10.2.2.1, foxMail 10.2.2.2 (`mailer`), the dashboard 10.2.2.3 (`status`),
  the UPS shutdown 10.2.2.4 (`upsguard`, see `dashboard/README.md`), the
  network boot server 10.2.2.5 (`pxe`, see `pxe/README.md`, whose image is
  deployed by `pxe/deploy.sh` instead).
  So the other sections give them DNS, reservations, firewall policies and
  the port forwards (80/443 → foxIngress) like any host. The console's own
  addresses wouldn't do: UniFi OS listens on 443 there.
  `nix/files/udm-netns.sh` sets the namespaces up; a timer puts a veth back
  into its bridge when UniFi rebuilds bridges.
- The NTP server (`ntpd/`, `foxden-ntpd`) is the exception: it runs in the
  console's own namespace and answers on every VLAN's gateway address
  (`10.<vlan>.0.1`, `fd2c:f4cb:63be:<vlan>::1`), which DHCP hands out as NTP
  server, but not on the WAN. UniFi OS only has an NTP client
  (`systemd-timesyncd`, which keeps the clock from tinytime, set by the `ntp`
  section; the UI takes no IPv6 there); `foxden-ntpd` hands
  that clock out, after checking it against tinytime itself (falling back to
  public servers), and tells clients it's unsynchronized when it can't.
- It goes over SSH as root (`UNIFI_SSH`, default `root@<UNIFI_HOST>`). Root's
  keys are declared in `nix/modules/lib/udm.nix` (`sshKeys`) and kept as a
  marked block of `/root/.ssh/authorized_keys`; lines outside it are left
  alone. The first key has to be put there by hand (or log in with the SSH
  password set in UniFi OS). The bundle lands in `/data/foxden` (kept across
  firmware updates), the units in `/etc/systemd/system` with a copy in
  `/data/foxden/units`. An app is reinstalled and restarted when a file's
  hash differs or its unit isn't enabled and running.
- After a firmware update: `foxden-restore.service` runs
  `/data/foxden/restore.sh` (`nix/files/udm-restore.sh`) at every boot. It
  recreates the apps' users and root's SSH keys and reinstalls, enables and
  starts the units from `/data/foxden/units`, so the apps and SSH come back
  without a run of `unifi.py`. The update to UniFi OS 6.1.13 (2026-12-30)
  went that way: every app came back by itself, and `unifi.py plan` had
  nothing to change afterwards. On 6.0.19 and 6.1.13 an update only deletes a
  fixed list of paths from the root overlay (`overlay_upgrade_cleanup` in
  `/usr/share/initramfs-tools/scripts/ubnt`: `/usr`, `/lib`, some of `/etc`
  and most of `/var`), which leaves our units in
  `/etc/systemd/system` and `/root` alone,
  so the restore unit is what survives. The unifios-utilities on-boot
  package doesn't: it lives in `/lib` and `/usr`, and `ubnt-dpkg-restore`
  only reinstalls Ubiquiti's own packages. If a later firmware wipes
  `/etc/systemd/system` too, log in with the UniFi OS SSH password and run
  `/data/foxden/restore.sh` once. App state lives in
  `/data/foxden/data/<app>` (foxMail's DKIM keys, the dashboard's
  certificate) and is kept when an app is removed.
- Secrets: an app's sops file under `secrets/` (`dashboard.yaml`:
  `SNMP_COMMUNITY`, `UNIFI_USERNAME`, `UNIFI_PASSWORD`, `ACME_DNS_AUTH_ID`,
  `ACME_DNS_PASSWORD`; `upsguard.yaml`: `TOKEN_NVR`, `UNIFI_USERNAME`, `UNIFI_PASSWORD`) becomes `/data/foxden/secrets/<app>.env` (0600).

foxMail sends through the SOCKS5 relay on icefox (port 25 is blocked at
home) and signs with the DKIM selector `mailer`, which `dns/dns.py` reads
from `http://mailer.foxden.network:9002/dkim.json`.

## How the MikroTik config maps

- **Addressing.** The gateway takes each VLAN's VIP from `routers.nix`
  (`10.<vlan>.0.1`, `fd2c:f4cb:63be:<vlan>::1`). The routers' own addresses
  (`10.<vlan>.1.1`, `.1.2`, ...) don't exist on it: DNS and NTP servers the
  plan points at them are handed out as the gateway, and the two routers'
  DHCP pools become one range. VLAN 1 (`mgmt`) is the console's default
  network. VLANs without IPv4 are unmanaged (layer 2 only).
- **mDNS.** The MikroTiks had no reflector, as everything that needed one
  shared `lan`. Since `iot` (VLAN 3) split off, the gateway reflects every
  service type between the VLANs with `mdns = true` (lan, iot), so AirPlay,
  HomeKit and printing still find each other. The site setting `mdns` holds
  the mode, the v2 global network config (`global/config/network`,
  Network 11) the networks.
- **IPv6.** Static ULA per VLAN with SLAAC, which is what every host in nix is
  addressed from. There's no public IPv6 (as on the routers), so clients have
  no IPv6 internet. A delegated prefix from the ISP on top is the way back.
- **Firewall.** The VLANs are in the Internal zone, like the MikroTik's
  `zone-local`; the WireGuard servers are in the VPN zone. nix's forward rules
  become Internal → Internal or Internal → VPN policies, by destination (rules
  without one go in both). Each pair has ICMP allows at the top and, at the
  bottom, an allow to cghmn (`100.64.0.0/10`) and a reject of new connections,
  all placed before UniFi's built-in allow-all. VPN → Internal is left to
  UniFi's default (allowed), as the routers accepted everything from `wg-vpn`.
  Rules differing only by port merge into one policy. Each policy's name ends
  in a hash of its content, so a changed rule is replaced rather than edited.
  Rules towards networks the gateway doesn't have (the routers' container
  subnets) are skipped with a warning. Every user-defined policy nix doesn't
  know is deleted, in every zone pair.
- **Blocked networks.** Like the routers' `alibaba-cloud` address list: the
  networks of Anubis' crawler lists (`blocklists.py`, read from the Anubis
  release nix ships, `nix build .#anubisSrc`) become UniFi network lists, and
  an External → Internal policy blocks new connections from each, ahead of
  the console's port-forward allows (so foxIngress, git SSH and every other
  forward). Outbound connections to them keep working. UniFi has no ASN
  blocking, and Region Blocking (by country) doesn't fit a cloud spread over
  every region. IPv4 only, as nothing at home is reachable over IPv6 from the
  internet. Network lists not named in `blocklists.py` are left alone.
- **DNS.** Same input and exclusions as `mikrotik/configure/dns.py`: ALIAS
  records flattened to the target's addresses, family zones left to public
  DNS, getflix and cghmn forwarders. UniFi's NS records are its forwarders
  (one per server), so nix's NS records are skipped. There's no NXDOMAIN, so the
  PlayStation domains the routers blackholed are blocked by content filtering
  instead (below). The console takes a wildcard name (`*.<name>`) only on A
  and AAAA records ("Invalid Hostname" on every other type), so wildcard
  CNAMEs (`*.tunnel.f0x.es`) are flattened to their target's local addresses,
  like ALIAS records.
- **Blocked domains.** Content filtering rules (`RULES` in
  `unifisync/contentfilter.py`), each on its own networks: retro and iot
  block the update and online service domains of the PlayStation (the ones
  the routers answered NXDOMAIN for) and the Nintendo Switch (Atmosphere's
  DNS MITM list, without `nintendowifi.net`, which Wiimmfi needs), so the
  jailbroken consoles there can't update, and have Ad Blocking on (category `ADVERTISEMENT`: StevenBlack's unified hosts
  list, which the console downloads for free and matches locally). A rule
  needs a category, and any but Ad Blocking needs a CyberSecure subscription
  (without one the UI refuses to save the rule). A network may be in only one
  rule. The console starts a CoreDNS and DNATs every DNS query from the
  rules' networks (port 53, IPv4 and IPv6, to whichever server) into it.
  Blocked names and their subdomains get `0.0.0.0` and `::` (TTL 3600), so
  connections fail at once, and each block is logged to
  `/var/log/ulog/content_filtering.log` on the console. DoH and DoT get past
  it. Every other content filtering rule is deleted, except those a cloud
  template manages.
- **Reservations.** Keyed by MAC and named after nix. Reservations nix
  doesn't declare are released (fixed IP off), but the client record stays.
- **WireGuard.** `wg-vpn` and `wg-s2s` become WireGuard servers on the same
  ports and addresses as on the routers, but in narrower subnets than the
  `/16`s: UniFi takes nothing wider than a `/20`, and wants a peer's own
  address inside the server's subnet and its allowed IPs outside it.
  `10.100.0.0/20` holds the portal's pool `10.100.10.0/24`; `10.99.0.0/21`
  (`::a63:0/117`) holds icefox (`10.99.2.2`) but not the `10.99.12.0/24`
  behind it. `wg-cghmn` becomes a WireGuard client,
  with `100.64.0.0/10` routed over it by a static route. icefox is the
  `wg-s2s` peer, with the subnets behind it as its allowed IPs, which
  UniFi routes. Its key and addresses are in `unifisync/vpn.py`: they were
  set by hand on the routers. `wg-vpn`'s peers belong to the VPN portal and are
  never touched. Every other WireGuard tunnel, `wg-s2s` peer and static route
  is deleted.
- **DynDNS.** The console's own DDNS keeps each dynamic A record of the public
  zones at the WAN address, as a `custom` service calling the record's
  ClouDNS DynamicURL. The keys come from `dns/dns.py dynamic-keys`: give
  `UNIFI_DDNS_KEYS` a file with its output, or the ClouDNS credentials
  (`CLOUDNS_AUTH_ID`, `CLOUDNS_PASSWORD`) to run it. Without either the
  section is skipped. Every other DDNS entry is deleted.
- **Port forwards.** On the WAN, with a TCP and UDP rule for the same target
  merged into `tcp_udp`. UniFi allows forwarded traffic and loops it back for
  LAN clients itself, so the hairpin rules have no counterpart.

Only user-defined entities are ever deleted. Networks the console can't
delete (the default one), WAN and VPN networks (the latter are `vpn`'s),
predefined policies and policies the console derives from other config
(`origin_type`, e.g. from port forwards) are left alone. Every static DNS
record is nix's: client names the console resolves itself aren't static
records.

## Not carried over

Nothing below is managed here, so it's either set up by hand once, moved or
gone:

- VRRP: there's one gateway now.
- `wg-vpn` peers: foxden-vpn-portal manages them on the console itself
  (`vpn/internal/registry`), so they are never touched here.
- The tunnels' MTU of 1280 (UniFi's default applies).
- Jumbo frames (a global switch setting), MSS clamping, e-mail settings.
