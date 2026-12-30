# FoxDen core

This is the monorepo to control the FoxDen homelab pretty much in its entirety.

The gateway, a UniFi Dream Machine Pro Max (`unifi`), is configured from nix by `unifi/unifi.py`: networks, WireGuard, DHCP reservations, local DNS, port forwards, firewall policies and DDNS. Its admins and the WireGuard keys are set up by hand (see `unifi/README.md`). The addressing plan (VLANs, gateway and DHCP ranges) lives in `nix/modules/lib/routers.nix`, written for the MikroTik routers it replaced.

## Machines

### BengalFox

- **Locator**: Rack; 2U, Supermicro chassis
- **OS**: NixOS
- **CPU**: Dual Xeon E5-2690v4
- **RAM**: 256GB, DDR4-ECC, 2400 MT/s
- **Storage**:
	- nix: XFS: RAID1: 2 * 2TB NVMe SSD
	- zhdd: ZFS:
		- RAIDZ2: 8 * 18 TB SATA3 HDD
		- metadata special RAID1: 2 * 1TB SAS3 SSD (partition)
	- zssd: XFS: RAID1: 2 * 3TB SAS3 SSD (partition)
- **Network**: 25GbE (SFP28; Mellanox ConnectX-6 Dx)

### IslandFox

- **Locator**: Rack; Miniforum UM980 Pro
- **OS**: NixOS
- **CPU**: AMD Ryzen 9 PRO 8945HS
- **RAM**: 96GB, DDR5, 5600 MT/s
- **Storage**:
	- nix: XFS: RAID1: 2 * 2TB NVMe SSS
- **Network**: 25GbE (SFP28; Mellanox ConnectX-4 Lx USB4)

### IceFox

- **Locator**: OVH
- **OS**: NixOS
- **CPU**: Xeon D-2141I
- **RAM**: 32GB, DDR4, 2133 MT/s
- **Storage**:
	- nix: xfs: RAID1: 2 * 480GB SATA3 SSD
	- ztank: ZFS:
		- MIRROR: 2 * 8 TB SATA3 HDD
- **Network**: 1GbE (no traffic limit)

### SilverFox

- **Locator**: MacBook Pro 16" (2021) with a broken display and no battery, lid closed
- **OS**: macOS, configured with nix-darwin
- **CPU**: Apple M1 Max
- **RAM**: 64GB
- **Storage**: 2TB internal SSD
- **Network**: 1GbE (USB adapter)

### UniFi

- **Locator**: Rack; 1U, UniFi Dream Machine Pro Max
- **OS**: UniFi OS

## Continuous deployment

Merging to `main` deploys. These workflows do it:

- `deploy.yml`: NixOS hosts, on changes to `nix/` or the sources nix builds (`vpn/`, `foxingress/`, `foxmail/`, `foxrun/`, `netplay/`, `tapemgr/`, `backupmgr/`, `uds-proxy/`, `gitbackup/`, `mediashrink/`, `nvfw-mirror/`, `oauth-jit-radius/`, `superfan/`, `fadumper/`, `e621dumper/`, `plsrdp/`, `netcmdr/`, `foxcast/`, `sheetfox/`, `foxcaves/`, `foxcompute/`). Each host pulls `main` and runs `nixos-rebuild switch`.
- `apply.yml`: public DNS, the CDN and the UniFi gateway, on changes to `nix/`, `dns/`, `cdn/`, `unifi/` or the apps the console runs (`foxingress/`, `foxmail/`, `dashboard/`, `ntpd/`, `pxe/`) (and by hand from the Actions tab). It runs these in order and stops at the first failure:
  1. `dns/dns.py apply --yes`,
  2. `cdn/cdn.py apply --yes`,
  3. `unifi/unifi.py apply --yes`.

  Both reconcilers run on every push the workflow matches. They're idempotent, so this is a no-op where nothing changed. Runs are queued and never cancelled.
- `tinytime.yml`: tinytime's firmware, on changes to `tinytime/`. It builds the image with `TT_OTA_PASSWORD` and flashes it over OTA.
- `pxe.yml`: the network boot image, on changes to `nix/installer/`, the flake's inputs or `pxe/`. It builds and signs the image and copies it to the router, if it changed (`pxe/README.md`).

### Setup

Repository secrets (Settings → Actions → Secrets). Workflows on any branch pushed to this repo can read them, including Renovate's.

