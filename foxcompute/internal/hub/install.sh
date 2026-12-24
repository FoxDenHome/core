#!/bin/bash
# Installs the foxcompute agent on a machine that doesn't run NixOS, and has it
# report to the hub this script came from (foxcompute/ in FoxDen/core):
#   curl -fsSL HUB/agent/install.sh | sudo bash
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --uninstall
set -euo pipefail
umask 022
hub=@HUB@
unit=/etc/systemd/system/foxcompute-agent.service

die() {
	echo "foxcompute: $*" >&2
	exit 1
}

# Standard input is this script, so questions go to the terminal
ask() { # VARIABLE PROMPT
	IFS= read -r -p "$2" "$1" <&3 2>&3 || die "no answer; nothing was changed"
}

confirm() { # PROMPT
	local answer
	ask answer "$1 [y/N] "
	[[ $answer =~ ^([yY]|[yY][eE][sS])$ ]]
}

uninstall() {
	confirm "Remove the foxcompute agent from $name?" || die "nothing was changed"
	systemctl disable --now foxcompute-agent.service || true
	rm -f "$unit" /etc/systemd/system/foxcompute.slice \
		/usr/local/bin/foxcompute-agent /usr/local/bin/foxcompute-run
	rm -rf /etc/foxcompute
	systemctl daemon-reload
	echo "Removed. The hub forgets $name after 30 days."
}

# Everything is in functions, so that half a download does nothing
main() {
	[ "$(id -u)" = 0 ] || die "this has to run as root: curl -fsSL $hub/agent/install.sh | sudo bash"
	[ ! -e /etc/NIXOS ] || die "this is NixOS: use foxDen.services.foxcompute-agent instead"
	[ -d /run/systemd/system ] || die "this needs systemd"
	{ exec 3<>/dev/tty; } 2>/dev/null || die "this asks before it does anything, so it needs a terminal"
	local name
	name=$(uname -n) # what the agent reports as

	case "${1-}" in
	"") ;;
	--uninstall)
		uninstall
		return
		;;
	*) die "unknown argument: $1" ;;
	esac

	local arch version cmd
	arch=$(uname -m)
	case "$arch" in
	x86_64 | aarch64) ;;
	*) die "there is no agent for $arch" ;;
	esac
	version=$(systemctl --version | awk 'NR == 1 { print int($2) }')
	[ "$version" -ge 247 ] || die "this needs systemd 247 or newer, not $version"
	for cmd in curl install mktemp; do
		command -v "$cmd" >/dev/null || die "this needs $cmd"
	done

	cat <<TEXT
This installs the foxcompute agent on this machine and binds it to a hub:

  Machine:  $name
  Hub:      $hub

- A service starts at every boot and reports the machine's hardware, load, disks
  and busiest services to the hub every 15 seconds.
- The people and the AI agents that use the hub see all of that.
- The token of FoxDen's machines is stored here, readable by root.
- If you allow it in the next step, AI agents run their work on this machine.

