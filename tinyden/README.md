# tinyden

A small file vault for a safe. An ESP32-P4 keeps two (up to four) USB sticks
as a checksummed mirror and serves them over SFTP. Logins use the SSH keys
people already have in Kanidm.

- **SFTP only.** There is no shell. Each user gets their own directory,
  `/<user>`, created at first login.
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
             HTTP :80 ── /metrics (Prometheus), /ota
```

## Hardware

- Waveshare **ESP32-P4-Module-DEV-KIT** (the Raspberry-Pi-shaped board). Its
  high-speed USB port feeds an on-board hub with three USB-A ports. Set the
  board's USB mode jumper to **host**; see Waveshare's wiki for the board.
- Two or more USB sticks that run at high speed (any USB 2.0 or 3.x stick).
  The hub has no transaction translator, so full-speed-only devices don't
  work behind it.
- Ethernet on the board's RJ45 port. The pins in `Kconfig.projbuild` are
  ESP-IDF's P4 defaults, which this board uses.

## Setting it up

### 1. Format the sticks on Linux

```sh
git submodule update --init
nix shell nixpkgs#cmake nixpkgs#pkg-config nixpkgs#fuse3 nixpkgs#openssh
cmake -S tools/denfs -B build && cmake --build build -j

sudo build/denfs mkfs -L vault /dev/sdX /dev/sdY   # erases both sticks
sudo build/denfs status /dev/sdX /dev/sdY
```

### 2. Kanidm

Make a service account that can read people's SSH keys, give it an API
token, and make a group for the people who may use the vault:

```sh
kanidm service-account create tinyden "tinyden vault" idm_admins
kanidm group add-members idm_unix_authentication_read tinyden
kanidm service-account api-token generate tinyden firmware
kanidm group create tinyden_users
kanidm group add-members tinyden_users alice bob
```

The token also needs to read `memberof`. Check that it can with
`curl -H "Authorization: Bearer $TOKEN" https://auth.foxden.network/v1/person/alice/_attr/memberof`.
Kanidm answers with an empty list, not an error, when the token lacks
access. tinyden then refuses everyone, so check the keys endpoint
(`/_ssh_pubkeys`) the same way.

People add keys as usual, with `kanidm person ssh add-publickey`. Log in with
the Kanidm user name, lowercase: `sftp alice@tinyden`.

### 3. Build and flash

```sh
TD_KANIDM_TOKEN=... TD_OTA_PASSWORD=... pio run -e p4 -t upload
```

Both secrets are compiled into the image and saved to NVS on first boot.
Later builds without them keep the saved values. The image is for ESP32-P4
chips of revision 3.0 or later. After that, update over the network with
`TD_OTA_PASSWORD=... tools/ota.py tinyden`.

On first boot tinyden makes an Ed25519 host key and logs its fingerprint.
`/metrics` also shows it, in `tinyden_build_info{host_key=...}`.

Plug in the sticks. tinyden waits up to a minute after boot for every member
of the mirror, then mounts.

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
`increase(tinyden_member_checksum_errors_total[1d]) > 0` (a stick is going
bad), and `tinyden_scrub_last_unrecoverable > 0`.

## Limits and caveats

- **Cache flushes.** The USB mass storage driver sends no SYNCHRONIZE CACHE,
  so tinyden can't force a stick to empty its own write cache. A commit cut
  short by power loss falls back to the previous superblock, and the other
  stick has a copy. Still, use sticks from a reputable brand, and consider a
  small UPS.
- **Throughput.** The P4's AES and SHA accelerators aren't used yet;
  wolfCrypt runs in software. Software AES-GCM on the P4 will likely cap
  transfers well below USB 2.0 speed. This hasn't been measured on hardware
  yet.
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
- The P4's crypto accelerators for SSH.
- Keeping scrub schedules across reboots.

## Layout

| Path | |
|---|---|
| `components/denfs` | The filesystem (portable C, used by the firmware and the Linux tool) |
| `components/densftp` | SFTP server on wolfSSH, serving denfs; per-user directories |
| `components/wolfssl`, `components/wolfssh` | Submodules plus build glue; one shared `user_settings.h` |
| `src/` | Firmware: Ethernet, USB storage, Kanidm, SFTP listener, metrics, OTA |
| `tools/denfs` | Linux tool, FUSE mount, test server, tests (`tests/`) |
| `docs/denfs.md` | On-disk format |
