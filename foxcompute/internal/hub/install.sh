#!/bin/bash
# Installs the foxcompute agent on a machine that doesn't run NixOS, and has it
# report to the hub this script came from (foxcompute/ in FoxDen/core). If agents may
# work there, it also installs Nix, and what nix/modules/nixos/services/foxcompute-logins.nix
# sets up on our NixOS hosts, so that claims get logins of their own:
#   curl -fsSL HUB/agent/install.sh | sudo bash
# Run again, it updates everything, and asks nothing: the answers from before still count.
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --reconfigure    (asks again)
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --uninstall
# With a new token from the hub's admin page, which then only works for this machine:
#   curl -fsSL HUB/agent/install.sh | FOXCOMPUTE_TOKEN=... sudo --preserve-env=FOXCOMPUTE_TOKEN bash
# Without questions, for scripts that run at the first boot; agents may work there. The
# token is in $FOXCOMPUTE_TOKEN, or already in /etc/foxcompute/token:
#   curl -fsSL HUB/agent/install.sh | FOXCOMPUTE_TOKEN=... bash -s -- --unattended [ADDRESS]
set -euo pipefail
umask 022
hub=@HUB@
nix_installer=@NIX_INSTALLER@
nixpkgs=@NIXPKGS@

# As in foxcompute-logins.nix
count=16
port=2300
ports=$((port + 1))-$((port + count))
dir=/nix/foxcompute
first_uid=60800
first_subuid=1900000000 # above what systemd and useradd hand out

units=/etc/systemd/system
profile=/nix/var/nix/profiles/foxcompute
share=/usr/local/share/foxcompute
nixpkgs_root=/nix/var/nix/gcroots/foxcompute-nixpkgs
deny="DenyUsers foxcompute-*"
pasta_profile=/etc/apparmor.d/usr.bin.pasta
pasta_rule="/run/foxcompute-claim-*/** rw,"
pasta_include="  include if exists <local/usr.bin.pasta>"
unattended=false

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

# A setting in the meta.json that this wrote, and people may have edited
setting() { # NAME
	sed -nE 's/^[[:space:]]*"'"$1"'"[[:space:]]*:[[:space:]]*"?([^",]*[^",[:space:]])"?[[:space:]]*,?[[:space:]]*$/\1/p' /etc/foxcompute/meta.json
}

change_setting() { # NAME VALUE
	sed -i -E 's#^([[:space:]]*"'"$1"'"[[:space:]]*:[[:space:]]*)("[^"]*"|[^",[:space:]]+)#\1'"$2"'#' /etc/foxcompute/meta.json
}

# Sets ssh, claimable and token to what was answered before. Only if it was for this hub:
# no other may get the token
previous_answers() {
	[ -s /etc/foxcompute/token ] && [ -e /etc/foxcompute/meta.json ] || return 1
	grep -qsF -- " -hub $hub " "$units/foxcompute-agent.service" || return 1
	ssh=$(setting ssh)
	claimable=$(setting claimable)
	token=$(cat /etc/foxcompute/token)
	[ -n "$ssh" ] && [[ $claimable =~ ^(true|false)$ ]] && [[ $(setting logins) =~ ^[0-9]+$ ]]
}

has() { command -v "$1" >/dev/null; }

# Where others reach this machine: its full host name, or else the address it uses for the
# internet, as a name without a domain is one that only it knows
default_address() {
	local fqdn address=""
	fqdn=$(hostname -f 2>/dev/null || true)
	case "$fqdn" in
	*.local | *.localdomain | *.localhost) ;;
	*.*)
		echo "$fqdn"
		return
		;;
	esac
	if has ip; then
		address=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -nE 's/.* src ([0-9.]+).*/\1/p' || true)
	fi
	echo "${address:-${fqdn:-$(uname -n)}}"
}

reload_sshd() { systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || true; }

