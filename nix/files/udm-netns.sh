#!/bin/sh
# Network namespace of a FoxDen app on the UniFi console (nix/modules/lib/udm.nix):
# a veth with one end in the namespace (eth0, the app's address from nix) and
# the other (fx-<app>) a port of the VLAN's bridge.
#
#   netns.sh up <app>     set it up (foxden-netns@<app>.service)
#   netns.sh down <app>   remove it
#   netns.sh check        every app: put veths UniFi dropped from their bridge
#                         back (it rebuilds bridges when networks change), and
#                         recreate a namespace whose veth is gone
#                         (foxden-netns-check.timer)
set -eu

cmd="$1"
app="${2:-}"
dir="$(dirname "$0")"
host="fx-${app}"

down() {
	ip link del "${host}" 2>/dev/null || true
	ip netns del "${app}" 2>/dev/null || true
}

up() {
	# shellcheck disable=SC1090
	. "${dir}/apps/${app}/net.env"
	down
	ip netns add "${app}"
	ip link add "${host}" type veth peer name eth0 netns "${app}"
	ip -n "${app}" link set eth0 address "${MAC}"
	# No SLAAC or router advertisements: only the address from nix
	ip netns exec "${app}" sysctl -qw net.ipv6.conf.eth0.accept_ra=0
	ip netns exec "${app}" sysctl -qw net.ipv6.conf.eth0.autoconf=0
	ip -n "${app}" link set lo up
	ip -n "${app}" link set eth0 up
	# shellcheck disable=SC2153 # from net.env
	ip -n "${app}" addr add "${IPV4}" dev eth0
	ip -n "${app}" route add default via "${GATEWAY4}"
	if [ -n "${IPV6:-}" ]; then
		ip -n "${app}" addr add "${IPV6}" dev eth0 nodad
		ip -n "${app}" route add default via "${GATEWAY6}"
	fi
	attach
}

attach() {
	if [ "$(cat "/sys/class/net/${host}/master/uevent" 2>/dev/null | sed -n 's/^INTERFACE=//p')" != "${BRIDGE}" ]; then
		if [ -d "/sys/class/net/${BRIDGE}" ]; then
			echo "Attaching ${host} to ${BRIDGE}"
			ip link set "${host}" master "${BRIDGE}"
		else
			echo "Bridge ${BRIDGE} is missing" >&2
		fi
	fi
	ip link set "${host}" up
}

check() {
	for env in "${dir}"/apps/*/net.env; do
		app="$(basename "$(dirname "${env}")")"
		host="fx-${app}"
		systemctl -q is-active "foxden-netns@${app}.service" || continue
		if [ ! -d "/sys/class/net/${host}" ]; then
			echo "${host} is gone, recreating ${app}" >&2
			systemctl restart "foxden-netns@${app}.service" "foxden-${app}.service"
			continue
		fi
		# shellcheck disable=SC1090
		. "${env}"
		attach
	done
}

case "${cmd}" in
up)
	up
	;;
down)
	down
	;;
check)
	check
	;;
*)
	echo "usage: $0 up|down <app> | check" >&2
	exit 2
	;;
esac
