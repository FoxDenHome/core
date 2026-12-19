# tinyden

A small file vault for a safe. An ESP32-P4 keeps two (up to four) USB sticks
as a checksummed mirror and serves them over SFTP. Logins use the SSH keys
people already have in Kanidm.

- **SFTP and a web UI.** There is no shell. Each user gets their own
  directory, `/<user>`, created at first login. The web UI
  (https://tinyden.foxden.network/, LAN only) logs in with Kanidm and
  browses, uploads, downloads, renames and deletes in it.
- **Every file is on every stick.** The sticks hold a copy-on-write
  filesystem, [denfs](docs/denfs.md), with every block at the same address on
  each stick.
- **Bit rot is caught and fixed.** Every block is checksummed (XXH64). A read
  that hits a bad copy uses another stick and rewrites the bad one. A scrub
  reads everything after each boot and then weekly.
- **Readable on Linux.** The `denfs` tool checks, scrubs, repairs and
  replaces sticks, and mounts the vault with FUSE.

```
 USB sticks ── hub ── storage.c ── denfs (mirror, checksums, scrub)
                                     │
 SSH clients ── sftp.c (wolfSSH) ── densftp ── keys and groups from Kanidm
                                     │
     browsers ── web.c (HTTPS :443) ─┘   login: Kanidm OAuth2

             HTTP :80 ── /metrics (Prometheus), /ota, /restart, /cert, / (→ HTTPS)
```

## Hardware

- Waveshare **ESP32-P4-Module-DEV-KIT** (the Raspberry-Pi-shaped board). An
  FSUSB42 switch sends the P4's high-speed USB either straight to the lower
  port of one USB-A stack (J8) or to an on-board CH334F hub, which feeds the
  other three USB-A ports (its fourth only reaches test points). The `USB_SEL`
  header (H3) picks: pulled up by default it is the direct port, so jumper it
  low for the hub, and use the three hub ports. A stick that enumerates at
  USB address 1 (`usb1-...` in the log) is on the direct port: behind the
  hub, the hub is address 1. Also set the board's USB mode jumper to
  **host**; see Waveshare's wiki for the board.
- Two or more USB sticks that run at high speed (any USB 2.0 or 3.x stick).
  The hub has no transaction translator, so full-speed-only devices don't
  work behind it.
- Ethernet on the board's RJ45 port. The pins in `Kconfig.projbuild` are
  ESP-IDF's P4 defaults, which this board uses.

## Setting it up

### 1. Format the sticks on Linux

```sh
nix shell nixpkgs#cmake nixpkgs#pkg-config nixpkgs#fuse3 nixpkgs#openssh
cmake -S tools/denfs -B build && cmake --build build -j

sudo build/denfs mkfs -L vault /dev/sdX /dev/sdY   # erases both sticks
sudo build/denfs status /dev/sdX /dev/sdY
```

### 2. Kanidm

Nothing to set up. Like kanidm-unixd on the servers, tinyden logs in to
Kanidm as `anonymous`, which may read people's SSH keys and groups. Members
of `login-users` (`CONFIG_TD_KANIDM_GROUP`; nested groups count) may log in.
Groups are provisioned from nix (`nix/modules/nixos/services/auth/kanidm/server.nix`).

To use an API token instead (if anonymous reads are ever locked down), build
with `TD_KANIDM_TOKEN` from a service account in
`idm_unix_authentication_read`. Kanidm answers an empty list, not an error,
when a token may not read `memberof` or `_ssh_pubkeys`, and tinyden then
refuses everyone.

People add keys as usual, with `kanidm person ssh add-publickey`. Log in with
the Kanidm user name, lowercase: `sftp alice@tinyden`.

### 3. Build and flash

```sh
TD_OTA_PASSWORD=... nix shell nixpkgs#esbuild -c pio run -e p4 -t upload
```

The OTA password (and `TD_KANIDM_TOKEN`, if set) is compiled into the image and saved to NVS on first boot.
Later builds without them keep the saved values. The image is for ESP32-P4
chips of revision 3.0 or later. After that, merging to `main` updates it over the network
(`.forgejo/workflows/tinyden.yml`, Forgejo secret `TD_OTA_PASSWORD`), or by hand
with `TD_OTA_PASSWORD=... tools/ota.py tinyden`. `tools/ota.py tinyden --restart`
only restarts it, with the same password.

On first boot tinyden makes an Ed25519 host key and logs its fingerprint.
`/metrics` also shows it, in `tinyden_build_info{host_key=...}`.

Plug in the sticks. tinyden waits up to a minute after boot for every member
of the mirror, then mounts.

## Web UI

`https://tinyden.foxden.network/` (`src/web.c`, the page in `src/web/`).
It's on the LAN only, never through foxIngress. It serves the same files as
SFTP, through densftp, so a user sees `/<user>` in it, as over SFTP.

- **Login.** Kanidm's OAuth2 client `tinyden` (a public client with PKCE,
  declared in `nix/systems/x86_64-linux/landevices/devices.nix`). The ID
  token's `preferred_username` is the user, who also needs to pass the SFTP
  group check. Sessions are kept in RAM for `CONFIG_TD_WEB_SESSION_H` hours,
  so a restart logs everyone out.