uninstall() {
	confirm "Remove the foxcompute agent from $name, and end all claims on it?" || die "nothing was changed"
	systemctl disable --now foxcompute-agent.service foxcompute-logins.service 2>/dev/null || true
	systemctl stop 'foxcompute-claim-*.service' || true
	rm -f "$units"/foxcompute-{agent,logins}.service "$units/foxcompute.slice" \
		/usr/local/bin/foxcompute-{agent,logins,run}
	systemctl daemon-reload
	rm -rf "$dir" /run/foxcompute-logins

	local slot
	for slot in $(seq "$count"); do
		if id "foxcompute-$slot" >/dev/null 2>&1; then
			userdel "foxcompute-$slot" || true
		fi
	done
	groupdel foxcompute-claims 2>/dev/null || true
	sed -i '/^foxcompute-[0-9]*:/d' /etc/subuid /etc/subgid 2>/dev/null || true
	rm -f /etc/ssh/sshd_config.d/10-foxcompute-claims.conf
	[ ! -e /etc/ssh/sshd_config ] || sed -i "/^$deny\$/d" /etc/ssh/sshd_config
	reload_sshd
	if has ufw; then
		ufw delete allow "${ports/-/:}/tcp" >/dev/null 2>&1 || true
	fi
	if has firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
		firewall-cmd -q --permanent --remove-port="$ports/tcp" || true
		firewall-cmd -q --reload || true
	fi

	if grep -qsF "$pasta_rule" /etc/apparmor.d/local/usr.bin.pasta; then
		sed -i '\|^/run/foxcompute-claim-|d' /etc/apparmor.d/local/usr.bin.pasta
		sed -i "\|^$pasta_include\$|d" "$pasta_profile"
		apparmor_parser -r "$pasta_profile" || true
	fi
	if [ "$(readlink /etc/nix/registry.json)" = "$share/registry.json" ]; then
		rm -f /etc/nix/registry.json
	fi
	rm -f "$profile" "$profile"-*-link "$nixpkgs_root"
	rm -rf /etc/foxcompute "$share"
	echo "Removed. The hub forgets $name after 30 days, or when it is deleted on the admin page."
	[ ! -d /nix/store ] || echo "Nix is still installed; its manual says how to remove it."
}

download() { # PROGRAM
	curl -fsSL --retry 3 -o "$tmp/$1" "$hub/agent/download/$1/$arch" || die "can't download $1"
	# Not in place, as it may be running
	install -m 755 "$tmp/$1" "/usr/local/bin/$1.new"
	mv -f "/usr/local/bin/$1.new" "/usr/local/bin/$1"
}

install_nix() {
	export PATH=$PATH:/nix/var/nix/profiles/default/bin
	if ! has nix; then
		echo "Installing Nix ..."
		curl -fsSL --retry 3 -o "$tmp/nix-install" "$nix_installer" || die "can't download Nix"
		sh "$tmp/nix-install" --daemon --yes --no-channel-add </dev/null || die "Nix could not be installed"
	fi
	if ! grep -qs '^extra-experimental-features = nix-command flakes$' /etc/nix/nix.conf; then
		echo 'extra-experimental-features = nix-command flakes' >>/etc/nix/nix.conf
		systemctl restart nix-daemon.service
	fi
	systemctl start nix-daemon.socket
	[ -S /nix/var/nix/daemon-socket/socket ] ||
		die "the Nix here has no daemon, which claims need: remove it, or install it for multiple users"

	# What our own hosts have, kept here so that not every claim has to fetch it
	echo "Fetching nixpkgs and the SSH server for claims ..."
	nix flake prefetch --out-link "$nixpkgs_root" "$nixpkgs" || die "can't fetch nixpkgs"
	local source
	source=$(readlink -f "$nixpkgs_root")
	nix build --profile "$profile" "path:$source#openssh^out" || die "can't fetch OpenSSH"
	install -d "$share"
	cat >"$share/registry.json" <<JSON
{
  "version": 2,
  "flakes": [
    {
      "from": { "type": "indirect", "id": "nixpkgs" },
      "to": { "type": "path", "path": "$source" }
    }
  ]
}
JSON
	[ -e /etc/nix/registry.json ] || ln -sfn "$share/registry.json" /etc/nix/registry.json
}

