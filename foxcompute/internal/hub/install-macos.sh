#!/bin/bash
# Installs the foxcompute agent on a Mac with Apple silicon, and has it report to the hub
# this script came from. install.sh runs it there, so the command is the same as on Linux:
#   curl -fsSL HUB/agent/install.sh | FOXCOMPUTE_TOKEN=... sudo --preserve-env=FOXCOMPUTE_TOKEN bash
#   curl -fsSL HUB/agent/install.sh | sudo bash                         (updates it, and asks nothing)
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --reconfigure     (asks again)
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --uninstall
# The machine is only listed: foxcompute-logins needs systemd, so there are no claims on it.
# macOS has bash 3.2, so nothing newer can be used here.
set -euo pipefail
umask 022
hub=@HUB@

label=network.foxden.foxcompute-agent
plist=/Library/LaunchDaemons/$label.plist
config=/etc/foxcompute
program=/usr/local/bin/foxcompute-agent
log=/var/log/foxcompute-agent.log
# There is no DynamicUser here. This one has no rights, and needs none
user=nobody

die() {
	echo "foxcompute: $*" >&2
	exit 1
}

# Standard input is a script, so questions go to the terminal
confirm() { # PROMPT
	local answer
	IFS= read -r -p "$1 [y/N] " answer <&3 2>&3 || die "no answer; nothing was changed"
	[[ $answer =~ ^([yY]|[yY][eE][sS])$ ]]
}

# Sets name and token to those from before. Only if they were for this hub: no other may
# get the token
previous_answers() {
	[ -s "$config/token" ] && [ -s "$config/name" ] || return 1
	grep -qsF "<string>$hub</string>" "$plist" || return 1
	token=$(cat "$config/token")
	name=$(cat "$config/name")
}

# Where others reach this machine, for the list
address() {
	local interface
	interface=$(route -n get default 2>/dev/null | awk '$1 == "interface:" { print $2 }' || true)
	ipconfig getifaddr "${interface:-en0}" 2>/dev/null || echo "$name.local"
}

# What the hub says to the token, as an HTTP status: 409 until the machine has reported.
# The token goes in on standard input, as everyone can see arguments
status() {
	printf 'Authorization: Bearer %s\n' "$token" |
		curl -sS -o /dev/null -w '%{http_code}' --max-time 60 -G -H @- \
			--data-urlencode "node=$name" "$hub/agent/orders"
}

stop() {
	launchctl bootout "system/$label" 2>/dev/null || true
	# It returns before the agent is gone, and starting it fails until then
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		launchctl print "system/$label" >/dev/null 2>&1 || return 0
		sleep 1
	done
	die "the agent that runs here doesn't stop"
}

uninstall() {
	confirm "Remove the foxcompute agent from this Mac?" || die "nothing was changed"
	stop
	rm -f "$plist" "$program" "$log"
	rm -rf "$config"
	echo "Removed. The hub forgets this Mac after 30 days, or when it is deleted on the admin page."
}

# Everything is in functions, so that half a download does nothing
main() {
	[ "$(uname -s)" = Darwin ] || die "this is for macOS: use $hub/agent/install.sh"
	[ "$(id -u)" = 0 ] || die "this has to run as root: curl -fsSL $hub/agent/install.sh | sudo bash"
	[ "$(uname -m)" = arm64 ] || die "this needs a Mac with Apple silicon"

	local update=false code
	name="" token=""
	case "${1-}" in
	"") if previous_answers; then update=true; fi ;;
	--reconfigure | --uninstall) ;;
	*) die "unknown argument for a Mac: $1" ;;
	esac
	$update || { exec 3<>/dev/tty; } 2>/dev/null || die "this asks before it does anything, so it needs a terminal"
	if [ "${1-}" = --uninstall ]; then
		uninstall
		return
	fi

	if $update; then
		token=${FOXCOMPUTE_TOKEN:-$token}
		echo "Updating the foxcompute agent on $name. To be asked again, run this with --reconfigure."
	else
		# Kept, as macOS may change the host name by itself, and the token is for one name
		name=$(scutil --get LocalHostName 2>/dev/null || hostname -s)
		cat <<TEXT
This installs the foxcompute agent on this Mac and binds it to a hub:

  Machine:  $name
  Hub:      $hub

- A service starts at every boot and reports the machine's hardware, load, disks
  and busiest programs to the hub every 15 seconds.
- The people and the AI agents that use the hub see all of that.
- The token it reports with is stored here, readable by root and the service.
- AI agents can't run work here: the Mac is only listed.

While the Mac sleeps, it is shown as offline.

TEXT
		confirm "Are you sure you want to bind $name to $hub?" || die "nothing was changed"
		token=${FOXCOMPUTE_TOKEN-}
		if [ -z "$token" ]; then
			IFS= read -r -s -p "Token (from the hub's admin page): " token <&3 2>&3 ||
				die "no answer; nothing was changed"
			echo
		fi
	fi
	[[ $name =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || die "that is not a host name: $name"
	[[ $token =~ ^[[:graph:]]+$ ]] || die "that is not a token"

	code=$(status) || die "can't reach $hub"
	case "$code" in
	409) ;; # not known yet
	200)
		$update || [ -s "$config/token" ] || confirm "The hub already has a machine called $name. Is that this one?" ||
			die "change the name first (System Settings, General, Sharing); nothing was changed"
		;;
	401) die "the hub doesn't take that token; nothing was changed" ;;
	403) die "the hub doesn't take that token for $name: it belongs to another machine, or another $name is online. Nothing was changed" ;;
	*) die "the hub answered $code; nothing was changed" ;;
	esac

	mkdir -p /usr/local/bin "$config"
	curl -fsSL --retry 3 -o "$program.new" "$hub/agent/download/foxcompute-agent/macos-aarch64" || die "can't download the agent"
	chmod 755 "$program.new"
	"$program.new" -help >/dev/null 2>&1 || {
		rm -f "$program.new"
		die "the agent doesn't run here"
	}

	(umask 077 && printf '%s\n' "$token" >"$config/token")
	chown "$user" "$config/token"
	chmod 400 "$config/token"
	printf '%s\n' "$name" >"$config/name"
	cat >"$config/meta.json" <<JSON
{
  "ssh": "$(address)",
  "claimable": false,
  "priority": 1
}
JSON
	touch "$log"
	chown "$user" "$log"

	stop
	mv -f "$program.new" "$program"
	cat >"$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$label</string>
	<key>ProgramArguments</key>
	<array>
		<string>$program</string>
		<string>-hub</string>
		<string>$hub</string>
		<string>-hostname</string>
		<string>$name</string>
		<string>-token-file</string>
		<string>$config/token</string>
		<string>-meta</string>
		<string>$config/meta.json</string>
		<string>-disks</string>
		<string>/</string>
	</array>
	<key>UserName</key>
	<string>$user</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>Nice</key>
	<integer>5</integer>
	<key>StandardErrorPath</key>
	<string>$log</string>
</dict>
</plist>
PLIST
	launchctl enable "system/$label"
	launchctl bootstrap system "$plist" || die "launchd doesn't take the service"

	code=""
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		sleep 3
		if launchctl print "system/$label" 2>/dev/null | grep -q 'state = running'; then
			code=$(status) || code=""
			[ "$code" != 200 ] || break
		fi
	done
	[ "$code" = 200 ] || die "the agent doesn't report. Its log is $log"
	echo
	echo "Done: $name reports to $hub"
	echo "Its description is set on the hub's admin page. Log: $log"
}

main "$@"
