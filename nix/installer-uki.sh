#!/usr/bin/env bash
# Builds the installer UKI (installer/default.nix) and signs it with the
# foxden_pxe secure boot key. Copy the result to a FAT-formatted USB stick as
# EFI/BOOT/BOOTX64.EFI.
set -euo pipefail

OUT="$(realpath "${1:-installer-x86_64.efi}")"
cd "$(dirname "$0")"
KEY="${FOXDEN_PXE_KEY:-$HOME/Documents/foxden_pxe.key}"
CERT="${FOXDEN_PXE_CERT:-$HOME/Documents/foxden_pxe.crt}"

UKI="$(nix build '.#installer.x86_64-linux.config.system.build.uki' --no-link --print-out-paths)/nixos.efi"
sbsign --key "$KEY" --cert "$CERT" --output "$OUT" "$UKI"
chmod 644 "$OUT"
echo "Signed installer UKI: $OUT"
