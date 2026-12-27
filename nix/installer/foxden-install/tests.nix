# foxden-install in VMs with disks of the sizes and serial numbers that a host's manifest names:
# nix build ./nix#installer.tests.fennec -L runs all of its tests, and
# nix build ./nix#installer.tests.fennec.repairs -L one of them (power, repairs or restore). They
# need KVM and aren't run in CI. The system they install is a small one, already built. ../e2e.py
# installs the real ones, from the real image, and boots them.
{
  pkgs,
  manifest,
  ukiModule,
}:
let
  inherit (pkgs) lib;
  inherit (manifest) host;

  sizes = {
    # Smaller than any of ours, as only the ends of a disk count
    default = 4000000;
  };
  diskNames = lib.attrNames manifest.disks;

  # What gets installed: boots like the hosts do, from a UKI signed with the host's own key
  system =
    name: extra:
    (import "${pkgs.path}/nixos/lib/eval-config.nix" {
      system = null;
      specialArgs.systemArch = "x86_64-linux";
      modules = [
        ukiModule
        (
          { lib, ... }:
          {
            options.foxDen.boot = {
              secure = lib.mkOption { default = true; };
              espMounts = lib.mkOption { default = lib.sort (a: b: a < b) espMounts; };
              keepGenerations = lib.mkOption { default = 5; };
            };
            config = {
              nixpkgs.pkgs = pkgs;
              boot.loader.grub.enable = false;
              fileSystems."/" = {
                device = "none";
                fsType = "tmpfs";
              };
              documentation.enable = false;
              system.stateVersion = lib.trivial.release;
              networking.hostName = name;
              environment.etc = extra;
            };
          }
        )
      ];
    }).config.system.build.toplevel;
  espMounts = map (p: p.content.mount) (
    lib.filter (p: p.content.type == "esp") (
      lib.concatMap (d: d.partitions) (lib.attrValues manifest.disks)
    )
  );
  full = system "full" { };
  newer = system "newer" { "newer".text = "1"; };
  bringup = system "bringup" { "foxden/bringup".text = ""; };

  # .sops.yaml and SSHFP records are only read by foxden-install, for what to print
  flake = pkgs.runCommand "flake" { } ''
    mkdir -p $out/landevices/sshfp/records
    cp ${pkgs.writers.writeJSON "manifest.json" manifest} $out/manifest.json
    echo "  - &device_${host} age1old" > $out/.sops.yaml
    echo "4 2 00" > $out/landevices/sshfp/records/${host}.foxden.network
  '';

  test =
    part:
    pkgs.testers.runNixOSTest {
      name = "foxden-install-${host}-${part}";
      nodes.m =
        { lib, ... }:
        {
          virtualisation = {
            memorySize = 6144;
            cores = 4;
            useEFIBoot = true;
            efi.OVMF = (pkgs.OVMF.override { secureBoot = true; }).fd; # Without keys: in Setup Mode
            emptyDiskImages = map (name: {
              size = sizes.default;
              driveConfig.deviceExtraOpts.serial = manifest.disks.${name}.serial;
              # Killing the VM still loses what it didn't flush, but its flushes don't wait for the host's disk
              driveConfig.driveExtraOpts.cache = "unsafe";
              # A new RAID copies terabytes of zeros, which must not take up space on the host
              driveConfig.driveExtraOpts.discard = "unmap";
              driveConfig.driveExtraOpts.detect-zeroes = "unmap";
            }) diskNames;
            additionalPaths = [
              full
              newer
              bringup
            ];
          };
          boot.supportedFilesystems = [
            "xfs"
            "vfat"
          ]
          ++ lib.optional (manifest.pools != { }) "zfs";
          boot.zfs.package = pkgs.zfs_2_4;
          boot.zfs.forceImportRoot = false;
          networking.hostId = "12345678"; # Not the host's
          # New arrays sync, which would fill the disk images
          boot.kernel.sysctl."dev.raid.speed_limit_max" = 200;
          boot.kernel.sysctl."dev.raid.speed_limit_min" = 100;
          nix.settings = {
            substituters = lib.mkForce [ ];
            experimental-features = [
              "nix-command"
              "flakes"
            ];
          };
          environment.systemPackages = [
            (import ./package.nix { inherit pkgs; })
            pkgs.age
            pkgs.sops
            pkgs.ssh-to-age
            pkgs.jq
            pkgs.restic
            pkgs.gptfdisk
            pkgs.parted
            pkgs.mdadm
            pkgs.cryptsetup
            pkgs.lvm2
            pkgs.sbsigntool
            pkgs.xfsprogs
            pkgs.dosfstools
          ];
        };
      testScript = ''
        import json
        import re
        import shlex
        import subprocess

        HOST = "${host}"
        MANIFEST = json.loads(${builtins.toJSON (builtins.toJSON manifest)})
        FULL, NEWER, BRINGUP = "${full}", "${newer}", "${bringup}"
        DISKS = MANIFEST["disks"]
        WORKSTATION = not MANIFEST["raids"]
        PASSPHRASE = "correct horse"
        disk = {}
        LIST = r"find . -mindepth 1 -printf '%p %y %U %G %m %l\n' | sort"
        REPO = "/var/backup"
        if HOST == "bengalfox":
            REPO = "/mnt/zhdd/restic/bengalfox/main"
        REPOS = {
            "gone": {"uri": "/nowhere", "password": "x"},
            "stale": {"uri": "/var/stale", "password": "restic"},
            "main": {"uri": REPO, "password": "restic"},
        }
        BACKUPS = {"args": {"default": [], "backup": ["/nix/persist"]}, "environment": [], "repos": REPOS}
        SECRETS = json.dumps({"backupmgr": json.dumps(BACKUPS)})


        def ready():
            # After a boot: everything outside of the disks is gone
            m.wait_for_unit("multi-user.target")
            for line in m.succeed("lsblk -dno PATH,SERIAL").splitlines():
                for name, spec in DISKS.items():
                    if line.split()[1:] == [spec["serial"]]:
                        disk[name] = line.split()[0]
            assert set(disk) == set(DISKS), disk
            m.succeed("cp -r --no-preserve=mode ${flake} /tmp/flake; mkdir -p /tmp/flake/secrets")
            m.succeed(f"echo -n '{PASSPHRASE}' > /tmp/pass; echo -n wrong > /tmp/wrong")
            if m.execute("test -e /var/age.key")[0]:
                m.succeed("age-keygen -pq=false -o /var/age.key")
            merge(HOST_KEY)


        def merge(host_key):
            # The secrets, for a host key if there's one, as after a merge
            global HOST_KEY
            HOST_KEY = host_key
            to = m.succeed("age-keygen -y /var/age.key").strip() + (f",{host_key}" if host_key else "")
            for name in MANIFEST["sopsFiles"]:
                if name.endswith(".yaml"):
                    m.succeed(f"echo '{SECRETS}' | sops encrypt --age {to} --input-type json --output-type yaml /dev/stdin > /tmp/flake/secrets/{name}")
            for pool in MANIFEST["pools"].values():
                m.succeed("test -e /var/zfs.key || head -c 32 /dev/urandom > /var/zfs.key")
                m.succeed(f"sops encrypt --age {to} --input-type binary --output-type json /var/zfs.key > /tmp/flake/secrets/{pool['keyFile']}")


        def written():
            # Sectors, by disk
            return {n: int(m.succeed(f"cat /sys/block/{d[5:]}/stat").split()[6]) for n, d in disk.items()}


        def install(*args, code=0, system=FULL, passphrase="/tmp/pass", yes=True, env=""):
            flags = ["--manifest", "/tmp/flake/manifest.json", "--system", system, "--passphrase-file", passphrase]
            flags += ["--yes"] if yes else []
            got, text = m.execute(f"{env} foxden-install {HOST} {shlex.join([*flags, *args])} 2>&1", timeout=1800)
            print(text)
            assert got == code, f"exited with {got}, not {code}"
            # Nothing stays open
            m.fail("findmnt /mnt")
            m.succeed("test -z \"$(ls /dev/mapper | grep -v control)\"")
            return text


        def untouched(*args, **kwargs):
            # Not a single sector may be written
            m.succeed("udevadm settle; sync")
            before = written()
            text = install(*args, **kwargs)
            m.succeed("udevadm settle; sync")
            after = written()
            assert before == after, f"wrote to the disks: {before} {after}"
            return text


        def empty(dev):
            # Both ends have the headers of everything we use. These disks ignore blkdiscard
            end = int(m.succeed(f"blockdev --getsize64 {dev}")) - 64 * 2**20
            for seek in (0, end):
                m.succeed(f"dd if=/dev/zero of={dev} bs=1M count=64 seek={seek} oflag=seek_bytes conv=fsync status=none")
            m.succeed("udevadm settle")


        def new_disk(name):
            for number in range(1, len(DISKS[name]["partitions"]) + 1):
                empty(part(name, number))
            empty(disk[name])
            m.succeed(f"partprobe {disk[name]}; udevadm settle")


        def todo(text):
            return len(re.findall(r"^  to do ", text, re.MULTILINE))


        def correct():
            text = untouched()
            assert "Nothing to do" in text, text
            assert not todo(text), text


        def part(name, number):
            return f"{disk[name]}{number}"


        def open_all():
            for name, raid in MANIFEST["raids"].items():
                m.succeed(f"mdadm --assemble --run /dev/{name} --uuid={raid['uuid']} $(blkid -t TYPE=linux_raid_member -o device)")
            for luks, dev in LUKS.items():
                m.succeed(f"cryptsetup open --key-file=/tmp/pass {dev()} {luks}")
            if WORKSTATION:
                m.succeed("vgchange -ay main; udevadm settle")
            m.succeed(f"mkdir -p /tmp/nix; mount {NIX} /tmp/nix")


        def close_all():
            m.succeed("umount /tmp/nix; vgchange -an; udevadm settle")
            for luks in LUKS:
                m.succeed(f"cryptsetup close {luks}")
            for name in MANIFEST["raids"]:
                m.succeed(f"mdadm --stop /dev/{name}")


        if WORKSTATION:
            LUKS = {"primary": lambda: part("main", 2)}
            NIX = "/dev/main/nix"
            ESPS = [("main", 1)]
        else:
            LUKS = {r["content"]["name"]: (lambda name=name: f"/dev/{name}") for name, r in MANIFEST["raids"].items()}
            NIX = "/dev/mapper/nixroot"
            ESPS = [("root0", 1), ("root1", 1)]
        PERSIST = "/tmp/nix/persist/system"


        def state():
            # All that must survive a repair
            open_all()
            found = {
                "marker": m.succeed("cat /tmp/nix/persist/marker"),
                "keys": m.succeed(f"sha256sum {PERSIST}/etc/ssh/*"),
                "secureboot": m.succeed(f"cd {PERSIST}/etc/secureboot; find . -type f | sort | xargs sha256sum"),
                "ids": m.succeed(f"blkid -s UUID -o value {NIX}"),
            }
            for name, dev in LUKS.items():
                found[name] = m.succeed(f"cryptsetup luksDump --dump-json-metadata {dev()} | jq -c .keyslots; cryptsetup luksUUID {dev()}")
            if WORKSTATION:
                found["swap"] = m.succeed("blkid -s UUID -o value /dev/main/swap")
            for name, number in ESPS:
                found[f"esp:{name}"] = m.succeed(f"blkid -p -s UUID -o value {part(name, number)}")
            close_all()
            return found


        def repaired(before, *changed):
            after = state()
            for key in before:
                if key in changed:
                    assert before[key] != after[key], f"{key} should have changed"
                else:
                    assert before[key] == after[key], f"{key} changed: {before[key]} {after[key]}"
            correct()


        def power_cut():
            m.crash()
            # The enrolled keys stay, but aren't enforced: this VM's own kernel isn't signed, so the
            # firmware would boot what was just installed (which e2e.py does)
            subprocess.run([
                "${pkgs.python3Packages.virt-firmware}/bin/virt-fw-vars",
                "--inplace", m.state_dir / "m-efi-vars.fd", "--set-false", "SecureBootEnable",
            ], check=True)
            m.start()
            ready()


        HOST_KEY = ""


        def power():
            global HOST_KEY
            with subtest("Looking at empty disks changes nothing"):
                text = untouched("--check", code=2)
                assert "ERASE" not in text and "BLOCKED" not in text

            with subtest("An install goes on after the power went out at any point"):
                last = None
                for attempt in range(60):
                    got, text = m.execute(
                        f"FOXDEN_INSTALL_CRASH_AFTER=1 foxden-install {HOST} --manifest /tmp/flake/manifest.json"
                        f" --system {BRINGUP} --passphrase-file /tmp/pass --yes 2>&1", timeout=1800)
                    print(text)
                    if got == 0:
                        break
                    assert "Killed" in text or got == 137, f"{got}: {text}"
                    step = re.findall(r"^==> (.*)$", text, re.MULTILINE)[0]
                    assert step != last, f"Done before the power went out, but it was lost: {step}"
                    last = step
                    power_cut()
                print(f"{attempt} power cuts")
                assert attempt >= 10

            with subtest("The bring-up system is complete, and says what to do for the secrets"):
                open_all()
                HOST_KEY = m.succeed(f"ssh-to-age -i {PERSIST}/etc/ssh/ssh_host_ed25519_key.pub").strip()
                m.succeed("echo precious > /tmp/nix/persist/marker")
                assert "$y$" in m.succeed("cat /tmp/nix" + MANIFEST["bringupPasswordFile"].removeprefix("/nix"))
                close_all()
                text = untouched(system=BRINGUP)
                assert "Nothing to do" in text
                assert f"-  - &device_{HOST} age1old" in text
                assert f"+  - &device_{HOST} {HOST_KEY}" in text
                assert f"sops updatekeys --yes secrets/{HOST}.yaml" in text
                assert "SSHFP" in text

            with subtest("Once the secrets can be read, the full system replaces it"):
                merge(HOST_KEY)
                before = state()
                text = install()
                assert "bring-up system" in text
                if MANIFEST["pools"]:
                    assert "create the pool" in text
                repaired(before)


        def installed():
            # Here the secrets can be read after the first run, so the second one only makes the pools
            install()
            open_all()
            host_key = m.succeed(f"ssh-to-age -i {PERSIST}/etc/ssh/ssh_host_ed25519_key.pub").strip()
            m.succeed("echo precious > /tmp/nix/persist/marker")
            close_all()
            merge(host_key)
            if MANIFEST["pools"]:
                assert "create the pool" in install()
            correct()
            for name, raid in MANIFEST["raids"].items():
                # Both disks were empty, so they're the same already. Syncing terabytes would take hours
                parts = m.succeed(f"mdadm --examine --scan --config=partitions -v | grep -A1 {raid['uuid']} | grep -o '/dev/[a-z0-9,/]*' | tail -n1")
                parts = sorted(parts.strip().split(","))
                offset = m.succeed(f"mdadm --examine {parts[0]} | awk '/Data Offset/ {{ print $4 }}'").strip()
                args = f"--level=1 --raid-devices={len(parts)} --metadata=1.2 --uuid={raid['uuid']} --data-offset={offset}s"
                args += f" --bitmap=internal --homehost=any --name={name} --run --assume-clean"
                m.succeed(f"mdadm --create /dev/{name} {args} {' '.join(parts)} < /dev/null; udevadm settle; mdadm --stop /dev/{name}")
            correct()
            return state()


        def synced():
            # Until then, the disks that were there have the only complete copy
            for name, raid in MANIFEST["raids"].items():
                m.succeed(f"mdadm --assemble --run /dev/{name} --uuid={raid['uuid']} $(blkid -t TYPE=linux_raid_member -o device)")
                m.succeed(f"mdadm --wait /dev/{name} || true; grep -A1 '^{name} ' /proc/mdstat | grep UU; mdadm --stop /dev/{name}", timeout=1800)


        def repairs():
            global HOST_KEY
            before = installed()
            with subtest("Without --update, a newer config changes nothing. With it, only the system"):
                untouched(system=NEWER)
                install("--update", system=NEWER)
                repaired(before)
                install("--update", system=FULL)
                repaired(before)

            with subtest("The firmware has the keys"):
                out = m.succeed("od -An -tx1 /sys/firmware/efi/efivars/SetupMode-*").split()
                assert out[-1] == "00", out

            with subtest("A wrong passphrase stops it"):
                text = untouched(passphrase="/tmp/wrong", code=1)
                assert "stays locked" in text

            with subtest("An ESP without a file system"):
                name, number = ESPS[-1]
                m.succeed(f"wipefs -a {part(name, number)}; dd if=/dev/zero of={part(name, number)} bs=1M count=1")
                text = untouched("--check", code=2)
                assert todo(text) == 2, text
                install()
                repaired(before, *([] if WORKSTATION else [f"esp:{name}"]))
                before = state()

            with subtest("An ESP without a boot loader, or with one signed by someone else"):
                name, number = ESPS[0]
                for damage in ["rm /tmp/esp/EFI/BOOT/bootx64.efi", "sbattach --remove /tmp/esp/EFI/BOOT/bootx64.efi"]:
                    m.succeed(f"mkdir -p /tmp/esp; mount {part(name, number)} /tmp/esp; {damage}; umount /tmp/esp")
                    text = untouched("--check", code=2)
                    assert todo(text) == 1 and "install the boot loader" in text, text
                    install()
                    repaired(before)

            with subtest("The power goes out while the system gets installed"):
                open_all()
                m.succeed("rm /tmp/nix/var/nix/profiles/system*")
                close_all()
                m.execute(f"timeout -s KILL 6 foxden-install {HOST} --manifest /tmp/flake/manifest.json --system {FULL}"
                          " --passphrase-file /tmp/pass --yes >&2")
                power_cut()
                install()
                repaired(before)

            with subtest("Only a lost SSH host key is made anew, and then its secrets are locked"):
                open_all()
                m.succeed(f"rm {PERSIST}/etc/ssh/ssh_host_ed25519_key*")
                close_all()
                text = install()
                old = HOST_KEY
                open_all()
                HOST_KEY = m.succeed(f"ssh-to-age -i {PERSIST}/etc/ssh/ssh_host_ed25519_key.pub").strip()
                close_all()
                assert old != HOST_KEY and f"+  - &device_{HOST} {HOST_KEY}" in text, text
                merge(HOST_KEY)
                repaired(before, "keys")
                before = state()

            with subtest("A lost public key is only derived again"):
                open_all()
                m.succeed(f"rm {PERSIST}/etc/ssh/ssh_host_rsa_key.pub; : > {PERSIST}/etc/ssh/ssh_host_ed25519_key.pub")
                close_all()
                install()
                open_all()
                m.succeed(f"ssh-keygen -l -f {PERSIST}/etc/ssh/ssh_host_rsa_key.pub")
                assert m.succeed(f"ssh-to-age -i {PERSIST}/etc/ssh/ssh_host_ed25519_key.pub").strip() == HOST_KEY
                close_all()
                correct()
                before = state()

            with subtest("Half a Secure Boot key isn't replaced"):
                open_all()
                m.succeed(f"mv {PERSIST}/etc/secureboot/keys/db/db.pem /tmp/db.pem")
                close_all()
                assert "only half there" in untouched(code=1)
                open_all()
                m.succeed(f"mv /tmp/db.pem {PERSIST}/etc/secureboot/keys/db/db.pem")
                close_all()
                repaired(before)

            with subtest("A lost partition table is made again around the data"):
                name = "main" if WORKSTATION else "root0"
                m.succeed(f"sgdisk --zap-all {disk[name]}; partprobe {disk[name]}; udevadm settle")
                text = untouched("--check", code=2)
                assert "ERASE" not in text and todo(text) == 1 and "around the data" in text, text
                install()
                repaired(before)

            with subtest("Other IDs than in the config"):
                if WORKSTATION:
                    m.succeed(f"fatlabel -i {part('main', 1)} 12345678")
                    m.succeed(f"cryptsetup luksUUID --batch-mode --uuid=11111111-2222-3333-4444-555555555555 {part('main', 2)}")
                    text = untouched("--check", code=2)
                    assert todo(text) == 2, text
                    install()
                    repaired(before)

            if WORKSTATION:
                with subtest("Swap without a signature"):
                    open_all()
                    m.succeed("wipefs -a /dev/main/swap; dd if=/dev/zero of=/dev/main/swap bs=1M count=1")
                    close_all()
                    text = untouched("--check", code=2)
                    assert todo(text) == 1 and "make swap" in text, text
                    install()
                    repaired(before, "swap")
                    before = state()

                with subtest("A hibernated system is left alone"):
                    open_all()
                    m.succeed("echo -n S1SUSPEND | dd of=/dev/main/swap bs=1 seek=4086 conv=notrunc")
                    close_all()
                    assert "hibernated" in untouched(code=1)
                    open_all()
                    m.succeed("echo -n SWAPSPACE2 | dd of=/dev/main/swap bs=1 seek=4086 conv=notrunc")
                    close_all()
                    repaired(before)
            else:
                with subtest("A member that dropped out of the array is added again"):
                    open_all()
                    m.succeed(f"mdadm /dev/md0 --fail {part('root1', 2)}")
                    # The kernel uses it until it has stopped the sync
                    m.wait_until_succeeds(f"mdadm /dev/md0 --remove {part('root1', 2)}", timeout=60)
                    m.succeed("touch /tmp/nix/persist/later; sync")
                    close_all()
                    text = untouched("--check", code=2)
                    assert "ERASE" not in text and "again" in text, text
                    install()
                    repaired(before)
                    open_all()
                    m.succeed("test -e /tmp/nix/persist/later")
                    close_all()
                    synced()

                with subtest("A disk that's missing doesn't stop the others"):
                    text = untouched("--check", "--disk", "root1=none", code=0)
                    assert "runs without root1" in text, text

                with subtest("A disk replaced by an empty one"):
                    new_disk("root0")
                    text = untouched("--check", code=2)
                    assert "ERASE" not in text, text
                    install()
                    repaired(before, "esp:root0")
                    before = state()

                with subtest("Without a complete copy, nothing is made anew"):
                    # The new disk hasn't got everything yet
                    text = untouched("--disk", "root1=none", code=1)
                    assert "only complete copy" in text, text

            for name, pool in MANIFEST["pools"].items():
                with subtest("The pool and its data stay, and a missing dataset is added"):
                    text = correct()
                    m.succeed(f"zpool import -N -d /dev {name}")
                    assert m.succeed(f"zfs get -Ho value encryption {pool['root']}").strip() == "aes-256-gcm"
                    guid = m.succeed(f"zpool get -Ho value guid {name}")
                    last = pool["datasets"][-1]
                    m.succeed(f"zfs destroy {last}; zpool export {name}")
                    text = untouched("--check", code=2)
                    assert todo(text) == 1 and last in text, text
                    install()
                    m.succeed(f"zpool import -N -d /dev {name}")
                    assert guid == m.succeed(f"zpool get -Ho value guid {name}")
                    m.succeed(f"zfs list {last}; zpool export {name}")
                    correct()

            with subtest("Another system's disk is only erased when told to"):
                name = "main" if WORKSTATION else "root0"
                new_disk(name)
                m.succeed(f"sgdisk -n 1:0:+100M -t 1:EF00 -n 2:0:+10G -t 2:0700 {disk[name]}")
                m.succeed(f"partprobe {disk[name]}; udevadm settle; mkfs.vfat {part(name, 1)}; mkfs.ext4 -q -F {part(name, 2)}")
                text = untouched(code=1)
                assert f"--erase {name}" in text, text
                text = untouched("--check", code=2)
                assert "ERASE" in text, text
                install("--erase", name)
                text = untouched()
                if WORKSTATION:
                    # Everything was new
                    assert "age1old" in text, text
                else:
                    repaired(before, "esp:root0")


        def chosen(text):
            # The repository in the plan
            found = re.search(r"restore /nix/persist from the backup \w+ of [\d :-]+ in (\w+)", text)
            return found and found[1]


        def restore():
            before = installed()
            with subtest("A backup, as backupmgr makes it"):
                open_all()
                m.succeed("mkdir -p /nix/persist; mount --bind /tmp/nix/persist /nix/persist")
                m.succeed("ln -s nowhere /nix/persist/link; chown 1234:5678 /nix/persist/marker; chmod 640 /nix/persist/marker")
                paths = "/nix/persist"
                if HOST == "bengalfox":
                    m.succeed("mount /dev/mapper/zssd /mnt/zssd --mkdir; echo ssd > /mnt/zssd/file")
                    paths += " /mnt/zssd"
                    m.succeed("mkdir -p /run/secrets; cp /var/zfs.key /run/secrets/zfs-zhdd.key; zpool import -N -d /dev zhdd; zfs load-key zhdd/ROOT")
                    m.succeed("mount -t zfs zhdd/ROOT/restic/bengalfox /mnt/zhdd/restic/bengalfox --mkdir")
                # A repository that stopped getting backups. As text, its time would be the newest
                m.succeed("mkdir -p /tmp/old/nix/persist; echo old > /tmp/old/nix/persist/old")
                stale = m.succeed("TZ=Pacific/Kiritimati date -d '-1 hour' '+%F %T'").strip()
                m.succeed("export RESTIC_REPOSITORY=/var/stale RESTIC_PASSWORD=restic; restic init;"
                          f" TZ=Pacific/Kiritimati unshare -m sh -c \"mount --bind /tmp/old/nix/persist /nix/persist; restic backup --host {HOST} --time '{stale}' /nix/persist\"")
                assert "+14:00" in m.succeed("restic -r /var/stale --password-command 'echo restic' snapshots --json")
                m.succeed(f"export RESTIC_REPOSITORY={REPO} RESTIC_PASSWORD=restic; restic init; restic backup --host {HOST} {paths}")
                files = m.succeed(f"cd /nix/persist; {LIST}")
                if HOST == "bengalfox":
                    m.succeed("umount /mnt/zssd /mnt/zhdd/restic/bengalfox; zpool export zhdd; rm -r /run/secrets")
                m.succeed("umount /nix/persist")
                close_all()

            with subtest("Restoring never replaces what's there"):
                assert "never replaces" in untouched("--restore", code=1)

            with subtest("After a restore, everything is as it was"):
                for name, spec in DISKS.items():
                    if spec["partitions"] and "ssd" not in name:
                        new_disk(name)
                    elif spec["partitions"]:
                        # bengalfox: the pool, with the backup, is still there, but zssd isn't
                        empty(part(name, 2))
                admin = "SOPS_AGE_KEY_FILE=/var/age.key"
                assert "--restore brings" in untouched("--check", code=2)
                assert "Can't read the backupmgr secret" in untouched("--restore", code=1)
                text = untouched("--restore", "--check", env=admin, code=2)
                assert "once they're back from the backup" in text
                assert chosen(text) == "main", text
                assert "gone: /nowhere isn't here" in text, text
                # restic retries for longer than anyone wants to wait
                silent = {"silent": {"uri": "rest:http://127.0.0.1:1/", "password": "x"}}
                config = json.dumps({**BACKUPS, "repos": {**silent, **REPOS}})
                m.succeed(f"echo {shlex.quote(config)} > /tmp/backups.json")
                text = untouched("--restore", "--check", "--backup-config", "/tmp/backups.json", env=admin, code=2)
                assert "silent: no answer within" in text and chosen(text) == "main", text
                assert chosen(untouched("--restore", "--repo", "stale", "--check", env=admin, code=2)) == "stale"
                cut_there = False
                for crash in [4] + [1] * 20:
                    got, text = m.execute(
                        f"{admin} FOXDEN_INSTALL_CRASH_AFTER={crash} foxden-install {HOST} --restore"
                        f" --manifest /tmp/flake/manifest.json --system {FULL} --passphrase-file /tmp/pass --yes 2>&1", timeout=1800)
                    print(text)
                    if got == 0:
                        break
                    assert "Killed" in text or got == 137, f"{got}: {text}"
                    cut_there |= "==> restore /nix/persist" in text
                    power_cut()
                assert got == 0 and cut_there
                assert "nothing to change in sops" in text, text
                open_all()
                after = m.succeed(f"cd /tmp/nix/persist; {LIST}").splitlines()
                gone = [f for f in files.splitlines() if f not in after]
                assert not gone, gone
                if HOST == "bengalfox":
                    assert m.succeed("mount /dev/mapper/zssd /mnt/zssd --mkdir; cat /mnt/zssd/file; umount /mnt/zssd").strip() == "ssd"
                close_all()
                after = state()
                for key in ("marker", "keys", "secureboot"):
                    assert before[key] == after[key], key
                for flags in (["--restore"], ["--restore", "--move-persist"]):
                    text = untouched(*flags, env=admin)
                    assert "Restored from" in text and "Nothing to do" in text, text
                correct()

            with subtest("An existing /nix/persist can be moved away, and a stale half of a restore isn't mixed in"):
                open_all()
                m.succeed("rm /tmp/nix/.foxden-restored; echo new > /tmp/nix/persist/newer")
                m.succeed("mkdir -p /tmp/nix/persist.restoring/x; echo junk > /tmp/nix/persist.restoring/x/junk")
                close_all()
                assert "never replaces" in untouched("--restore", env=admin, code=1)
                text = install("--restore", "--move-persist", env=admin)
                print(text)
                open_all()
                m.succeed("test -e /tmp/nix/persist.old-*/newer; test -e /tmp/nix/persist/marker")
                m.fail("test -e /tmp/nix/persist/newer || test -e /tmp/nix/persist/x || test -e /tmp/nix/persist.restoring")
                m.succeed("rm -r /tmp/nix/persist.old-*")
                close_all()
                correct()
                before = after


        m.start()
        ready()
        ${part}()
      '';
    };

  tests = lib.genAttrs (
    [
      "power"
      "repairs"
    ]
    ++ lib.optional manifest.backups "restore"
  ) test;
in
pkgs.linkFarm "foxden-install-${host}" tests // tests
