# foxden-dashboard

A small rack dashboard: a wireframe view of the rack on the left, and details for the selected device on the right. Each device shows its live front panel: drive bays with SMART state, switch ports, PDU outlets with power, and UPS meters. It's a single static Go binary with the UI embedded, and it runs on the UniFi console (see Deployment).

It polls devices directly and has no Prometheus dependency, so it keeps working when the monitoring host is down:

| Source | Used by |
|---|---|
| SNMP v2c | UPS, ATS, switches, routers, tape library, NVR sensors and disk I/O |
| node_exporter (`:9100`) | servers: load, memory, ZFS pools, disk inventory |
| tinytime's `/metrics` and `/status` (`:80`) | the GPS time server: GNSS and satellites, time sources, PTP clock offset, NTP and PTP clients |
| smartctl_exporter (`:9633`) | disk health, on by default wherever node-exporter is |
| UniFi Network API (local console) | PDU per-outlet power and switch PoE (their own SNMP has neither) |
| UniFi Protect API (on the NVR) | NVR disks, RAID, recording and cameras |
| UniFi OS API (on the Cloud Key) | Cloud Key system health and apps |

## Running

```sh
make                    # bin/foxden-dashboard (needs tsc and esbuild: nix shell nixpkgs#typescript nixpkgs#esbuild)
make test               # tsc + go vet + go test
SNMP_COMMUNITY=... UNIFI_API_KEY=... ./bin/foxden-dashboard -config config.json
./bin/foxden-dashboard -modules                 # list modules
./bin/foxden-dashboard -config config.json -check   # validate layout
```

`${VAR}` in the config is expanded from the environment, so secrets stay out of the file.

UniFi access never goes through the cloud. The module uses `$UNIFI_API_KEY` if it is set. Otherwise it logs in to the local console with `$UNIFI_USERNAME`/`$UNIFI_PASSWORD`, which works on any UniFi OS version. A local-only admin with the Network "View Only" role is enough.

## Config

The config places **module instances** in the rack. A module is a kind of hardware. Its preset knows the faceplate and how to poll it. An instance says where the device sits and how to reach it. To move a device, change its `u`. To add a second unit of the same model, add another entry with the same `module`.

```jsonc
{
  "title": "FoxDen Rack",
  "units": 23,                   // rack height
  "interval": "15s",
  "snmp": { "community": "${SNMP_COMMUNITY}" },
  "devices": [
    {
      "id": "bengalfox",
      "module": "supermicro-cse826",
      "u": 16,                   // lowest U occupied, counted from the bottom
      "address": "bengalfox.foxden.network"
      // "height": 2,            // defaults to the module's height
      // "options": { ... }      // module-specific, overrides the preset
    },
    {
      "id": "shelf", "module": "shelf", "u": 12, "height": 2,
      "children": [              // devices sitting side by side on the shelf
        { "id": "islandfox", "module": "mini-pc", "address": "...", "width": 2 },
        { "id": "tinytime", "module": "tinytime", "address": "..." }
      ]
    }
  ]
}
```

The loader rejects overlapping devices, devices outside the rack, duplicate ids and unknown option keys.

### Drive bays

`server`-based modules take `bays.slots`. It lists one entry per bay, row by row from the top left as seen from the front. Each entry says which disk belongs in that bay:

- `phy:N`: the disk on SAS expander phy N, read from the kernel's by-path name. This is the CSE-826 default (`phy:0` … `phy:11`).
- `serial:XYZ` or `wwn:0x…`: a specific disk.
- `""`: a bay that is never populated.

If a bay lights up in the wrong place when you check with the identify LED, reorder the list:

```json
"options": { "bays": { "slots": ["phy:3","phy:2","phy:1","phy:0", "..."] } }
```

Disks that don't sit behind a front bay, like NVMe drives, boot disks and every disk of a server without `bays`, are listed as **Internal SSDs** and **Internal HDDs** in the details panel. They count toward the device's status but aren't drawn on the rack.