make_users() {
	getent group foxcompute-claims >/dev/null || groupadd --system foxcompute-claims
	local slot user file start
	for slot in $(seq "$count"); do
		user=foxcompute-$slot
		if ! id "$user" >/dev/null 2>&1; then
			useradd --system --key SYS_UID_MAX=$((first_uid + count)) --uid $((first_uid + slot)) --user-group --groups foxcompute-claims \
				--home-dir "$dir/$slot/home" --no-create-home --shell /bin/bash "$user" ||
				die "can't make the user $user"
		fi
		# For rootless containers
		start=$((first_subuid + slot * 65536))
		for file in /etc/subuid /etc/subgid; do
			grep -qs "^$user:" "$file" || echo "$user:$start:65536" >>"$file"
		done
	done

	# An agent could put a key into its home, and log in outside of its unit
	if [ -d /etc/ssh/sshd_config.d ] && grep -qsi '^ *Include  *"*/etc/ssh/sshd_config\.d/' /etc/ssh/sshd_config; then
		echo "$deny" >/etc/ssh/sshd_config.d/10-foxcompute-claims.conf
	elif [ -e /etc/ssh/sshd_config ] && ! grep -qxF "$deny" /etc/ssh/sshd_config; then
		sed -i "1i $deny" /etc/ssh/sshd_config # not at the end, which may be in a Match
	fi
	reload_sshd
}

# Where Nix was installed before, only a group may use its daemon: Debian's and Ubuntu's own
# package has nix-users for that
let_into_nix() {
	local sockets=/nix/var/nix/daemon-socket group="" slot
	if [ -z "$(find "$sockets" -maxdepth 0 -perm -o=x)" ]; then
		group=$(stat -c %G "$sockets")
		case "$group" in
		root | UNKNOWN) die "only root may use the Nix here: look at the permissions of $sockets" ;;
		esac
		for slot in $(seq "$count"); do
			usermod --append --groups "$group" "foxcompute-$slot" || die "can't add foxcompute-$slot to $group"
		done
	fi
	# As a claim does it: there is also allowed-users in nix.conf
	runuser -u foxcompute-1 -- env HOME=/nonexistent NIX_REMOTE=daemon nix store info >/dev/null ||
		die "the users of claims can't use the Nix here: look at allowed-users in /etc/nix/nix.conf"
}

# Ubuntu lets pasta, the network of rootless podman, only into /run/user, and the logins
# have their runtime directory elsewhere
allow_pasta() {
	[ -e "$pasta_profile" ] || return 0
	local file=/etc/apparmor.d/local/usr.bin.pasta
	if ! grep -qsF "$pasta_rule" "$file"; then
		install -d /etc/apparmor.d/local
		echo "$pasta_rule" >>"$file"
	fi
	# Its profile doesn't have the line that others have for local rules
	grep -q 'local/usr\.bin\.pasta' "$pasta_profile" || sed -i "s|^}\$|$pasta_include\n}|" "$pasta_profile"
	apparmor_parser -r "$pasta_profile" || echo "foxcompute: podman may have no network in claims" >&2
}

open_ports() {
	if has ufw && LC_ALL=C ufw status | grep -q '^Status: active'; then
		ufw allow "${ports/-/:}/tcp" comment "foxcompute claims"
	fi
	if has firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
		firewall-cmd -q --permanent --add-port="$ports/tcp"
		firewall-cmd -q --reload
	fi
}

set_up_logins() {
	install_nix
	make_users
	let_into_nix
	open_ports
	allow_pasta
	download foxcompute-logins

	local groups="" group
	for group in render video; do
		if getent group "$group" >/dev/null; then
			groups+=${groups:+,}$group
		fi
	done
	install -d "$dir"

	# These two are the same as in foxcompute-logins.nix
	cat >"$units/foxcompute.slice" <<'UNIT'
[Unit]
Description=Work of agents, behind everything else
[Slice]
CPUWeight=idle
IOWeight=1
UNIT
	cat >"$units/foxcompute-logins.service" <<UNIT
[Unit]
Description=Makes and removes the logins of agents' claims
After=network.target
[Service]
# The logins are units of their own, and stay when this restarts
Environment=PATH=$profile/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ExecStart=/usr/local/bin/foxcompute-logins -slots $count -port $port -dir $dir -sshd $profile/bin/sshd -gpu-groups "$groups" -property "InaccessiblePaths=-/mnt -/media -/srv -/boot -/var/log -/var/backups" -path /usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin:/nix/var/nix/profiles/default/bin
Restart=always
RestartSec=5
# It is root to make other users' files and units
CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_FOWNER
NoNewPrivileges=yes
PrivateDevices=yes
PrivateTmp=yes
ProtectClock=yes
ProtectControlGroups=yes
ProtectHome=yes
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectSystem=strict
ReadWritePaths=$dir /run
RestrictAddressFamilies=AF_INET AF_UNIX
RestrictNamespaces=yes
SystemCallArchitectures=native
[Install]
WantedBy=multi-user.target
UNIT
	systemctl daemon-reload
	systemctl enable foxcompute-logins.service
	systemctl restart foxcompute-logins.service
	sleep 3
	systemctl is-active --quiet foxcompute-logins.service ||
		die "foxcompute-logins doesn't stay up: journalctl -u foxcompute-logins"
}

