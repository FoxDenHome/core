# pxe

Network boot for `lan` (VLAN 2): a machine that boots from the network there
gets the live NixOS installer (`nix/installer`). Everything it needs is on the
router (the UniFi console) itself, so it works with every server down.

1. The console's DHCP names `ipxe.efi` on 10.2.2.5 (`netboot` in
   `nix/modules/lib/routers.nix`, applied by `unifi.py`'s `networks`). Only
   `lan` has it.
2. `foxden-pxed`, an app on the console (`nix/modules/lib/udm.nix`, host in
   `nix/landevices/udm-apps.nix`), hands that file out over TFTP. It's iPXE
   with `embed.ipxe` built in, using the firmware's network driver.
3. iPXE fetches `boot.ipxe` and then `installer.efi` from it over HTTP. The
   latter is a UKI of about 600 MB with the whole system in its initrd.

There, `foxden-install <host>` installs, repairs or restores one of our hosts:
`nix/installer/foxden-install/README.md`.

x86_64 UEFI only: UniFi's DHCP has a single file name for every client.

## The image

`.forgejo/workflows/pxe.yml` runs `deploy.sh` on `main`, which builds the image
(`installer.x86_64-linux.config.system.build.pxe`), signs both EFI binaries and
copies them to `/data/foxden/data/pxe` on the router over SSH. It only does so
if the image changed: the image's store path, which includes everything it's
built from, and the certificate make up the name of the directory `current`
points to. `unifi.py` deploys the server, but never touches the image.

```sh
./deploy.sh              # build, sign and deploy if it changed
./deploy.sh --out DIR    # only build and sign
make test                # the server's tests
```

## Secure Boot

`foxden_pxe.crt` is enrolled on every machine. Its key is the CI secret
`FOXDEN_PXE_KEY` and deliberately not the one the machines' own systems are
signed with: it may boot the installer, but doing so changes PCR 7, so the TPM
doesn't unseal their disks. With Secure Boot on, the firmware checks both iPXE
and the installer against it. HTTP and `boot.ipxe` are therefore not trusted
with anything: the UKI ignores the command line from it.