| Secret | Used by | What |
| --- | --- | --- |
| `EXT_GITHUB_TOKEN` | all | exists already (nix's GitHub rate limit) |
| `CLOUDNS_AUTH_ID`, `CLOUDNS_PASSWORD` | dns | a ClouDNS API user (not a sub-user, since `dns.py` creates zones). Give it its own API user and set its allowed IPs to the home WAN addresses. |
| `OVH_APPLICATION_KEY`, `OVH_APPLICATION_SECRET`, `OVH_CONSUMER_KEY` | dns | an OVH application whose consumer key is limited to `GET /ip`, `GET /ip/*/reverse`, `GET /ip/*/reverse/*`, `POST /ip/*/reverse` and `DELETE /ip/*/reverse/*` |
| `FASTLY_API_KEY` | cdn | a Fastly automation token, scope `global`. It must cover the whole account, since `cdn.py` searches services and manages domains and TLS subscriptions. |
| `UNIFI_USERNAME`, `UNIFI_PASSWORD` | unifi | a local admin of the console (not a UI.com account) |
| `SOPS_AGE_KEY` | unifi | age identity (`AGE-SECRET-KEY-…`) that decrypts `unifi/secrets/` (the `ci_foxden_core_apply` recipient in `.sops.yaml`) |
| `UNIFI_SSH_KEY` | unifi, pxe | private SSH key for root on the console (the `apps` section, the network boot image) |
| `FOXDEN_PXE_KEY` | pxe | the Secure Boot key the network boot image is signed with, PEM (`pxe/foxden_pxe.crt` is its certificate) |
| `TT_OTA_PASSWORD` | tinytime | the password tinytime's firmware takes OTA updates with (`tinytime/README.md`). Compiled into the image `tinytime.yml` flashes on `main`, so changing it here changes the device's password at the next deploy. |

`OVH_ENDPOINT` is a variable rather than a secret and defaults to `ovh-us`.

The sops key: `age-keygen -o foxden-ci.age` prints its public key. Make it the `ci_foxden_core_apply` recipient in `.sops.yaml`, run `sops updatekeys unifi/secrets/*.yaml` and commit the result. Store the private key as `SOPS_AGE_KEY`, then delete `foxden-ci.age`.

The SSH key: `ssh-keygen -t ed25519 -N '' -C foxden-ci-apply -f foxden-ci`, store `foxden-ci` as `UNIFI_SSH_KEY`, and add the public half to `sshKeys` in `nix/modules/lib/udm.nix` as `from="10.6.11.0/24",restrict ssh-ed25519 AAAA… foxden-ci-apply`. `unifi.py apply --only apps` installs it; run that by hand the first time, since CI needs the key to do it. CI connects over IPv4 to the console's VLAN 6 address (10.6.0.1), since over IPv6 the runners pick a SLAAC source address outside that range. The console puts the keys back at every boot (`unifi/README.md`, apps). The console's SSH host key is pinned in `unifi/known_hosts`: update it if the console is replaced or reset.

The runners reach foxMail's DKIM keys (for `dns.py`) through the forward rules in `nix/landevices/ci-firewall.nix`.

## Macs

Macs keep macOS and get everything else from `nix/systems/aarch64-darwin/<host>/` and `nix/modules/darwin/` (nix-darwin). `deploy.yml` updates them like the other hosts. One that runs unattended needs FileVault off: with it on, macOS waits for someone's password after every reboot, before anything here starts.

Setting one up, over SSH as its admin (Remote Login with "Allow full disk access for remote users" on):

1. Declare its address, DNS name and MAC in `nix/landevices/workstations.nix`, its SSH rule in `nix/landevices/ci-firewall.nix`, and its SSHFP records with `nix/landevices/sshfp/update.sh`.
2. Install Nix: `curl -L https://nixos.org/nix/install | sh -s -- --daemon`.
3. `sudo nix --extra-experimental-features 'nix-command flakes' run 'git+https://git.foxden.network/FoxDen/core?dir=nix#darwinConfigurations.<host>.config.system.build.darwin-rebuild' -- switch --flake 'git+https://git.foxden.network/FoxDen/core?dir=nix#<host>'`
4. Secrets: add the host key (`ssh-to-age < /etc/ssh/ssh_host_ed25519_key.pub`) to `nix/.sops.yaml`, run `sops updatekeys` on `secrets/shared.yaml` and `secrets/foxcompute-agent.yaml`, then set `foxDen.sops.available = true`.
5. For a Forgejo runner, make `secrets/<host>.yaml` with `forgejo-runner-registration` (the runner's `.runner` file), then set `foxDen.services.forgejo-runner.enable = true`.
6. For agents to work there (foxcompute claims), set `foxDen.services.foxcompute-agent.logins.enable = true`. After the deploy, a person has to allow it once at the Mac's screen (Screen Sharing works): System Settings, Privacy & Security, Full Disk Access, +, Cmd-Shift-G, `/usr/local/bin/foxcompute-logins`. Until then it is only listed, and `/opt/foxcompute/run/blocked` says why. Updates keep it.

With a runner, workflows get a Mac with `runs-on: macos`. Jobs run on the machine itself, as the user `forgejo-runner`, two at a time, and what they leave outside of their work directory stays. The Mac's firewall keeps them off the LAN, except for git and DNS.

## TODO: Not-yet automated update cycles

- Every GitHub release artifact download where upstream does not have a digest (likely big files)
- ZFS Linux kernel lag-behind
- Kanidm version in nix
- UniFi OS and Network application

## Notes

- zfs must be mountpoint=legacy
- DO NOT use /var/run, always use /run, or the entire OS explodes