A server can set `"show_disks": true` to draw them on its faceplate anyway, as separate SSD and HDD groups after the bays. This suits machines whose bay layout is unknown, like icefox at OVH, or internal disks worth seeing at a glance, like the NVMe drives in bengalfox and islandfox.

Most SMART error counters flag at any non-zero value. CRC errors, reallocated sectors, SAS grown defects and NVMe media errors are lifetime counts where an old value is normal, so these only warn when they **increase** while the dashboard is running. The baseline is kept in memory, so after a restart the dashboard takes the current values as the new baseline.

### Remote sites

Machines outside the rack go under `remote`. They're drawn below the rack, grouped by site, and use the same modules:

```json
"remote": [
  { "name": "OVH", "devices": [ { "id": "icefox", "module": "server", "address": "icefox.foxden.network" } ] }
]
```

### Ports

Switch modules take `groups`, and `ports` lists interface names (`ifName`) with brace ranges. RouterOS ports renamed to their role are mapped like this:

```json
"groups": [
  { "label": "SFP+",  "ports": "sfp{1..11},wan",  "labels": "{1..12}", "rows": 2 },
  { "label": "SFP28", "ports": "vlan-mgmt,sfpx2", "labels": "1,2",     "rows": 2 }
]
```

`#N` matches by ifIndex instead.

A group's ports fill its rows left to right; `"flow": "column"` numbers them down each column instead (1 above 2, 3 above 4), as the UniFi presets do.

### PoE and SFP

The UniFi switches' SNMP agents report neither per-port PoE nor SFP modules, so a switch module reads both from the controller when given a `unifi` block (same fields and credentials as the PDU). Signal loss on a module only shows in the port's details and never warns, since what's on the far end (a desktop) may just be off. The controller's port N is the Nth port across all `groups`:

```json
"options": { "unifi": { "controller": "https://router.foxden.network", "mac": "74:fa:29:8a:c2:c3" } }
```

### Power feeds

A device that can't meter itself can borrow readings from whatever feeds it. `power` lists PDU outlets or PoE ports by device id and slot id (outlet number, or the port's `ifName`):

```json
{ "id": "bengalfox", "power": [
  { "device": "pdu-rack", "slot": "3", "label": "PSU 1" },
  { "device": "pdu-rack", "slot": "4", "label": "PSU 2" }
] }
{ "id": "tinytime", "power": [ { "device": "switch-rack", "slot": "0/12", "label": "PoE" } ] }
```

The device gets a **Power** section with each feed and the total, and its draw is added to its summary. If one of several feeds is off, the device turns yellow, since it's running without its spare. The feeding outlet or port in turn shows what it powers. Readings are merged when the UI fetches the rack, so they're always the feeding device's latest. A UniFi PDU outlet the controller has left unnamed ("Outlet N") or named after the MAC it saw is named after the devices it feeds.

### Transfer switch

The ATS is mounted at the back and all it adds is which feed is live, so it doesn't get a slot. Attach it to the UPS it feeds instead, and it shows up as A/B indicators on the UPS:

```json
"options": { "ats": { "model": "cyberpower", "address": "ats-rack.foxden.network" } }
```

### Time servers

The `tinytime` module reads the `tinytime_*` metrics of tinytime (`tinytime/` in this repo: ESP32-P4 firmware that disciplines its PTP clock to GPS PPS and serves NTP and PTP from it) at `http://<address>/metrics`, and the detail that would be one Prometheus series per satellite or client from its JSON at `http://<address>/status` (options `metrics` and `status` override the URLs). It shows **GNSS** (fix, satellites per constellation, DOP, the receiver's time accuracy, PPS quantization error, antenna, jamming, survey-in, leap seconds), **Time sources** (PPS and NMEA like chrony's sources and sourcestats: state, offset, standard deviation, reach), **PTP clock** (lock, offset at the last PPS edge, RMS offset, recent offsets, frequency correction), **NTP** and **NTP clients**, **PTP** and **PTP clients** sections, GPS, PPS, Lock and PTP LEDs on the faceplate, and one signal meter per tracked satellite (used ones green; click one for elevation, azimuth, quality and health). Firmware without `/status` shows only what `/metrics` has. The PTP grandmaster only starts at the first lock, so it being down before then is a warning, not critical.