# Everything is in functions, so that half a download does nothing
main() {
	[ "$(id -u)" = 0 ] || die "this has to run as root: curl -fsSL $hub/agent/install.sh | sudo bash"
	[ ! -e /etc/NIXOS ] || die "this is NixOS: use foxDen.services.foxcompute-agent instead"
	[ -d /run/systemd/system ] || die "this needs systemd"
	export HOME=/root USER=root # cloud-init sets neither, and Nix wants them
	name=$(uname -n)            # what the agent reports as
	local ssh="" claimable=false token="" update=false address=""

	if [ "${1-}" != --reconfigure ] && [ "${1-}" != --uninstall ] && previous_answers; then
		update=true
	else
		ssh="" claimable=false token=""
	fi
	case "${1-}" in
	--unattended)
		unattended=true
		address=${2-}
		;;
	"" | --reconfigure | --uninstall)
		$update || { exec 3<>/dev/tty; } 2>/dev/null || die "this asks before it does anything, so it needs a terminal (or --unattended)"
		;;
	*) die "unknown argument: $1" ;;
	esac
	if [ "${1-}" = --uninstall ]; then
		uninstall
		return
	fi

	local version cmd
	arch=$(uname -m)
	case "$arch" in
	x86_64 | aarch64) ;;
	*) die "there is no agent for $arch" ;;
	esac
	version=$(systemctl --version | awk 'NR == 1 { print int($2) }')
	[ "$version" -ge 247 ] || die "this needs systemd 247 or newer, not $version"
	for cmd in curl install mktemp; do
		has "$cmd" || die "this needs $cmd"
	done

	local default
	default=$(default_address)
	if $update; then
		ssh=${address:-$ssh}
		token=${FOXCOMPUTE_TOKEN:-$token}
		echo "Updating the foxcompute agent on $name, with the settings it has:"
		echo "  Address: $ssh"
		if [ "$claimable" = true ]; then
			echo "  AI agents may run work here"
		else
			echo "  AI agents may not run work here, it is only listed"
		fi
		echo "To be asked again, run this with --reconfigure."
	elif $unattended; then
		claimable=true
		ssh=${address:-$default}
		token=${FOXCOMPUTE_TOKEN-}
		if [ -z "$token" ] && [ -e /etc/foxcompute/token ]; then
			token=$(cat /etc/foxcompute/token)
		fi
	else
		cat <<TEXT
This installs the foxcompute agent on this machine and binds it to a hub:

  Machine:  $name
  Hub:      $hub

- A service starts at every boot and reports the machine's hardware, load, disks
  and busiest services to the hub every 15 seconds.
- The people and the AI agents that use the hub see all of that.
- The token it reports with is stored here, readable by root.

If you allow it in the next step, AI agents run their work on this machine, too.
Each gets a user that isn't root, for as long as it needs it. For that, this

- installs Nix for all users, if it isn't there yet,
- adds the users foxcompute-1 to foxcompute-$count, which the normal SSH server refuses,
- runs a service as root that starts an SSH server for each on the ports $ports,
  and opens these ports in ufw or firewalld, if one is active.