TEXT
	confirm "Are you sure you want to bind $name to $hub?" || die "nothing was changed"

	local claimable=false ssh="" default
	default="root@$(hostname -f 2>/dev/null || echo "$name")"
	echo
	if confirm "Let AI agents run work here, as root over SSH? (No: it is only listed)"; then
		claimable=true
	fi
	ask ssh "Address agents would ssh to [$default]: "
	ssh=${ssh:-$default}
	# It goes into JSON, and into the commands agents run
	[[ $ssh =~ ^[A-Za-z0-9_][A-Za-z0-9@._:-]*$ ]] || die "that is not an address for ssh"

	local token
	IFS= read -r -s -p "Agent token (sops -d nix/secrets/foxcompute-agent.yaml): " token <&3 2>&3 ||
		die "no answer; nothing was changed"
	echo
	[[ $token =~ ^[[:graph:]]+$ ]] || die "that is not a token"

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	# Tells whether the token is right, and whether there is a machine of that name.
	# The token goes in on standard input, as everyone can see arguments
	local status
	status=$(printf 'Authorization: Bearer %s\n' "$token" |
		curl -sS -o /dev/null -w '%{http_code}' --max-time 60 -G -H @- \
			--data-urlencode "node=$name" "$hub/agent/orders") || die "can't reach $hub"
	case "$status" in
	409) ;; # not known yet
	200)
		confirm "The hub already has a machine called $name. Is that this one?" ||
			die "change the hostname first; nothing was changed"
		;;
	401) die "the hub doesn't take that token; nothing was changed" ;;
	*) die "the hub answered $status; nothing was changed" ;;
	esac
	curl -fsSL --retry 3 -o "$tmp/agent" "$hub/agent/download/$arch" || die "can't download the agent"

	# What the machine keeps for itself: a quarter, up to what our NixOS hosts keep
	local threads memory
	threads=$(($(nproc --all) / 4))
	memory=$(awk '/^MemTotal:/ { print int($2 / 1048576 / 4) }' /proc/meminfo)
	threads=$((threads > 2 ? 2 : threads))
	memory=$((memory > 8 ? 8 : memory))

	install -m 755 "$tmp/agent" /usr/local/bin/foxcompute-agent
	install -d -m 700 /etc/foxcompute
	(umask 077 && printf '%s\n' "$token" >/etc/foxcompute/token)
	chmod 600 /etc/foxcompute/token
	cat >/etc/foxcompute/meta.json <<JSON
{
  "description": "",
  "ssh": "$ssh",
  "tags": [],
  "claimable": $claimable,
  "priority": 1,
  "reserve_threads": $threads,
  "reserve_memory_gb": $memory
}
JSON

	local args="" ids nvidia
	for ids in /usr/share/misc/pci.ids /usr/share/hwdata/pci.ids; do
		if [ -e "$ids" ]; then
			args+=" -pci-ids $ids"
			break
		fi
	done
	nvidia=$(command -v nvidia-smi || true)
	[ -z "$nvidia" ] || args+=" -nvidia-smi $nvidia"

	# The same limits as in nix/modules/nixos/services/foxcompute.nix
	cat >"$unit" <<UNIT
[Unit]
Description=Reports this machine to foxcompute
Wants=network-online.target
After=network-online.target
[Service]
# Only root can read the memory modules' table
ExecStartPre=-+/usr/bin/install -m 0444 /sys/firmware/dmi/tables/DMI /run/foxcompute-agent/dmi
ExecStart=/usr/local/bin/foxcompute-agent -hub $hub -token-file /run/credentials/foxcompute-agent.service/token -meta /run/credentials/foxcompute-agent.service/meta -dmi /run/foxcompute-agent/dmi$args
LoadCredential=token:/etc/foxcompute/token
LoadCredential=meta:/etc/foxcompute/meta.json
RuntimeDirectory=foxcompute-agent
Restart=always
RestartSec=5
DynamicUser=yes
CapabilityBoundingSet=
LockPersonality=yes
NoNewPrivileges=yes
ProtectClock=yes
ProtectControlGroups=yes
ProtectHome=read-only
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
SystemCallArchitectures=native
MemoryMax=256M
Nice=5
[Install]
WantedBy=multi-user.target
UNIT
@LIMITS@
	systemctl daemon-reload
	systemctl enable foxcompute-agent.service
	systemctl restart foxcompute-agent.service
	sleep 5
	systemctl is-active --quiet foxcompute-agent.service ||
		die "the agent doesn't stay up: journalctl -u foxcompute-agent"

	echo
	echo "Done: $name reports to $hub"
	echo "Its description and what it keeps for itself are in /etc/foxcompute/meta.json"
	echo "(then: systemctl restart foxcompute-agent). Logs: journalctl -u foxcompute-agent"
	if [ "$claimable" = true ]; then
		echo "Agents log in as $ssh: make sure that their SSH key can."
	fi
}

main "$@"
