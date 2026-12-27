# foxden-install

Installs, repairs or restores one of our NixOS hosts from the live installer
(network boot, see `pxe/README.md`, or USB, `nix/installer-uki.sh`):

```sh
foxden-install fennec            # look, show the plan, ask, then do it
foxden-install fennec --check    # only look: exits with 2 if there's something to do
foxden-install fennec --restore  # /nix/persist from the latest backup, not from zero
```

It can be run in any state, any number of times. First it only looks, with everything opened
read-only: it unlocks and mounts what's there and compares it with the host's `disks.nix`. A
finished install gets a "Nothing to do", and not a single sector written. Otherwise it lists what's
missing, asks, and makes only that: partitions, LUKS, RAID, LVM, file systems, SSH host keys,
Secure Boot keys, the system and its boot loader, ZFS pools and datasets. If it's interrupted, run
it again.

It never erases anything by itself. If a disk has something else on it, it says what, and asks for
the disk's name (or takes `--erase NAME`). If the disks can't be told apart by their serial numbers,
as when one was replaced, `--disk NAME=/dev/...` says which is which, and `--disk NAME=none` that
one is missing.

New disks get the UUIDs that the config already names, so nothing has to change there.

A new disk in a RAID1 syncs in the background, also after the reboot. Until `/proc/mdstat` shows
`[UU]`, the other disk has the only complete copy, so leave that one in.

## Secrets

A host reads its sops secrets with its SSH host key. If it has a new one, the script prints what to
change in `nix/.sops.yaml`, the `sops updatekeys` commands and the new SSHFP records. Until that's
merged, it can install

- the full system, if you'd rather merge first: run it again once you have, or
- the *bring-up* system (`--bringup`): the same without its secrets, and so without the services
  that need them. Root's password is asked for. After merging, `/etc/foxden/nixos/update.sh` or
  another run of the script replaces it.

Pools' keys are in sops, too, so `ztank` and `zhdd` are only made or imported once those can be read.

## Restoring

`--restore [SNAPSHOT]` restores `/nix/persist`, and other file systems from the backup that are
empty (bengalfox's `/mnt/zssd`), with restic from the repositories in the host's `backupmgr` secret,
the newest of all that can be read, or that of `--repo NAME`. The plan says which one it is, and which
repositories couldn't be read. As the host's key is in that very backup, it asks for your own
age key to read the secret, and only keeps it in memory. `--backup-config FILE` takes a
`config.json` instead. A repository on a pool of the host itself (bengalfox) is read from there,
with the pool imported read-only.

Everything is restored next to its place and then moved there, so an interrupted restore is never
taken for a finished one. The host has its old keys afterwards: nothing changes in sops. An existing
`/nix/persist` is never replaced: `--move-persist` keeps it as `/nix/persist.old-<time>`.

## Building

Nothing that gets built runs its tests, as on the hosts themselves (`skip-tests.nix`): the script
builds the target's hook first and uses it for the rest. Packages come from the binary cache if it
can be reached.

## Tests

Neither runs in CI: they need KVM.

- `nix build ./nix#installer.tests.<host> -L` has the host's disks in a VM, and cuts the power after
  every single step, damages and removes things, and checks that a correct install isn't written to.
- `nix/installer/e2e.py <host>` boots the real image with Secure Boot and a TPM, installs the real
  config (with made-up secrets), boots it, and restores it from a backup onto empty disks.