- **Certificate.** tinyden makes its own P-256 key (kept in NVS) and hands out
  a CSR at `GET http://tinyden/cert/csr`. devicecerts on islandfox
  (`nix/modules/nixos/devicecerts.nix`, type `tinyden`) gets it signed by
  Let's Encrypt over DNS-01, so tinyden needs no public name or port, and
  `POST`s the chain to `http://tinyden/cert`. That needs no password: tinyden
  only takes a chain for its own key and name that verifies against its CA
  bundle, and that expires no earlier than the one it has. It switches to the
  new chain at once. Until the first one comes, there's no HTTPS.
- **Uploads** go to a temporary `.tdupload-*` file beside the target and are
  renamed over it when complete, so a broken-off upload leaves the old file
  alone. The listing hides those files.
- **Downloads** are `attachment`, with ranges. View opens text, PDFs,
  pictures, audio and video inline, under a sandboxing CSP.

The page's script is strict TypeScript (`src/web/app.ts`). `tools/build_web.py`,
a PlatformIO pre-script, builds it with esbuild, so the build needs esbuild:
`nix shell nixpkgs#esbuild -c pio run -e p4`. Type-check it with
`nix shell nixpkgs#typescript -c tsc -p .`.

## When a stick fails

If a stick goes missing, the vault stays readable but becomes read-only.
That keeps the two halves of the mirror from ever being written separately.
`tinyden_degraded` on `/metrics` goes to 1.

- **The stick comes back** (it was unplugged): it rejoins automatically and
  is resilvered.
- **The stick is dead.** Take the good stick and a new one to a Linux machine:

  ```sh
  sudo build/denfs status /dev/sdX                # find the missing slot
  sudo build/denfs replace 1 /dev/sdNEW /dev/sdX  # format sdNEW as slot 1 and copy everything
  ```

  Then put both back.

To allow writes on one stick, turn on `CONFIG_TD_ALLOW_DEGRADED`. A stick
that was written on its own while the other was away is detected and
refused when they meet again, so the vault never ends up with two versions
of the same filesystem.

## Linux tools

`build/denfs` (in `tools/denfs`):

```
mkfs [-b BLOCKSIZE] [-L LABEL] DEV...    format DEVs as one mirror
status DEV...                            members, generation, space, health
fsck DEV...                              check the tree (read-only)
scrub [-n] DEV...                        check every copy, repair bad ones
replace SLOT NEWDEV DEV...               make NEWDEV member SLOT and resilver it
mount [-r] [-f] DEV... MOUNTPOINT        mount with FUSE
ls [-r] PATH DEV... / get PATH OUT DEV... / put IN PATH DEV...
-D: allow writing with a member missing   -v: verbose
```

`build/denfs-sftpd` runs the firmware's SFTP server on Linux, against image
files or sticks. Any user name works with a key from `AUTHORIZED_KEYS`:

```sh
truncate -s 1G a.img b.img && build/denfs mkfs a.img b.img
build/denfs-sftpd -p 2222 -k ~/.ssh/authorized_keys a.img b.img
sftp -P 2222 me@127.0.0.1
```

`build/denfs-test` runs the filesystem tests. They cover crashes and power
loss mid-commit, bit rot on one or both sticks, missing and returning sticks,
replacement, and split brain. Configure with `-DDENFS_SANITIZE=ON` for ASan
and UBSan.

## Monitoring

`GET /metrics` shows whether the vault is mounted, read-only or degraded,
each member's state and error counters, scrub progress and results, and
counts of SFTP sessions, rejected keys and Kanidm errors. Useful alerts:
`tinyden_degraded == 1`, `tinyden_mounted == 0`,
`tinyden_web_cert_expiry_timestamp_seconds - time() < 14 * 86400` (devicecerts
stopped renewing), `tinyden_usb_sticks < 2`,
`increase(tinyden_member_checksum_errors_total[1d]) > 0` (a stick is going
bad), `tinyden_scrub_last_unrecoverable > 0`, and `tinyden_hw_aes_gcm == 0`
(SSH is back to software ciphers).

### Sticks that don't come back

A stick can come up wedged after a restart: its port resets fine, then it
never answers its first control transfer, or it doesn't take the reset at
all. Only cutting the sticks' power clears that, and the board can't: the
hub's port power switching doesn't reach them. Power-cycle the board (PoE).

The USB host library enumerates one device at a time, with no timeout, so a
wedged stick used to keep the other one from being enumerated as well. A
rescue task (`src/usbrescue.c`) asks the hub for its ports' status every 5
seconds. A port that stays enabled with nothing enumerated on it for about
15 seconds gets disabled, so the library goes on with the other ports; the
vault then mounts from the other stick, degraded and read-only. A port with
a stick connected that the library gave up on (never enabled for 30
seconds) counts as wedged too. `tinyden_usb_ports_wedged` is how many ports
have one, and `tinyden_power_cycle_wanted` is 1 while a power cycle is
needed.

