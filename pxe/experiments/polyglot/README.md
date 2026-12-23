# polyglot

An experiment, not used by anything: one UEFI binary that network-boots on both
x86_64 and aarch64, for DHCP servers that hand every client the same file name.

A PE file names a single machine type and the firmware checks it before running
anything, so instructions that mean something else on each CPU don't help. There
is one type meant for every CPU, though: EFI Byte Code (EBC, `0x0EBC`), which the
firmware interprets. `polyglot.asm` is a stub in it that carries a native iPXE for
each architecture, offers them to the firmware's `LoadImage` and starts the one it
takes. aarch64 goes first, as ARM firmware with an x64 emulator (X86EmulatorPkg,
MultiArchUefiPkg) should take the x64 image as well (not tested).

```sh
./run.sh x64        # stock OVMF
./run.sh aa64-ebc   # ArmVirtQemu with EbcDxe added
./run.sh aa64       # stock ArmVirtQemu: refuses it
```

## Results (QEMU, December 2026)

| Firmware | Result |
|---|---|
| x64 edk2 202611, stock | boots, `buildarch=x86_64` |
| aarch64 edk2 202611 with `EbcDxe` added | boots, `buildarch=arm64` |
| aarch64 edk2 202611, stock | downloads it, refuses to load it |
| aarch64 edk2 202408 bundled with QEMU | the same |
| x64 with Secure Boot, stub and both iPXEs signed | boots |
| x64 with Secure Boot, only the stub signed | the stub runs, both iPXEs are refused |

- edk2 still has the interpreter for aarch64 (`MdeModulePkg/Universal/EbcDxe`), but
  `ArmVirtPkg` doesn't include it. No real hardware was tried.
- Secure Boot: sign the two iPXEs before assembling, then the result. `sbsign`
  can't sign EBC ("Invalid PE header magic"), `osslsigncode` can. Not tried on
  aarch64, and not scripted here.
- On aarch64, `-cpu cortex-a57` together with `bootindex=1` on the NIC never tried
  PXE. `run.sh` uses `-cpu max` and no `bootindex`.

For real ARM machines, having `foxden-pxed` pick the file by the client's
architecture (DHCP option 93) needs nothing of the firmware.

The EBC macros are [fasmg-ebc](https://github.com/pbatard/fasmg-ebc), fetched at
build time.