TEXT
		confirm "Are you sure you want to bind $name to $hub?" || die "nothing was changed"
		echo
		if confirm "Let AI agents run work here? (No: it is only listed)"; then
			claimable=true
		fi
		ask ssh "Host name or address agents reach it at [$default]: "
		ssh=${ssh:-$default}
		token=${FOXCOMPUTE_TOKEN-}
		if [ -z "$token" ]; then
			IFS= read -r -s -p "Token (from the hub's admin page): " token <&3 2>&3 ||
				die "no answer; nothing was changed"
			echo
		fi
	fi
	# It goes into JSON, and into the commands agents run
	[[ $ssh =~ ^[A-Za-z0-9][A-Za-z0-9.:-]*$ ]] || die "that is not a host name or address (without a user): $ssh"
	[[ $token =~ ^[[:graph:]]+$ ]] || die "that is not a token"
	if [ "$claimable" = true ]; then
		for cmd in tar xz useradd usermod runuser getent; do
			has "$cmd" || die "this needs $cmd"
		done
	fi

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
		if [ -e /etc/foxcompute/meta.json ]; then
			: # installed here before
		elif $unattended; then
			die "the hub already has a machine called $name; nothing was changed"
		else
			confirm "The hub already has a machine called $name. Is that this one?" ||
				die "change the hostname first; nothing was changed"
		fi
		;;
	401) die "the hub doesn't take that token; nothing was changed$($update && echo " (--reconfigure asks for a new one)")" ;;
	403) die "the hub doesn't take that token for $name: it belongs to another machine, or another $name is online. Nothing was changed" ;;
	*) die "the hub answered $status; nothing was changed" ;;
	esac

	local logins=0
	if [ "$claimable" = true ]; then
		# In a shell of its own, where set -e and die only end that. It must not be
		# part of a condition, which would switch set -e off in it
		set +e
		(
			set -e
			set_up_logins
		)
		status=$?
		set -e
		if [ "$status" = 0 ]; then
			logins=$count
		elif $unattended; then
			# Nobody watches, but the hub can say so
			echo "foxcompute: setting up the logins failed, so the machine is only listed" >&2
		else
			die "setting up the logins failed. Run this again once that is solved, or with --uninstall"
		fi
	fi

	download foxcompute-agent

	# What the machine keeps for itself: a quarter, up to what our NixOS hosts keep
	local threads memory
	threads=$(($(nproc --all) / 4))
	memory=$(awk '/^MemTotal:/ { print int($2 / 1048576 / 4) }' /proc/meminfo)
	threads=$((threads > 2 ? 2 : threads))
	memory=$((memory > 8 ? 8 : memory))

	install -d -m 700 /etc/foxcompute
	(umask 077 && printf '%s\n' "$token" >/etc/foxcompute/token)
	chmod 600 /etc/foxcompute/token
	if $update; then
		# The rest may have been edited
		change_setting ssh "\"$ssh\""
		change_setting logins "$logins"
		change_setting login_port "$port"
	else
		cat >/etc/foxcompute/meta.json <<JSON
{
  "description": "",
  "ssh": "$ssh",
  "tags": [],
  "claimable": $claimable,
  "priority": 1,
  "logins": $logins,
  "login_port": $port,
  "reserve_threads": $threads,
  "reserve_memory_gb": $memory
}
JSON
	fi

	local args="" ids nvidia
	if [ "$logins" -gt 0 ]; then
		args+=" -orders /run/foxcompute-agent/orders.json -logins /run/foxcompute-logins/status.json"
	fi
	for ids in /usr/share/misc/pci.ids /usr/share/hwdata/pci.ids; do
		if [ -e "$ids" ]; then
			args+=" -pci-ids $ids"
			break
		fi
	done
	nvidia=$(command -v nvidia-smi || true)
	[ -z "$nvidia" ] || args+=" -nvidia-smi $nvidia"

	# The same limits as in nix/modules/nixos/services/foxcompute.nix
	cat >"$units/foxcompute-agent.service" <<UNIT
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
	rm -f /usr/local/bin/foxcompute-run # of older versions of this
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
	if [ "$logins" -gt 0 ]; then
		echo "Agents log in at $ssh, ports $ports: a firewall in front of it has to let them."
	fi
}

main "$@"