### Tape library

`ibm-ts3100` shows the library's global status, model, serial, firmware revisions (BDT-MIB) and uptime over SNMP, with the status on a single faceplate LED. Its agent serves nothing else beyond MIB-II: no IBM-3100-MIB, and no drive, slot or cartridge tables.

### NVR

`unifi-unvr` reads disks (health, temperature, power-on hours, bad sectors), RAID, recording and cameras from the Protect API on the NVR itself, at `https://<address>`. It logs in with `$UNIFI_USERNAME`/`$UNIFI_PASSWORD`, so the same local view-only user has to exist on the NVR, or it uses an API key from `$NVR_API_KEY`. SNMP adds load, memory, temperatures, fans, voltages and per-disk I/O rates.

### Cloud Key

`unifi-cloud-key-gen2-plus` reads the console's own `/api/system` and the Network app's sysinfo at `https://<address>`, with the same UniFi credentials as the other UniFi modules. It has no SNMP agent. It shows firmware, uptime, CPU load and temperature, memory, eMMC usage, link, internet reachability and the installed apps, with Console, Network and Internet LEDs on the faceplate. The HDD bay and battery aren't reported (ours has neither). A spare WAN without a cable shows as off. It's only critical when no WAN is plugged in at all.

### Dream Machine

`unifi-dream-machine-pro-max` is the gateway console (`unifi`). It shows everything the Cloud Key does, plus the front ports and drive bays. The ports come from the Network app's own device entry (`stat/device/<mac>`, the console's MAC unless `mac` is set). By default these are RJ45 1–8, the 2.5G WAN (port 9) and SFP+ 1–2 (ports 10–11), and `ports` can regroup them. The drive bays come from UniFi OS' `ustorage`. Ports that are down and empty bays show as off, and a disk that isn't healthy is critical.

## Adding a module

Modules live in `internal/modules/`, and each calls `register(Spec{...})` from `init()`.

- **New model of existing hardware.** Register a preset that calls an existing constructor with different defaults. For example, a new switch is `newSwitch(switchOptions{Groups: ...})`, and a new chassis is `newServer(serverOptions{Bays: ...})`.
- **New kind of hardware.** Implement `Driver`:
  - `Skeleton()` returns the faceplate with every slot `unknown`.
  - `Poll(ctx)` returns a `rack.State` that fills the faceplate groups (`bay`, `port`, `outlet`, `meter`, `led`) and the detail sections.

The UI (TypeScript, `web/src/app.ts`, bundled by esbuild into the embedded `internal/web/static/app.js`) is generic over those group kinds, so a new module needs no frontend work.

## CI

`.forgejo/workflows/dashboard.yml` runs `make test` and checks `config.json` in PRs that touch `dashboard/`.

## Deployment

It runs on the UniFi console (`status.foxden.network`, 10.2.2.3): nix builds it (`nix/packages/foxden-dashboard`, vendor hash in `vendor-hash.txt`) as a static arm64 binary, and `unifi/unifi.py apply --only apps` installs it with this `config.json` (`tls.cache_dir` pointed at its data directory) as a systemd unit. See `nix/modules/lib/udm.nix`. Its environment (`SNMP_COMMUNITY`, `UNIFI_USERNAME`, `UNIFI_PASSWORD`, `ACME_DNS_AUTH_ID`, `ACME_DNS_PASSWORD`) comes from `unifi/secrets/dashboard.yaml` (sops), and `ACME_DNS_ZONE` from nix. After changing Go dependencies, update `vendor-hash.txt`.

