# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Monorepo controlling the FoxDen homelab. Four independent subprojects, all driven by one source of truth: the NixOS flake in `nix/`.

- `nix/` — NixOS configs for all Linux hosts (bengalfox, islandfox, icefox, …), plus flake outputs (`dns`, `dhcp`, `firewall`, `foxIngress`, `foxMail`, `ipReverses`, …) that the other subprojects consume.
- `unifi/` — Stateless reconciler (plain Python, stdlib only) for the UniFi gateway (Dream Machine Pro Max, `router`), which replaced the MikroTik routers (`router`/`router-backup`). It talks only to the console itself (local admin session, never the API-key integration API, which needs the cloud). It makes the console's networks, WireGuard tunnels, DHCP reservations, local DNS, port forwards, firewall policies and DDNS match `routers.json`, `dhcp.json.router`, `dns.json` and `firewall.json.router`. See `unifi/README.md` for how the MikroTik config maps and what doesn't carry over. `apply.yml` applies it on merge, after DNS and the CDN.
- `dns/` — Stateless reconciler (plain Python, stdlib only) for public DNS. It makes the zones at ClouDNS match the flake output `dns.json` plus foxMail's DKIM keys, and the reverse DNS of the public IPs at OVH match `ipReverses.json` (its `ovh` part). It also prints the DynamicURL keys for the gateway's DDNS (`dynamic-keys`, which `unifi.py` configures with them) and the ACME zones (`acme-zones`).
- `cdn/` — Stateless reconciler (plain Python, stdlib only) for the Fastly CDN service (`cdn.foxden.network`, `foxden.network`, `www.foxden.network`): VCL, the `static/` files it serves, domains and TLS subscription.
- `vpn/` — Go WireGuard client daemon/tray (`foxden-vpnd`), self-service portal and expose edge. See `vpn/README.md` for the design. Packaged into nix as `nix/packages/foxden-vpn`.
- `ntpd/` — Go NTP server (`foxden-ntpd`, standard library only) for the UniFi console, which only has an NTP client. It hands out the console's clock on every VLAN's gateway address after checking it against tinytime. Packaged into nix as `nix/packages/foxden-ntpd`, deployed by `unifi.py apply --only apps`.
- `pxe/` — Network boot for `lan`: `foxden-pxed` (Go, standard library only), a TFTP and HTTP server on the UniFi console (`pxe`, 10.2.2.5), packaged into nix as `nix/packages/foxden-pxed` and deployed by `unifi.py apply --only apps`, and `deploy.sh`, which builds the installer (`nix/installer`), signs it for Secure Boot and puts it on the console's own disk. `.forgejo/workflows/pxe.yml` runs that on `main` (secret `FOXDEN_PXE_KEY`), so **merging a change to the installer or the flake's nixpkgs updates what machines boot**. See `pxe/README.md`.
- `foxrun/` — fox.run, the runner game hidden in the rainbow on doridian.net: the game in TypeScript (`web/`, built into `nix/packages/doridian-website` by tsc + esbuild) and its multiplayer relay (Go, standard library only, `nix/packages/foxrun-relay`, run beside the website behind its nginx at `/relay/`). See `foxrun/README.md`.
- `netplay/` — Online play server for the decomps' PC ports (Fuse64, FutureTankSR, MechaJudgeLA, MegaFuse, VacationDestination): one Go binary (`foxden-netplay`, standard library only) with a matchbox-protocol WebRTC signaling server for every game by path (`wss://netplay.doridian.net/<game>/<room>`; mesh or star rooms per game) and a STUN server (UDP 3478). It runs on icefox (`icefox/netplay.nix`, `nix/packages/foxden-netplay`). See `netplay/README.md`.
- Brickstead (`bricks.doridian.net`, icefox) isn't in this repo: its hub (accounts and the server list) and the browser build of the game come from the flake input `brickstead` (`FoxDen/Brickstead`), pinned to a release, whose prebuilt files it takes: to update it, change the tag in `nix/flake.nix` and run `nix flake update brickstead --flake ./nix`. The worlds on bengalfox (`bengalfox/brickstead.nix`: `bricks1.doridian.net`, and `redzone.doridian.net`, where everything breaks) come from there too: update both hosts together, as versions must match to play. Their consoles are `brickstead-console bricks1|redzone COMMAND...` there, as root (`op NAME`, `allowlist on`, `allow NAME`, ...). Making an account takes an invite (`brickstead-invite` on icefox, as root) while `foxDen.services.brickstead-hub.registration` is off. What players send with `/report` is on icefox in `/var/lib/brickstead-reports`, readable by superadmins.
- `foxingress/` — foxIngress (Go), the host-based HTTP(S)/QUIC router that routes by Host header or SNI without holding any keys. Packaged into nix as `nix/packages/foxingress`; runs on the UniFi console (port forwards 80/443, deployed by `unifi.py apply --only apps`) and on icefox (`icefox/foxingress.nix`). Its config comes from the flake output `foxIngress`.
- `foxmail/` — foxMail (Go), the SMTP relay for the LAN: IP-based auth, DKIM signing, MTA-STS, plus a `sendmail` client. Packaged into nix as `nix/packages/foxmail`; runs on the UniFi console (`mailer`) and on icefox (`icefox/foxmail.nix`). Its config comes from the flake output `foxMail`. Its SMTP library is `foxmail/internal/gosmtp` (a fork of emersion/go-smtp, MIT).
- `backupmgr/` — backupmgr (Go, standard library only), which runs restic backups and prunes from one config (`/etc/backupmgr/config.json`, a sops secret). Packaged into nix as `nix/packages/backupmgr` (no vendor hash: no dependencies), run by `foxDen.services.backupmgr`.
- `tapemgr/` — tapemgr (Go), the tape library manager on bengalfox: age-encrypted backups onto LTFS tapes, with an inventory of what's on which tape. Its SCSI layer is `tapemgr/internal/goscsi` (a fork of Platina Systems' goscsi, GPLv2+). Packaged into nix as `nix/packages/tapemgr`, with the LTFS it mounts tapes through (and the libfuse 2 LTFS needs) in `nix/packages/tapemgr-ltfs`.
- `uds-proxy/` — uds-proxy (Go), which offers a Unix socket and forwards to HTTP(S) over pooled connections (OpenSearch uses it). Packaged into nix as `nix/packages/uds-proxy`.
- `gitbackup/` — gitbackup (Python), which mirrors GitHub repositories (`foxDen.services.gitbackup`). Packaged into nix as `nix/packages/gitbackup` with uv2nix, from its `uv.lock`.
- `mediashrink/` — mediashrink (Python, stdlib only), which re-encodes films and shows on bengalfox to HEVC where that saves space without a visible loss, and only replaces an original once the new file is proven to have the same audio, subtitles, chapters and dynamic HDR metadata. Packaged into nix as `nix/packages/mediashrink`, run by `foxDen.services.mediashrink`, whose unit is only ever started by hand. See `mediashrink/README.md`.
- `nvfw-mirror/` — nvfw-mirror (Python), a continuously refreshing mirror of NVIDIA/Mellanox adapter firmware (`foxDen.services.nvfw-mirror`). Packaged into nix as `nix/packages/nvfw-mirror` with uv2nix, from its `uv.lock`.
- `oauth-jit-radius/` — oauth-jit-radius (Go), the RADIUS server for device logins (switches, UPSes, BMCs): after an OAuth login it hands out short-lived credentials, mapped per device vendor (`pkg/radius/mappers`). `autofill/` is its browser extension (TypeScript), which fills those credentials into the devices' login pages (npm, not built by nix: `npm run build` type-checks it and makes the zip). On `main`, `.forgejo/workflows/radius-autofill.yml` signs a new version on AMO (unlisted; variable `AMO_JWT_ISSUER`, secret `AMO_JWT_SECRET`) and publishes it to the package registry, which the workstations' Firefox installs it from (`profiles/workstation/firefox.nix`) and updates it from (`updates.json`), so a release is a bump of its `package.json` and `updates.json` (`publish.py check` says what goes in). Its credentials page's script is TypeScript too (`web/`), bundled into what the binary embeds. Packaged into nix as `nix/packages/oauth-jit-radius`; runs on islandfox (`islandfox/auth.nix`).
- `superfan/` — superfan (Go), fan control for Supermicro boards over IPMI from lm-sensors temperatures, plus `ipmilocked`. Packaged into nix as `nix/packages/superfan`; runs on bengalfox and is used by the IPMI setup (`modules/nixos/ipmiconfig.nix`).
- `fadumper/`, `e621dumper/` — the archivers (TypeScript) behind bengalfox's furchival (`bengalfox/furchival.nix`): each fetches new posts into OpenSearch, downloads the files and serves an API. Packaged into nix as `nix/packages/fadumper` and `nix/packages/e621dumper` with `buildNpmPackage`, its dependencies straight from `package-lock.json`.
- `plsrdp/` — plsrdp (Rust), pre-login remote Plasma Wayland sessions in the browser over HTTPS (IronRDP), on fennec (`fennec/plsrdp.nix`). Its NixOS module (`services.plsrdp`) is `plsrdp/nix/module.nix`, imported on every host by `nix/modules/nixos/plsrdp.nix`. Packaged into nix as `nix/packages/plsrdp` (the web client is `pkgs.plsrdp.web`); its NixOS VM tests are `pkgs.plsrdp.tests` (`nix build ./nix#plsrdp.tests.vm-browser -L`, needs KVM, not in CI). See `plsrdp/README.md`.
- `foxindex/` — foxindex (Rust, ngx-rust), the nginx module behind the directory listings of the mirror and nasweb, configured with `foxindex_*` directives like autoindex: list and grid views, thumbnails, Play links on ROMs (`roms.rs`, the system ids foxden-emu and nasweb's thumbnailer use) and anonymous share links, the last three nasweb's only. Packaged into nix as `nix/packages/foxindex` (`pkgs.foxindex`), which nginx builds as a dynamic module (a second Rust module linked in next to nginx-acme won't link); `foxDenLib.services.http` loads it. Its tests run against a real nginx with it (`nix build ./nix#foxindex.tests.nginx`). See `foxindex/README.md`.
- `netcmdr/` — NetCmdr (Rust), the management CLI and desktop KVM viewer for the Tripp Lite NetCommander IP KVMs, which devicecerts uses to install their certificates (`modules/nixos/devicecerts.nix`). Packaged into nix as `nix/packages/netcmdr`. `research/` documents the protocol; no vendor material is tracked.
- `foxcast/` — foxCast (Go with cgo: GStreamer, Qt 6), an AirPlay and Google Cast sender (screen mirroring, video and audio) with a tray app, on the workstations (`profiles/workstation/apple.nix`). Packaged into nix as `nix/packages/foxcast`. See `foxcast/CLAUDE.md`.
- `plscam360/` — plscam360 (Go with cgo: Qt 6), the Plasma tray app for the Insta360 Link 2 webcams: AI tracking and auto framing, privacy, pan/tilt/zoom and saved positions, gestures, picture and microphone settings, straight over the camera's UVC extension units (`plscam360/docs/protocol.md`, with what was verified on the Link 2 Pro). Its tray code comes from foxCast. On the workstations with autostart (`profiles/workstation/camera.nix`). Packaged into nix as `nix/packages/plscam360`. See `plscam360/README.md`.
- `sheetfox/` — SheetFox (TypeScript), the interactive datasheet viewer and its ingest server (`foxDen.services.sheetfox`, `sheetfox.foxden.network` on islandfox). Packaged into nix as `nix/packages/sheetfox` with `buildNpmPackage`, its dependencies straight from `package-lock.json`.
- `foxcaves/` — foxCaves (Lua on OpenResty, React frontend), the file and link host at foxcav.es and f0x.es (`foxDen.services.foxcaves` on islandfox), which gets its certificates itself with the nginx ACME module. Its account page hands out ShareX presets. Packaged into nix as `nix/packages/foxcaves` (the module is `nginx-acme.nix` there; the frontend is `buildNpmPackage`, its dependencies straight from `package-lock.json`). See `foxcaves/AGENTS.md`.
- `foxcompute/` — foxcompute (Go), the inventory of the machines Claude's agents work on: an agent on every host (`foxDen.services.foxcompute-agent`, on by default; what a machine keeps for its own services is set on the admin page) reports hardware and load to the hub on islandfox (`compute.foxden.network`), where agents look, claim threads and memory, and leave notes over MCP (`/mcp`, with a token from the admin page) or the same as an HTTP API (`/v1/`, documented at `/v1/docs`; `claim.py` uses it to give people an SSH session) (each claim gets a throwaway login on the host, made and wiped by `foxcompute-logins`, `modules/nixos/services/foxcompute-logins.nix`; VM test: `nix build ./nix#foxcompute.tests.logins -L`, needs KVM, not in CI), and ask for servers at Hetzner (dedicated ones from the server auction, over the Robot webservice; not Hetzner Cloud) and Vultr, which a person approves on the admin page (superadmins). The hub deletes rented servers when their time is up. Packaged into nix as `nix/packages/foxcompute`. See `foxcompute/README.md`.
- `homeassistant/` — Home Assistant's YAML (`configuration.yaml`, automations, scripts, …) and the ESPHome device configs (`esphome/`), formerly the HomeAssistant/config repo. HA and the ESPHome dashboard run natively on islandfox (`nix/modules/nixos/services/homeassistant.nix`), which copies these into `/var/lib/hass` as writable files on every start: the UI can be used to try a change, but the next deploy or restart puts back what's here, so changes go through PRs. **Merging a change to `homeassistant/` deploys it** (restarting HA or ESPHome's dashboard). See `homeassistant/AGENTS.md`.
- `dotfiles/` — doridian's dotfiles (fish config and functions, git, ssh, tmux, screen, wezterm, terraform). Packaged as `nix/packages/foxden-dotfiles` and linked into `/home/doridian` by home-manager on every host (`nix/modules/nixos/users/doridian.nix`); workstations get the endpoint gitconfig (`foxDen.dotfiles.endpoint`). On servers doridian comes from Kanidm, so the module declares a disabled `users.users.doridian` that only feeds home-manager the uid and home.
- `nixieclock/` — the nixie clock's ATmega2560 firmware (Arduino core, C++), on a Mega2560+WiFi R3 board whose ESP8266 runs ESPHome (`homeassistant/esphome/custom-clock-nixie-dori.yaml`). Packaged into nix as `nix/packages/nixieclock` (avr-gcc, no PlatformIO); islandfox puts its `.hex` into the ESPHome config dir, the ESP8266's firmware carries it, and the ESP8266 flashes it into the ATmega over the bootloader (`homeassistant/esphome/components/stk500v2`). So **merging a change to `nixieclock/` updates the clock**, once the ESP8266 is recompiled and flashed from the ESPHome dashboard. See `nixieclock/README.md`.
- `tinytime/` — tinytime (C, ESP-IDF via PlatformIO), the firmware of the GPS-disciplined NTP server and PTP grandmaster (ESP32-P4, `tinytime.foxden.network`, 10.2.0.123) that the LAN's clocks and `ntpd/` follow. Not built by nix: `.forgejo/workflows/tinytime.yml` builds it and, on `main`, flashes it over OTA (`tinytime/tools/ota.py`, secret `TT_OTA_PASSWORD`; the runners reach it through `ci-deploy-tinytime` in `landevices/ci-firewall.nix`), so **merging a change to `tinytime/` reflashes the device**. See `tinytime/README.md`.
- `tinyden/` — tinyden (C, ESP-IDF via PlatformIO), a small file vault on an ESP32-P4: two to four USB sticks as a checksummed mirror (denfs, `components/denfs`, also used by the Linux tool `tools/denfs`), served over SFTP (wolfSSH) with logins from people's SSH keys in Kanidm, and in a web UI (HTTPS, LAN only) that logs in with Kanidm OAuth2 (client `tinyden`). Its certificate comes from devicecerts on islandfox (type `tinyden`: it hands out a CSR at `http://tinyden/cert/csr`). The page's script is strict TypeScript (`src/web/app.ts`), built with esbuild by a PlatformIO pre-script, so the build needs esbuild. The build fetches wolfSSL and wolfSSH from GitHub into `tinyden/.deps/` at the versions in `tinyden/cmake/deps.cmake` (wolfSSL a `-stable` tag, wolfSSH a master commit until a release has what tinyden needs; Renovate bumps both). Not built by nix: `.forgejo/workflows/tinyden.yml` builds the firmware, runs the filesystem and SFTP tests on Linux and, on `main`, flashes it over OTA (`tinyden/tools/ota.py`, secret `TD_OTA_PASSWORD`; tinyden is 10.5.10.3, which the runners reach through `ci-deploy-tinyden` in `landevices/ci-firewall.nix`), so **merging a change to `tinyden/` reflashes the device**. It logs in to Kanidm anonymously, like kanidm-unixd; members of `login-users` may log in. See `tinyden/README.md`.

## Commands

```sh
# Nix (run from nix/)
nix run 'nixpkgs#nixfmt-tree' -- --ci            # lint (CI runs nixfmt --check on the same files); drop --ci to format
nix build .#nixosConfigurations.<host>.config.system.build.toplevel   # build a host
nix build .#dns.json --no-link --print-out-paths   # inspect a generated output (also dhcp.json.router, firewall.json.router, …)
./repl.sh                                          # nix repl on the flake
./installer-uki.sh [out.efi]                       # build the live installer UKI, signed with ~/Documents/foxden_pxe.key (USB: EFI/BOOT/BOOTX64.EFI)
nix build .#installer.tests.<host> -L              # foxden-install on that host's disks in a VM, in every state (needs KVM, not in CI)
installer/e2e.py <host>                            # the real installer image, end to end: install, reboot, backup, restore (needs KVM, 16 GB, not in CI)

# DNS (run from dns/; needs CLOUDNS_AUTH_ID, CLOUDNS_PASSWORD, and OVH_ENDPOINT,
# OVH_APPLICATION_KEY, OVH_APPLICATION_SECRET, OVH_CONSUMER_KEY)
./dns.py plan [--only cloudns|ovh]                 # diff ClouDNS and OVH reverses against nix
./dns.py apply [--only cloudns|ovh]                # APPLIES it (asks first; ClouDNS before OVH)
python3 -m unittest                                # tests

# UniFi (run from unifi/; needs UNIFI_HOST=router.foxden.network, UNIFI_USERNAME, UNIFI_PASSWORD (local admin); UNIFI_CERT_SHA256 optional)
./unifi.py plan [--only networks|mdns|vpn|reservations|dns|contentfilter|portforwards|firewall|ddns|snmp|ntp|apps]   # diff the console against nix (apps: over SSH as root)
./unifi.py apply [--only …]                        # APPLIES it (asks first)
python3 -m unittest                                # tests

# CDN (run from cdn/; needs FASTLY_API_KEY)
./cdn.py plan [--no-nix]                           # diff Fastly against cdn/ (and check the nix DNS points at it)
./cdn.py apply                                     # APPLIES it (asks first)
python3 -m unittest                                # tests

# VPN (run from vpn/)
make            # go build ./cmd/... into bin/
make test       # go vet + go test
go test ./internal/<pkg> -run <TestName>

# fox.run (run from foxrun/; needs tsc and esbuild: nix shell nixpkgs#typescript nixpkgs#esbuild)
make test       # tsc + go vet + go test
make dev        # site + relay on http://localhost:8090

# Netplay server (run from netplay/)
make test       # go vet + go test
make run        # signaling on ws://127.0.0.1:3536/GAME/ROOM, STUN on 127.0.0.1:3478

# NTP server (run from ntpd/)
make test       # go vet + go test

# Network boot (run from pxe/)
make test       # go vet + go test
./deploy.sh --out DIR   # build and sign the image with ~/Documents/foxden_pxe.key; without --out it's PUT ON THE ROUTER

# foxIngress, foxMail, tapemgr, backupmgr, uds-proxy, oauth-jit-radius, superfan (run from their directory)
make test       # go vet + go test (CI also runs golangci-lint)

# foxcompute (run from foxcompute/; make needs tsc and esbuild, as below)
make test       # tsc + go vet + go test
make run        # admin page on http://127.0.0.1:8180, MCP and the HTTP API (/v1/docs) on :8181, with an agent on this machine
./claim.py --cpu 8 --ram 16 --time 2h [--gpu] [-- COMMAND]   # an SSH session on a machine (token from the admin page)

# mediashrink (run from mediashrink/; needs ffmpeg-full, mkvtoolnix-cli, dovi-tool and hdr10plus_tool)
./mediashrink.py analyze --min-age-days 0 FILE    # find a file's setting; writes nothing
python3 -m unittest                               # tests (nix build of the package runs them too)

# nvfw-mirror (run from nvfw-mirror/)
uv run --frozen pytest

# fadumper, e621dumper, sheetfox (run from their directory)
npm ci && npm run lint && npm run build

# foxCaves (run from foxcaves/): frontend/ and backend/ each `npm ci && npm run lint`; end-to-end tests need
# app.foxcaves and cdn.foxcaves in /etc/hosts (see foxcaves/AGENTS.md)
nix run ../nix#foxcaves.dev.stack &               # dev build with MariaDB and Redis on :8080
(cd frontend && source ../result/share/foxcaves/env && npm test)   # after nix build ../nix#foxcaves.dev

# plsrdp, netcmdr (run from their directory): Rust, in the dev shell (it has the system libraries)
nix develop ../nix#plsrdp -c sh -c 'cargo fmt --all --check && cargo clippy --workspace --all-targets -- -D warnings && cargo nextest run --workspace'
nix develop ../nix#netcmdr -c sh -c 'cargo fmt --all --check && cargo clippy --workspace --all-targets -- -D warnings && cargo test --workspace'

# foxindex (run from foxindex/): the dev shell has a configured nginx tree for ngx's bindings and an nginx with the module
nix develop ../nix#foxindex -c sh -c 'cargo fmt --all --check && cargo clippy --workspace --all-targets -- -D warnings && cargo test --workspace'

# foxCast (run from foxcast/; cgo needs GStreamer and Qt, so in the dev shell)
nix develop ../nix#foxcast -c sh -c 'golangci-lint run ./... && go test ./...'

# plscam360 (run from plscam360/; cgo needs Qt, so in the dev shell)
nix develop ../nix#plscam360 -c sh -c 'golangci-lint run ./... && go test ./...'

# The web UIs of the dashboard, oauth-jit-radius and foxcompute are TypeScript (web/), which make type-checks
# and bundles into what the binary embeds, so make needs tsc and esbuild there:
nix shell --inputs-from ../nix nixpkgs#typescript nixpkgs#esbuild -c make test

# nixie clock firmware (ATmega2560)
nix build ./nix#nixieclock                       # from the repo root: result/nixieclock.{hex,bin,elf}

# tinytime (run from tinytime/; uvx comes with uv)
nix shell nixpkgs#esbuild nixpkgs#typescript -c sh -c 'tsc -p . && uvx --from platformio pio run -e p4'   # build (the panel's script is TypeScript); TT_OTA_PASSWORD=... tools/ota.py 10.2.0.123 flashes it

# tinyden (run from tinyden/)
nix shell nixpkgs#esbuild nixpkgs#typescript -c sh -c 'tsc -p . && uvx --from platformio pio run -e p4'   # firmware (the web UI's script is TypeScript)
nix shell nixpkgs#cmake nixpkgs#pkg-config nixpkgs#fuse3 -c sh -c 'cmake -S tools/denfs -B build -DDENFS_SANITIZE=ON && cmake --build build -j && build/denfs-test'

./update-all.sh   # flake update + factorio mod list
./lint.sh [python|typescript]   # what lint.yml runs (besides nixfmt): ruff, mypy --strict, oxlint, tsconfig flags, no .js
```

CI (`.forgejo/workflows/lint.yml`) runs nixfmt and `./lint.sh`: ruff (`uvx ruff@0.17.6 check`, with annotations required) and `mypy --strict` (`mypy.ini`) over all of our Python, oxlint (`.oxlintrc.json`) over all TypeScript, a check that every tsconfig keeps the strictness flags (`lint/tsconfigs.py`), and a check that no `.js` is committed. A new Python project with its own module tree (or third-party imports) goes into `lint.sh`; a standalone script is picked up by itself. PRs can't read each other's `actions/cache` entries, only those written on `main`, and each runner (bengalfox, islandfox) keeps its own: the workflows with a `cache` job (plsrdp, netcmdr, foxcast, plscam360) fill both on `main` when the dependencies or the nixpkgs revision in `nix/flake.lock` change (other inputs' updates only start the job, which then finds its cache and stops). Every workflow runs on the label `nix` (or `nix-manycore`: bengalfox, `nix-fastcore`: islandfox; `nix/modules/nixos/services/forgejo/runner.nix`): its job image (`nix/packages/forgejo-runner-image`) only links into the host's `/nix/store`, mounted read-only, and jobs build through a Nix daemon of their own in the runners' VLAN, so what the host has needs no copying. Jobs run as root, without sudo, Docker or apt: a missing tool comes from `nix shell`/`nix develop`, or goes into the image's package (deployed before a workflow can use it). The other repositories' workflows (FoxDen/maid has the shared ones) use the same image, so it also has what those need, like rustup and the libraries their crates link to. `nixpkgs` in `nix shell nixpkgs#...` is the host's. If the `nix` runners of both hosts are broken, nothing deploys: start `nixos-update.service` on the hosts by hand. `main` is protected and changes land through PRs on Forgejo. Open them from a branch pushed to `origin` (e.g. `git push origin HEAD:<branch>` then `fj pr create --head <branch> --base main`), not with AGit (`refs/for/main/...`): Forgejo treats AGit PRs as fork PRs and withholds secrets (like `EXT_GITHUB_TOKEN`) from their CI runs. Merges to `main` touching `nix/**` (or the sources a nix package builds from, like `foxingress/`) trigger `deploy.yml`, which SSHes into each host as `nixpush`. The hosts then run `nixos-rebuild switch` against `git+https://git.foxden.network/FoxDen/core?dir=nix#<hostname>`, so **merging to main deploys to production**. Merges touching `nix/`, `dns/`, `cdn/`, `unifi/` or the console's apps (`foxingress/`, `foxmail/`, `dashboard/`, `ntpd/`, `pxe/`) also trigger `apply.yml`, which runs `dns.py apply`, `cdn.py apply` and `unifi.py apply` in that order. So these changes reach ClouDNS, OVH, Fastly and the UniFi gateway on merge, too. Its secrets are described in README.md ("Continuous deployment").

## Nix architecture

`nix/outputs.nix` auto-discovers everything. Nothing is listed by hand:

- **Systems**: every `.nix` file under `systems/<arch>/<hostname>/` becomes part of `nixosConfigurations.<hostname>`. To add config to a host, drop a file in its directory.
- **Macs**: hosts under `systems/aarch64-darwin/` become `darwinConfigurations.<hostname>` (nix-darwin), with every module under `modules/darwin/` instead of `modules/nixos/`. They aren't part of the global config, so their address, DNS and firewall rules are in `landevices/`. Only a Mac can build them; evaluating works anywhere (`nix eval .#darwinConfigurations.silverfox.system.drvPath`). The build runs shellcheck over all activation scripts, which evaluating doesn't, and CI doesn't build Macs: before a PR that changes them, copy the tree to the Mac and `nix build` it there (needs no root). Setting one up: README.md, "Macs". What `modules/nixos/users/doridian.nix` and `modules/darwin/doridian.nix` share is in `modules/home/`.
- **`landevices/`**: the devices on the network that don't run NixOS, and the DNS zones, firewall rules, … that belong to no host. Not a host: it can't be built and isn't in `nixosConfigurations`, but it is evaluated with the same modules, and the global config includes it as the system `landevices` (which firewall rules name with `system = "landevices"`). Check a change to it through the outputs (`dns.json`, `firewall.json.router`, …).
- **NixOS modules**: every `.nix` under `modules/nixos/` is imported into **every** host. Modules declare `options.foxDen.*` and gate their config behind `enable`.
- **Library (`foxDenLib`)**: every file under `modules/lib/` is imported with the flake inputs and merged into a nested attrset by path (`modules/lib/services/http.nix` → `foxDenLib.services.http`, and a `main.nix` maps to its directory). A lib file may also export `nixosModule`, which is added to every host. `foxDenLib`, all flake inputs, `hostName` and `systemArch` are available as module arguments.
- **Packages**: each `packages/<name>/package.nix` is merged into `pkgs`, along with the `packages` of every flake input (`modules/nixos/packages.nix`). The flake also exports a few of them as `packages.x86_64-linux` (on plain nixpkgs), with their `passthru.devShell` as `devShells.x86_64-linux`, for CI and local builds (`projectPackages` in `outputs.nix`).
- **Installing a host**: `foxden-install <host>` in the live installer (`installer/foxden-install`, see its README) checks the disks against the host's `disks.nix` (`foxDen.install`, `modules/nixos/install.nix`, with the layouts in `modules/lib/install.nix`), makes only what's missing after confirmation, and installs from zero or from the host's backupmgr backup (`--restore`). A change to a host's file systems, LUKS devices or pools has to go into its `disks.nix`, too: assertions compare them. `foxDen.install.bringup` is the host without its secrets, for a first boot before its new key is in `.sops.yaml`.
- **Cross-host global config**: `modules/lib/global/*` builds `dns`, `dhcp`, `firewall`, `kanidm`, `kerberos`, `foxIngress`, `foxMail` and similar from *all* `nixosConfigurations` plus `landevices/`. The results are passed back into each host as `specialArgs` and exported as flake outputs for unifi/dns. A change on one host can therefore change DNS, DHCP or firewall output for the gateway and for other hosts.

Typical service pattern (see `systems/x86_64-linux/islandfox/rmfakecloud.nix` + `modules/nixos/services/rmfakecloud.nix`):
- The service module defines `options.foxDen.services.<name>` via `foxDenLib.services.http.mkOptions` and builds its config with `services.make` / `services.http.make`. These run the service in its own network namespace attached to a "host".
- The system file enables the service and declares `foxDen.hosts.hosts.<name>`, typically with `config.lib.foxDenSys.mkVlanHost <vlan> { dns.fqdns, addresses, driver, webservice.enable, … }`. Addresses follow `10.<vlan>.x.y/16` and `fd2c:f4cb:63be:<vlan>::…/64`. Network drivers live in `modules/lib/hosts/drivers/`.
- Firewall rules are declared as `foxDen.firewall.rules` in nix and are realized as policies on the UniFi gateway (`unifi/`).

## Secrets

- `nix/secrets/<hostname>.yaml` is each host's default sops file, and `shared.yaml` is shared across hosts. Wrap secret-dependent config in `config.lib.foxDen.sops.mkIfAvailable` so hosts and builds without sops still evaluate.

## Gotchas (from README)

- ZFS datasets must use `mountpoint=legacy`.
- Hosts don't run packages' tests when they build (`nix/modules/nixos/skip-tests.nix`, a Nix `pre-build-hook`), so a `nix build` on one doesn't either, whatever `doCheck` says; CI's Nix daemon does. A derivation that is only there to run tests needs `foxdenKeepTests = true`. Don't turn tests off with a `doCheck = false` overlay: it changes the hashes, so nothing comes from the binary cache.
- Our own Python is fully typed: every function annotated, and clean under `mypy --strict` (`mypy.ini`, run by `./lint.sh python`). `Any` only where the data really is untyped (parsed JSON), narrowed from there; prefer TypedDict, dataclasses and Protocols; no `# type: ignore`, and a `cast` only with a comment saying why. A library without types or stubs goes into `mypy.ini`'s `ignore_missing_imports` list, and our side of it is still annotated.
- Our own JavaScript is always strict TypeScript (`strict` plus the flags of `nix/files/typescript/tsconfig.base.json` in every tsconfig; no `any`, `@ts-ignore`, non-null assertions or unchecked casts of untrusted data): browser pages, inline `<script>`s in firmware pages, Plasma and Emscripten scripts, ESLint configs. Never commit a `.js`: tsc type-checks and esbuild (or tsc) builds the JS at build time, into a gitignored path. Vendored upstream code is exempt.
- Never use `/var/run`; always use `/run`.
- `nix/modules/lib/routers.nix` (flake output `routers.json`) is still written for the two VRRP MikroTik routers: `unifi/` maps it onto the one gateway (VIPs become the gateway's addresses, the routers' own addresses become the gateway, their DHCP pools merge). The gateway name `router` (`foxDen.hosts.gateway`, `*.json.router`) is kept.
- `dns/dns.py apply` deletes every record in a public zone that nix doesn't declare, except apex NS records and the contents of the ACME zones. Likewise it deletes every OVH reverse that nix doesn't declare in an OVH IP block holding any IP nix names (OVH only takes a reverse whose name already resolves to the IP, so it retries for a minute). Declare new public records in nix (`foxDen.dns.records`, horizon `external` or `*`), never in the ClouDNS panel. Records whose value someone else keeps (`dynDns` A) keep their live value. Zones are never deleted.
- No public IPv6 at home (only the ULA `fd2c:f4cb:63be::/60`) until the ISP has it natively; icefox keeps OVH's. The dynamic A records are `wan` and `router` (externally; `nix/landevices/wan.nix`), which the gateway's DDNS (configured by `unifi.py apply --only ddns`, with the keys from `dns.py dynamic-keys`) keeps at its WAN address. `vpn`, `ntp` and every host interface with `dns.dynDns = true` get an external CNAME to `wan.foxden.network` instead, never to `router`, whose SSHFP an SSHFP lookup would follow the CNAME to (an ALIAS at a zone apex, the only place one is used for `wan`: ClouDNS caches what an ALIAS resolves to and never refreshes it, so apex names keep a stale WAN address after it changes). foxIngress (10.2.2.1, which the port forwards for 80/443 point at), foxMail (`mailer`, 10.2.2.2) and the rack dashboard (`status`, 10.2.2.3) and `foxden-upsguard` (`upsguard`, 10.2.2.4: shuts the NVR down when `ups-rack` runs low and turns it back on, `dashboard/README.md`) run on the UniFi console itself: static arm64 binaries under the console's systemd, each in its own netns bridged into `br2`. So does the NTP server (`ntpd/`), but in the console's own namespace, on every VLAN's gateway address (`nix/modules/lib/udm.nix`, hosts in `landevices/udm-apps.nix`), deployed over SSH by `unifi/unifi.py apply --only apps`. `foxden-restore.service` on the console puts the apps' units, users and root's SSH keys (`sshKeys` in `udm.nix`, a marked block of `authorized_keys`) back from `/data/foxden` at every boot, so they survive firmware updates. foxMail sends through the SOCKS5 relay on icefox (`icefox/mail-relay.nix`). `dns.py apply` fails the whole run if a foxMail's DKIM keys (`:9002/dkim.json`) are unreachable.
- `unifi/unifi.py apply` deletes every user-defined firewall policy, content filtering rule, static DNS record, port forward, network, WireGuard tunnel, `wg-s2s` peer and static route nix doesn't declare, and releases DHCP reservations nix doesn't declare. It never touches `wg-vpn` peers, which belong to the VPN portal. Change these in nix, never in the UniFi UI. Entities the console defines or derives itself are left alone.
- `cdn/cdn.py apply` puts every versioned change (backend, VCL, dictionaries, settings) into a clone of the active Fastly version and activates it only if it validates. It deletes versioned entities (snippets, headers, conditions, …) and `static_root` items that `cdn/` doesn't declare, so change the CDN there, never in the Fastly UI. It never touches `vpn_peers` items, which `foxden-vpn-portal` owns.
- Public zones are delegated to the vanity nameservers `ns1.doridian.net`, `ns2.doridian.de`, `ns3.foxden.network` and `ns4.f0x.es` (`foxDen.dns.authorities` in `nix/landevices/domains.nix`), which are ALIASes to ClouDNS's pns41-44, with glue at the registrars. Never enable DNSSEC on them: the gateway overrides names in these zones for the LAN.
- ACME DNS-01 goes through dynamic TXT records (`dynDns = true`). At ClouDNS each becomes a CNAME into a zone `<acmeGroup>.acme.foxden.network` (`dns/dns.py acme-zones`), and whoever requests the certificate writes it as an API sub-user delegated only that zone. `dns/acme-subusers.sh` makes the sub-users: it gives each zone a sub-user `acme-<zone label>` and writes its credentials into the sops secret that uses them (its `targets` table; add a row when adding an ACME consumer). It is idempotent, `--rotate` renews every password, and zones not managed here (bambu-x1) get a 0600 file under `$XDG_RUNTIME_DIR` instead.
- The Go vendor hashes live in `vpn/vendor-hash.txt`, `dashboard/vendor-hash.txt`, `foxingress/vendor-hash.txt`, `foxmail/vendor-hash.txt`, `tapemgr/vendor-hash.txt`, `uds-proxy/vendor-hash.txt`, `oauth-jit-radius/vendor-hash.txt`, `superfan/vendor-hash.txt`, `foxcast/vendor-hash.txt`, `plscam360/vendor-hash.txt` and `foxcompute/vendor-hash.txt`. Renovate regenerates all of them on Go dep bumps (`renovate-local.json`; add a new Go module there). After changing deps by hand, run e.g. `../maid/tools/auto-nix-hash vpn/vendor-hash.txt './nix#nixosConfigurations.islandfox.pkgs.foxden-vpn.goModules'` from the repo root (FoxDen/maid checked out alongside core; `foxden-dashboard`, `foxingress`, `foxmail`, `tapemgr`, `uds-proxy`, `oauth-jit-radius`, `superfan`, `foxcast`, `plscam360`, `foxcompute` likewise). The Python projects (`gitbackup/`, `nvfw-mirror/`) the npm ones (`fadumper/`, `e621dumper/`, `sheetfox/`, `foxcaves/`) and the Rust ones (`plsrdp/`, `netcmdr/`) need no hash: uv2nix, `importNpmLock` and `buildRustPackage`'s `cargoLock.lockFile` read their `uv.lock`, `package-lock.json` and `Cargo.lock`, which Renovate updates.