While it is, tinyden stops answering pings (ICMP and ICMPv6 echo,
`CONFIG_TD_PING_POWER_CYCLE`), for a switch that power-cycles PoE devices
that stop answering them. tinyden also wants a power cycle when no stick
turns up even after a watchdog restart.

Before every restart it means to do (OTA, `/restart`, the watchdog), tinyden
unmounts the vault, lets go of the sticks and turns the USB port off, so the
sticks aren't left mid-command when the bus goes quiet.

If no stick turns up for 5 minutes (`CONFIG_TD_NO_STICKS_RESTART_S`), tinyden
restarts, which sometimes helps. Each restart in a row by this watchdog
doubles the wait, up to 64 times (5 min, 10 min, … about 5 h); a stick
turning up, or a power-on, starts over. `tinyden_usb_watchdog_restarts` is
the count, and `tinyden_reset_reason` says why it last started. It doesn't
restart while a port is wedged: that wouldn't help.

## Limits and caveats

- **Cache flushes.** The USB mass storage driver sends no SYNCHRONIZE CACHE,
  so tinyden can't force a stick to empty its own write cache. A commit cut
  short by power loss falls back to the previous superblock, and the other
  stick has a copy. Still, use sticks from a reputable brand, and consider a
  small UPS.
- **Throughput.** Ciphers set the pace: in software, AES-GCM capped SFTP at
  about 1 MiB/s, whatever the cipher. So AES-GCM runs on the P4's AES engine,
  GHASH included (`src/hwcrypto.c`), and SSH then offers only
  `aes128-gcm@openssh.com` and `aes256-gcm@openssh.com`, since clients choose
  by their own preference and OpenSSH prefers ChaCha20-Poly1305.
  Clients without AES-GCM (OpenSSH 6.2 and later have it) can't connect.
  If the engine fails its self-test at boot (`tinyden_hw_aes_gcm 0`), all
  ciphers are offered in software, ChaCha20-Poly1305 being the fastest.
  All but the tiniest packets go to the engine: under load, software GCM's
  tables are cold and even small packets cost more there.
  The sticks are kept busy in the background: the storage task reads ahead
  into a 4 MiB read cache and writes finished chunks from a 4 MiB write
  cache (both in PSRAM) while the session handles the network, and both
  members of the mirror are written in parallel. A chunk's checksum and
  writes run without the filesystem lock, so sessions go on meanwhile.
  SFTP now runs at about 2.8 MiB/s up and 3.6 MiB/s down, with the CPU the
  limit: copies in wolfSSH and lwIP, wolfSSH zeroing its buffers, and the
  Ethernet receive path.
- **Memory.** Internal RAM (about 300 KiB free) is what runs out first: the
  DMA buffers of Ethernet, USB and the AES engine must be there. TLS and the
  stacks of tasks that never write flash live in PSRAM, and received frames
  and lwIP's buffers (unacknowledged sends) move there when internal RAM
  runs low (`tinyden_internal_min_free_bytes` shows how low it got).
- **Time.** Scrub times are kept in RAM, so every boot starts a scrub.
- **Kanidm.** Kanidm is asked at login, so it has to be reachable to log in.
  A revoked key or group membership takes up to a minute
  (`CONFIG_TD_KANIDM_CACHE_S`) to take effect.
- **Users.** There are no quotas. With `CONFIG_TD_SFTP_HOME_DIRS` off,
  everyone shares one tree.
- **License.** wolfSSL and wolfSSH are GPLv3 (or commercial), so the firmware
  image is GPLv3.

## Future

- Native Syncthing integration: the vault as a Syncthing device, so folders
  sync to it without an SFTP client.
- The P4's SHA accelerator for the key exchange and hmac-sha2.
- Find what makes the Ethernet and TCP receive path cost so much CPU per
  byte (the EMAC receive and tcpip tasks take 30 to 60% of a core at under
  3 MB/s).
- Keeping scrub schedules across reboots.
- Power cycling tinyden's PoE port when `tinyden_power_cycle_wanted` stays
  1, through the UniFi API (from Home Assistant or next to `unifi/`). The
  switch's own ping-based PoE auto power cycle didn't react to tinyden
  dropping pings when tried; find out why.

## Layout

| Path | |
|---|---|
| `components/denfs` | The filesystem (portable C, used by the firmware and the Linux tool) |
| `components/densftp` | SFTP server on wolfSSH, serving denfs; per-user directories |
| `components/wolfssl`, `components/wolfssh` | Build glue for wolfSSL and wolfSSH, which the build fetches into `.deps/` at the versions in `cmake/deps.cmake`; one shared `user_settings.h` |
| `src/` | Firmware: Ethernet, USB storage, Kanidm, SFTP listener, web UI and its certificate, metrics, OTA |
| `src/web/` | The web UI's page (TypeScript, CSS, HTML), embedded in the firmware |
| `tools/denfs` | Linux tool, FUSE mount, test server, tests (`tests/`) |
| `docs/denfs.md` | On-disk format |
