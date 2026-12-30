#!/usr/bin/env bash
# Builds the network boot image (nix/installer), signs it with the foxden_pxe
# Secure Boot key and puts it on the router, which serves it from its own disk
# (pxe/README.md). Does nothing if the router has it already.
#
#   ./deploy.sh              build, sign and deploy if it changed
#   ./deploy.sh --force      even if it didn't
#   ./deploy.sh --out DIR    only build and sign, into DIR
#
# FOXDEN_PXE_KEY       the signing key's file, default ~/Documents/foxden_pxe.key
# PXE_SSH              where to deploy, default root@router.foxden.network
set -euo pipefail
cd "$(dirname "$0")"

key="${FOXDEN_PXE_KEY:-$HOME/Documents/foxden_pxe.key}"
cert="$PWD/foxden_pxe.crt"
target="${PXE_SSH:-root@router.foxden.network}"
# The data directory of the router's pxe app (nix/modules/lib/udm.nix), which
# unifi.py leaves alone
dir=/data/foxden/data/pxe

force=
out=
case "${1:-}" in
'') ;;
--force) force=1 ;;
--out) out="$(realpath -m "${2:?--out needs a directory}")" ;;
*)
	echo "usage: $0 [--force | --out DIR]" >&2
	exit 2
	;;
esac

attr='../nix#installer.x86_64-linux.config.system.build.pxe'
# The unsigned image's store path changes with anything that goes into it, and
# evaluating it builds nothing
path="$(nix eval --raw "$attr.outPath")"
id="$(cat <(echo "$path") "$cert" | sha256sum | cut -c1-32)"
echo "Image $id ($path)"

if [ -z "$out$force" ]; then
	live="$(ssh -o BatchMode=yes "$target" "readlink $dir/current || true")"
	if [ "$live" = "images/$id" ]; then
		echo "The router has it already"
		exit 0
	fi
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
nix build "$attr" --out-link "$work/unsigned"
mkdir "$work/signed"
cp -L "$work/unsigned/boot.ipxe" "$work/signed/"
for efi in ipxe.efi installer.efi; do
	# shellcheck disable=SC2016 # expanded by the inner sh
	nix shell --inputs-from ../nix 'nixpkgs#sbsigntool' -c sh -euc '
		sbsign --key "$1" --cert "$2" --output "$4" "$3"
		sbverify --cert "$2" "$4"
	' sh "$key" "$cert" "$work/unsigned/$efi" "$work/signed/$efi"
done
chmod 644 "$work"/signed/*
(cd "$work/signed" && sha256sum -- * >"$work/SHA256SUMS")
mv "$work/SHA256SUMS" "$work/signed/"

if [ -n "$out" ]; then
	mkdir -p "$out"
	cp "$work"/signed/* "$out/"
	echo "Signed image: $out"
	exit 0
fi

# The new image is complete and checked before the symlink moves to it, so the
# router always has a whole one, and machines loading the old one keep their
# open file.
receive="
set -eu
umask 022
mkdir -p $dir/images
cd $dir/images
staging=\$(mktemp -d .staging.XXXXXX)
trap 'rm -rf \"$dir/images/\$staging\"' EXIT
chmod 0755 \"\$staging\"
tar -x --no-same-owner -C \"\$staging\"
(cd \"\$staging\" && sha256sum --quiet -c SHA256SUMS)
if [ \"\$(readlink $dir/current || true)\" = images/$id ]; then
	# --force: move the live one out of the way
	mv $id $id.old
fi
rm -rf $id
mv \"\$staging\" $id
ln -sfn images/$id $dir/current.new
mv -T $dir/current.new $dir/current
find . -mindepth 1 -maxdepth 1 ! -name $id -exec rm -rf {} +
"
tar -c -C "$work/signed" . | ssh -o BatchMode=yes "$target" "$receive"
echo "Deployed to $target"
