#!/bin/sh
# Puts the FoxDen apps back on the UniFi console from what /data/foxden keeps
# (nix/modules/lib/udm.nix): run at every boot by foxden-restore.service, and
# by unifi/unifi.py apps after it changes the shared files.
#
# /data survives firmware updates. Most of the root overlay does too, but an
# update deletes a list of paths from it (overlay_upgrade_cleanup in
# /usr/share/initramfs-tools/scripts/ubnt) that may grow. So this makes sure
# of, from /data/foxden:
#   - the system users foxden-<app> (users: "<name> <uid>" per line)
#   - root's SSH keys nix declares (ssh/authorized_keys), as a marked block of
#     /root/.ssh/authorized_keys; lines outside it are left alone
#   - every unit (units/, the copy unifi.py keeps next to /etc/systemd/system)
#     installed, enabled and started
#
# This unit itself lives in /etc/systemd/system: nothing under /data is run on
# its own, and the on-boot packages of unifios-utilities don't survive an
# update here (ubnt-dpkg-restore only reinstalls Ubiquiti's packages).
set -u

root="$(dirname "$(readlink -f "$0")")"
units=/etc/systemd/system
status=0

# Users
while read -r name uid; do
	[ -n "${name}" ] || continue
	user="foxden-${name}"
	getent group "${user}" >/dev/null || groupadd --system --gid "${uid}" "${user}" || status=1
	getent passwd "${user}" >/dev/null || useradd --system --uid "${uid}" --gid "${uid}" \
		--no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "${user}" || status=1
done <"${root}/users"

# SSH keys
begin='# BEGIN foxden (unifi/unifi.py apps, nix/modules/lib/udm.nix)'
end='# END foxden'
keys="${root}/ssh/authorized_keys"
ak=/root/.ssh/authorized_keys
mkdir -p /root/.ssh
chmod 0700 /root/.ssh
touch "${ak}"
tmp="$(mktemp /root/.ssh/.authorized_keys.XXXXXX)"
{
	# Everything outside the block, minus lines the block has anyway
	sed "/^# BEGIN foxden /,/^# END foxden\$/d" "${ak}" | grep -vxF -f "${keys}"
	echo "${begin}"
	cat "${keys}"
	echo "${end}"
} >"${tmp}"
if cmp -s "${tmp}" "${ak}"; then
	rm -f "${tmp}"
else
	chmod 0600 "${tmp}"
	mv "${tmp}" "${ak}"
	echo "restored ${ak}"
fi

# Units
reload=0
for unit in "${root}"/units/*; do
	[ -f "${unit}" ] || continue
	name="$(basename "${unit}")"
	if ! cmp -s "${unit}" "${units}/${name}"; then
		install -m 0644 "${unit}" "${units}/${name}" || status=1
		echo "restored ${units}/${name}"
		reload=1
	fi
done
[ "${reload}" = 0 ] || systemctl daemon-reload || status=1

for unit in "${root}"/units/*; do
	name="$(basename "${unit}")"
	case "${name}" in
	# Templates and what the timer runs aren't enabled; this one already is
	*@.service | foxden-netns-check.service | foxden-restore.service) continue ;;
	esac
	if ! systemctl -q is-enabled "${name}" 2>/dev/null; then
		systemctl enable "${name}" || status=1
		echo "enabled ${name}"
	fi
	# --no-block: this runs as a unit itself, at boot before multi-user.target
	systemctl -q is-active "${name}" || systemctl start --no-block "${name}" || status=1
done

exit "${status}"
