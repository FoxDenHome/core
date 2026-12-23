#!/usr/bin/env bash
# Network-boots the polyglot in QEMU and prints the console.
#
#   ./run.sh x64|aa64|aa64-ebc [SECONDS]
set -euo pipefail
cd "$(dirname "$0")"

target=${1:?usage: ./run.sh x64|aa64|aa64-ebc [SECONDS]}
seconds=${2:-60}

tftp=$(nix-build --no-out-link -A tftp)
fw=$(nix-build --no-out-link -A "fw-$target")

case $target in
x64)
	cmd=(qemu-system-x86_64 -machine q35,accel=kvm -cpu host -bios "$fw/FV/OVMF.fd")
	;;
aa64 | aa64-ebc)
	cmd=(qemu-system-aarch64 -machine virt,gic-version=3 -cpu max -bios "$fw/FV/QEMU_EFI.fd")
	;;
*)
	echo "unknown target $target" >&2
	exit 1
	;;
esac

# The NIC's own option ROM is x64 iPXE, hence romfile=. QEMU never exits by
# itself: the demo ends in a sleep, or the firmware in its menu.
(timeout --foreground "$seconds" "${cmd[@]}" \
	-m 1024 -display none -monitor none -serial stdio -no-reboot \
	-netdev "user,id=n0,tftp=$tftp,bootfile=polyglot.efi" \
	-device virtio-net-pci,netdev=n0,romfile= -device virtio-rng-pci \
	</dev/null 2>&1 || true) |
	tr -d '\r' | sed -E 's/\x1b\[[0-9;=?]*[A-Za-z]//g' | grep -av '^ *$'