### UPS shutdown

`cmd/foxden-upsguard` powers the NVR off when `ups-rack` (an Eaton, which UniFi can't use) runs low. It runs on the router as an app of its own (`upsguard.foxden.network`, 10.2.2.4), configured in `nix/modules/lib/udm.nix`:

The NVR shuts down after 5 minutes on battery, at 10 minutes of runtime left, or when the UPS reports a depleted battery. Three readings in a row, 10 seconds apart, have to agree. While the UPS can't be read, nothing is shut down.

It uses UniFi OS's own UPS shutdown (`/api/ups/peer/*`, undocumented, read from unifi-core 6.0.19), in the place of a console that has a UniFi UPS. Each console has to be paired once, with the login of its owner, which isn't stored. The console then keeps a token (`TOKEN_NVR` in `unifi/secrets/upsguard.yaml`) that allows pinging it, powering it off and unpairing. Until then nothing happens to it, and Grafana alerts ("UniFi UPS shutdown not working"). As root on the router:

```sh
set -a; . /data/foxden/secrets/upsguard.env; set +a
export CONFIG_FILE=/data/foxden/apps/upsguard/config.json
upsguard=/data/foxden/apps/upsguard/bin/foxden-upsguard
$upsguard pair nvr      # asks for the owner's login
$upsguard test nvr      # dry run: the console only logs it
```

Pairing a console with a real UniFi UPS replaces this pairing, and the other way around.

A console that powered off stays off until its power is cut and restored. If mains returns before the UPS is empty, `foxden-upsguard` does that for the NVR, by cycling its outlet (12 on `pdu-rack`). It does so once per outage, and only if all of this holds:

- it shut the NVR down itself (remembered in `/data/foxden/data/upsguard/state.json`, so also across restarts)
- mains has been back, and the NVR not answering, for 10 minutes without a break
- the battery is at 50% or more
- the outlet is on and draws at most 10 W, so the NVR really is off

The router is left running until the UPS is empty, on purpose. Shut down, it would stay off if mains returned before that, and nothing could turn it back on remotely. If it loses power instead, it starts by itself once mains is back.

Switching outlets takes a local UniFi admin (`UNIFI_USERNAME`, `UNIFI_PASSWORD` in `unifi/secrets/upsguard.yaml`) with full access to Network; UniFi has no narrower role for it. Create it on the router, restricted to local access. `$upsguard outlet nvr` (as above) then shows the outlet without switching it. While that doesn't work, Grafana alerts ("NVR won't come back after an outage"), as it does when the NVR stays off.

Don't use UniFi's Device Auto-Recovery for the NVR: it refuses consoles of their own ("not adopted"), and doesn't know about the UPS, so it could turn the NVR back on during an outage.

### HTTPS

With a `tls` block the dashboard also serves HTTPS, plus a redirect from plain HTTP:

```json
"tls": {
  "domain": "status.foxden.network", "email": "ssl@foxden.network",
  "cache_dir": "/data", "dns_auth_id": "${ACME_DNS_AUTH_ID}",
  "dns_password": "${ACME_DNS_PASSWORD}", "dns_zone": "${ACME_DNS_ZONE}",
  "listen": ":443", "http_listen": ":80"
}
```

The certificate comes from Let's Encrypt over DNS-01. `_acme-challenge.<domain>` is a CNAME to `_acme-challenge.<domain>.<dns_zone>`, in a ClouDNS zone of its own. The dashboard adds its challenge there through the ClouDNS API as a sub-user that may only edit that zone, waits until pns41-44 serve it, and deletes it afterwards. The zone comes from `dns/dns.py acme-zones`, and the sub-user (`ACME_DNS_AUTH_ID`, `ACME_DNS_PASSWORD`) from `dns/acme-subusers.sh`. While `dns_auth_id` is empty, HTTPS stays off, so the same config runs locally. The account key and certificate live in `/data` and are renewed 30 days before expiry.
