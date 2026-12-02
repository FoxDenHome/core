# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Monorepo controlling the FoxDen homelab. Four independent subprojects, all driven by one source of truth: the NixOS flake in `nix/`.

- `nix/` — NixOS configs for all Linux hosts (bengalfox, islandfox, icefox, …), plus flake outputs (`dns`, `dhcp`, `firewall`, `foxIngress`, `foxMail`, `ipReverses`, …) that the other subprojects consume.
- `mikrotik/` — Python (uv) tool that pushes the generated config to the RouterOS routers (`router`, `router-backup`) over the RouterOS API.
- `dns/` — Stateless reconciler (plain Python, stdlib only) for public DNS. It makes the zones at ClouDNS match the flake output `dns.json` plus the routers' DKIM keys, and the reverse DNS of the public IPs at OVH match `ipReverses.json` (its `ovh` part). It also hands `mikrotik/` the DynamicURL keys (`dynamic-keys`) and ACME zones (`acme-zones`).
- `cdn/` — Stateless reconciler (plain Python, stdlib only) for the Fastly CDN service (`cdn.foxden.network`, `foxden.network`, `www.foxden.network`): VCL, the `static/` files it serves, domains and TLS subscription.
- `vpn/` — Go WireGuard client daemon/tray (`foxden-vpnd`), self-service portal and expose edge. See `vpn/README.md` for the design. Packaged into nix as `nix/packages/foxden-vpn`.
- `dotfiles/` — doridian's dotfiles (fish config and functions, git, ssh, tmux, screen, wezterm, terraform). Packaged as `nix/packages/foxden-dotfiles` and linked into `/home/doridian` by home-manager on every host (`nix/modules/nixos/users/doridian.nix`); workstations get the endpoint gitconfig (`foxDen.dotfiles.endpoint`). On servers doridian comes from Kanidm, so the module declares a disabled `users.users.doridian` that only feeds home-manager the uid and home.
- `packetfox/` — PacketFox (`pfox`, https://pfox.foxden.network): captures on the routers (mangle `sniff-tzsp`), UniFi APs and NixOS hosts (`pfox-agent`) at once and follows packets across them, in a Wireshark-like UI backed by `sharkd`. See `packetfox/README.md`. Packaged into nix as `nix/packages/packetfox`.

## Commands

```sh
# Nix (run from nix/)
nix run 'nixpkgs#nixfmt-tree' -- --ci            # lint (CI); drop --ci to format
nix build .#nixosConfigurations.<host>.config.system.build.toplevel   # build a host
nix build .#dns.json --no-link --print-out-paths   # inspect a generated output (also dhcp.json.router, firewall.json.router, …)
./repl.sh                                          # nix repl on the flake
./installer-uki.sh [out.efi]                       # build the live installer UKI, signed with ~/Documents/foxden_pxe.key (USB: EFI/BOOT/BOOTX64.EFI)

# MikroTik (run from mikrotik/)
uv run ruff check
uv run pyright
uv run python -m unittest                          # all tests (unittest, not pytest)
uv run python -m unittest tests.test_dns           # single module; append .Class.test_name for one test
./configure.py                                     # APPLIES config to the live routers
./backup.sh [mirror_dir]                           # pull RouterOS backups/exports

# DNS (run from dns/; needs CLOUDNS_AUTH_ID, CLOUDNS_PASSWORD, and OVH_ENDPOINT,
# OVH_APPLICATION_KEY, OVH_APPLICATION_SECRET, OVH_CONSUMER_KEY)
./dns.py plan [--only cloudns|ovh]                 # diff ClouDNS and OVH reverses against nix
./dns.py apply [--only cloudns|ovh]                # APPLIES it (asks first; ClouDNS before OVH)
python3 -m unittest                                # tests

# CDN (run from cdn/; needs FASTLY_API_KEY)
./cdn.py plan [--no-nix]                           # diff Fastly against cdn/ (and check the nix DNS points at it)
./cdn.py apply                                     # APPLIES it (asks first)
python3 -m unittest                                # tests

# VPN (run from vpn/)
make            # go build ./cmd/... into bin/
make test       # go vet + go test
go test ./internal/<pkg> -run <TestName>

# PacketFox (run from packetfox/)
make test       # go vet + go test; SHARKD=<path> adds the sharkd end-to-end test

./update-all.sh   # flake update + factorio mod list + mikrotik configure
```

CI (`.forgejo/workflows/lint.yml`) runs nixfmt, and ruff (over all Python, including `mikrotik/`, `dns/` and `cdn/`). `main` is protected and changes land through PRs on Forgejo. Open them from a branch pushed to `origin` (e.g. `git push origin HEAD:<branch>` then `fj pr create --head <branch> --base main`), not with AGit (`refs/for/main/...`): Forgejo treats AGit PRs as fork PRs and withholds secrets (like `EXT_GITHUB_TOKEN`) from their CI runs. Merges to `main` touching `nix/**` trigger `deploy.yml`, which SSHes into each host as `nixpush`. The hosts then run `nixos-rebuild switch` against `git+https://git.foxden.network/FoxDen/core?dir=nix#<hostname>`, so **merging to main deploys to production**. Merges touching `nix/`, `dns/`, `cdn/`, `mikrotik/` or `dashboard/` also trigger `apply.yml`, which pushes the dashboard image and then runs `dns.py apply`, `cdn.py apply` and `mikrotik/configure.py` in that order. So these changes reach ClouDNS, OVH, Fastly and the routers on merge, too. Its secrets and the router user `foxden-ci` are described in README.md ("Continuous deployment").

## Nix architecture

`nix/outputs.nix` auto-discovers everything. Nothing is listed by hand:

- **Systems**: every `.nix` file under `systems/<arch>/<hostname>/` becomes part of `nixosConfigurations.<hostname>`. To add config to a host, drop a file in its directory.
- **NixOS modules**: every `.nix` under `modules/nixos/` is imported into **every** host. Modules declare `options.foxDen.*` and gate their config behind `enable`.
- **Library (`foxDenLib`)**: every file under `modules/lib/` is imported with the flake inputs and merged into a nested attrset by path (`modules/lib/services/http.nix` → `foxDenLib.services.http`, and a `main.nix` maps to its directory). A lib file may also export `nixosModule`, which is added to every host. `foxDenLib`, all flake inputs, `hostName` and `systemArch` are available as module arguments.
- **Packages**: each `packages/<name>/package.nix` is merged into `pkgs`, along with the `packages` of every flake input (`modules/nixos/packages.nix`).
- **Cross-host global config**: `modules/lib/global/*` builds `dns`, `dhcp`, `firewall`, `kanidm`, `kerberos`, `foxIngress`, `foxMail` and similar from *all* `nixosConfigurations`. The results are passed back into each host as `specialArgs` and exported as flake outputs for mikrotik/dns. A change on one host can therefore change DNS, DHCP or firewall output for the routers and for other hosts.

Typical service pattern (see `systems/x86_64-linux/islandfox/rmfakecloud.nix` + `modules/nixos/services/rmfakecloud.nix`):
- The service module defines `options.foxDen.services.<name>` via `foxDenLib.services.http.mkOptions` and builds its config with `services.make` / `services.http.make`. These run the service in its own network namespace attached to a "host".
- The system file enables the service and declares `foxDen.hosts.hosts.<name>`, typically with `config.lib.foxDenSys.mkVlanHost <vlan> { dns.fqdns, addresses, driver, webservice.enable, … }`. Addresses follow `10.<vlan>.x.y/16` and `fd2c:f4cb:63be:<vlan>::…/64`. Network drivers live in `modules/lib/hosts/drivers/`.
- Firewall rules are declared as `foxDen.firewall.rules` in nix and are realized on the MikroTik routers.

## Secrets

- `nix/secrets/<hostname>.yaml` is each host's default sops file, and `shared.yaml` is shared across hosts. Wrap secret-dependent config in `config.lib.foxDen.sops.mkIfAvailable` so hosts and builds without sops still evaluate.

## Gotchas (from README)

- ZFS datasets must use `mountpoint=legacy`.
- Never use `/var/run`; always use `/run`.
- `mikrotik/` manages nearly all RouterOS config. `configure/basics.py` handles interfaces, VLANs, VRRP, addresses, DHCP servers, routing and system settings, using the addressing plan in `nix/modules/lib/routers.nix` (flake output `routers.json`). Users, passwords, certificates and WireGuard keys/peers are set by hand. Basics prunes rows it doesn't know in the tables it owns, so add new router config there rather than by hand.
- PacketFox creates and removes RouterOS rows commented `pfox` (mangle, filter, address list `pfox`) while capturing; `configure/firewall.py` skips them. Don't use that comment for anything else.
- `dns/dns.py apply` deletes every record in a public zone that nix doesn't declare, except apex NS records and the contents of the ACME zones. Likewise it deletes every OVH reverse that nix doesn't declare in an OVH IP block holding any IP nix names (OVH only takes a reverse whose name already resolves to the IP, so it retries for a minute). Declare new public records in nix (`foxDen.dns.records`, horizon `external` or `*`), never in the ClouDNS panel. Records whose value someone else keeps (`dynDns` A) keep their live value. Zones are never deleted.
- No public IPv6 at home (only the ULA `fd2c:f4cb:63be::/60`) until the ISP has it natively; icefox keeps OVH's. The only dynamic A records are `wan`, `router` and `router-backup` (`nix/systems/x86_64-linux/landevices/wan.nix`), which the routers' dyndns script keeps at their WAN address. A host interface with `dns.dynDns = true` gets an external ALIAS to `wan.foxden.network` instead. Outbound SMTP of the routers' foxMail leaves through the SOCKS5 relay on icefox (`icefox/mail-relay.nix`).
- `cdn/cdn.py apply` puts every versioned change (backend, VCL, dictionaries, settings) into a clone of the active Fastly version and activates it only if it validates. It deletes versioned entities (snippets, headers, conditions, …) and `static_root` items that `cdn/` doesn't declare, so change the CDN there, never in the Fastly UI. It never touches `vpn_peers` items, which `foxden-vpn-portal` owns.
- Public zones are delegated to the vanity nameservers `ns1.doridian.net`, `ns2.doridian.de`, `ns3.foxden.network` and `ns4.f0x.es` (`foxDen.dns.authorities` in `nix/systems/x86_64-linux/landevices/domains.nix`), which are ALIASes to ClouDNS's pns41-44, with glue at the registrars. Never enable DNSSEC on them: the routers override names in these zones for the LAN.
- ACME DNS-01 goes through dynamic TXT records (`dynDns = true`). At ClouDNS each becomes a CNAME into a zone `<acmeGroup>.acme.foxden.network` (`dns/dns.py acme-zones`), and whoever requests the certificate writes it as an API sub-user delegated only that zone. `dns/acme-subusers.sh` makes the sub-users: it gives each zone a sub-user `acme-<zone label>` and writes its credentials into the sops secret that uses them (its `targets` table; add a row when adding an ACME consumer). It is idempotent, `--rotate` renews every password, and zones not managed here (bambu-x1) get a 0600 file under `$XDG_RUNTIME_DIR` instead.
- The `vpn/` Go vendor hash lives in `vpn/vendor-hash.txt`. Renovate regenerates it on Go dep bumps; after changing deps by hand, run `../maid/tools/auto-nix-hash vpn/vendor-hash.txt './nix#nixosConfigurations.islandfox.pkgs.foxden-vpn.goModules'` from the repo root (FoxDen/maid checked out alongside core).
