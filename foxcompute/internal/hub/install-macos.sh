#!/bin/bash
# Installs the foxcompute agent on a Mac with Apple silicon, and has it report to the hub
# this script came from. install.sh runs it there, so the command is the same as on Linux:
#   curl -fsSL HUB/agent/install.sh | FOXCOMPUTE_TOKEN=... sudo --preserve-env=FOXCOMPUTE_TOKEN bash
#   curl -fsSL HUB/agent/install.sh | sudo bash                         (updates it, and asks nothing)
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --reconfigure     (asks again)
#   curl -fsSL HUB/agent/install.sh | sudo bash -s -- --uninstall
# If agents may work there, it also makes the users for claims, and has foxcompute-logins make their logins
# (internal/logins/launchd.go).
# macOS has bash 3.2, so nothing newer can be used here.
set -euo pipefail
umask 022
hub=@HUB@

label=network.foxden.foxcompute-agent
plist=/Library/LaunchDaemons/$label.plist
config=/etc/foxcompute
program=/usr/local/bin/foxcompute-agent
log=/var/log/foxcompute-agent.log

# For claims. Not in /var, a symlink that some build tools trip over
count=8
port=2300
ports=$((port + 1))-$((port + count))
dir=/opt/foxcompute
first_uid=60800 # the agent's user; login N has this plus N
logins_label=network.foxden.foxcompute-logins
logins_plist=/Library/LaunchDaemons/$logins_label.plist
logins_program=/usr/local/bin/foxcompute-logins
logins_log=/var/log/foxcompute-logins.log
sshd_deny=/etc/ssh/sshd_config.d/010-foxcompute-claims.conf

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
	claimable=false # versions before there were claims on Macs didn't ask
	if grep -qs '^  "claimable": true,$' "$config/meta.json"; then claimable=true; fi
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

stop() { # LABEL
	launchctl bootout "system/$1" 2>/dev/null || true
	# It returns before the service is gone, and starting it fails until then
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		launchctl print "system/$1" >/dev/null 2>&1 || return 0
		sleep 1
	done
	die "$1 runs here and doesn't stop"
}

runs() { # LABEL
	case "$(launchctl print "system/$1" 2>/dev/null)" in
	*"state = running"*) ;;
	*) return 1 ;;
	esac
}

start() { # LABEL PLIST
	plutil -lint -s "$2" || die "$2 is broken"
	launchctl enable "system/$1"
	launchctl bootstrap system "$2" || die "launchd doesn't take $1"
}

download() { # PROGRAM TARGET
	curl -fsSL --retry 3 -o "$2.new" "$hub/agent/download/$1/macos-aarch64" || die "can't download $1"
	chmod 755 "$2.new"
	"$2.new" -help >/dev/null 2>&1 || {
		rm -f "$2.new"
		die "$1 doesn't run here"
	}
}

# What a person allows a program holds for its next versions, too, if they have the same name in their signature.
# As it goes by the path, too, no other program gets it by that name
sign() { # FILE NAME
	codesign --force --sign - --identifier "$2" --requirements "=designated => identifier \"$2\"" "$1" 2>/dev/null ||
		die "can't sign $1"
}

# Nothing if there is no such user
user_id() { dscl . -read "/Users/$1" UniqueID 2>/dev/null | awk '{ print $2 }' || true; }

# A hidden user with a group of its own of the same number. Not in staff, as homes are open to
# that. It has no password
make_user() { # NAME UID HOME SHELL
	local uid
	uid=$(user_id "$1")
	if [ -z "$uid" ]; then
		[ -z "$(dscl . -search /Users UniqueID "$2")" ] || die "another user has the UID $2"
		[ -z "$(dscl . -search /Groups PrimaryGroupID "$2")" ] || die "another group has the GID $2"
		dscl . -create "/Groups/$1"
		dscl . -create "/Groups/$1" Password '*'
		dscl . -create "/Groups/$1" PrimaryGroupID "$2"
		dscl . -create "/Users/$1"
		dscl . -create "/Users/$1" Password '*'
		dscl . -create "/Users/$1" IsHidden 1
		dscl . -create "/Users/$1" RealName "$1"
		dscl . -create "/Users/$1" PrimaryGroupID "$2"
		dscl . -create "/Users/$1" UniqueID "$2"
		uid=$2
	fi
	[ "$uid" = "$2" ] || die "the user $1 has the UID $uid, not $2"
	dscl . -create "/Users/$1" NFSHomeDirectory "$3"
	dscl . -create "/Users/$1" UserShell "$4"
}

# Ends all that a user runs, and deletes it
remove_user() { # NAME
	local uid
	uid=$(user_id "$1")
	if [ -n "$uid" ]; then
		[ "$uid" -ge 60000 ] || die "the user $1 has the UID $uid, so it isn't foxcompute's"
		launchctl bootout "user/$uid" 2>/dev/null || true
		for _ in 1 2 3 4 5 6 7 8 9 10; do
			pkill -9 -U "$uid" || break
			sleep 0.5
		done
		dscl . -delete "/Users/$1" || die "can't delete the user $1"
	fi
	dscl . -delete "/Groups/$1" 2>/dev/null || true
}

# What cron runs for a user would go on after its claim
deny_cron() { # NAME
	local file
	for file in /private/var/at/cron.deny /private/var/at/at.deny; do
		grep -qsxF "$1" "$file" || echo "$1" >>"$file" || die "can't write to $file"
	done
}

allow_cron() { # NAME
	local file
	for file in /private/var/at/cron.deny /private/var/at/at.deny; do
		[ ! -e "$file" ] || sed -i '' "/^$1\$/d" "$file"
	done
}

make_dir() { # DIR
	mkdir -p /opt "$1"
	[ "$(stat -f %u /opt)" = 0 ] || die "/opt doesn't belong to root, so claims wouldn't be safe there"
	chown root:wheel "$1"
	chmod 755 "$1"
	touch "$1/.metadata_never_index" # for Spotlight
	tmutil addexclusion "$1" 2>/dev/null || true
}

delete_dir() { # DIR
	# Never into what may be mounted there (-x). macOS protects homes for a while after their users are gone
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		rm -rfx "$1" 2>/dev/null || true
		[ -e "$1" ] || return 0
		sleep 2
	done
	echo "Note: macOS still protects parts of $1. What claims had is gone, so it does no harm; delete it later"
}

# What can fail for reasons outside of this Mac comes before anything is stopped
prepare_logins() {
	# An agent could put a key into its home, and log in outside of its claim
	grep -qsi '^ *Include  *"*/etc/ssh/sshd_config\.d/' /etc/ssh/sshd_config ||
		die "/etc/ssh/sshd_config doesn't include /etc/ssh/sshd_config.d, which has to keep claims out"
	download foxcompute-logins "$logins_program"
	sign "$logins_program.new" "$logins_label"
}

# Shows the person at this Mac where to allow it, and waits until it is
allow() { # PROGRAM DIR
	local person
	sleep 2 # it says so soon after its start
	[ -e "$2/blocked" ] || return 0
	cat <<TEXT

macOS protects the homes of its users, even from root, so $1 can only
make and delete those of claims with Full Disk Access. It could then read everything on
this Mac; claims can't. To allow it, in System Settings, Privacy & Security, Full Disk Access:

  switch on $(basename "$1"). If it isn't in the list, press +, then Cmd-Shift-G, and enter
  $1

TEXT
	person=$(stat -f %Su /dev/console)
	[ "$person" = root ] ||
		sudo -u "$person" open "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles" 2>/dev/null || true
	echo "Waiting for that, for up to 5 minutes ..."
	for _ in $(seq 150); do
		[ -e "$2/blocked" ] || return 0
		sleep 2
	done
	return 1
}

set_up_logins() {
	local slot
	make_dir "$dir"
	for slot in $(seq "$count"); do
		make_user "foxcompute-$slot" $((first_uid + slot)) "$dir/homes/$slot" /bin/zsh
		deny_cron "foxcompute-$slot"
	done
	mkdir -p /etc/ssh/sshd_config.d
	echo "DenyUsers foxcompute-*" >"$sshd_deny"

	stop "$logins_label" # the logins there are stay
	mv -f "$logins_program.new" "$logins_program"
	cat >"$logins_plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$logins_label</string>
	<key>ProgramArguments</key>
	<array>
		<string>$logins_program</string>
		<string>-slots</string>
		<string>$count</string>
		<string>-port</string>
		<string>$port</string>
		<string>-dir</string>
		<string>$dir</string>
		<string>-run-dir</string>
		<string>$dir/run</string>
		<string>-orders</string>
		<string>$dir/agent/orders.json</string>
		<string>-sshd</string>
		<string>/usr/sbin/sshd</string>
		<string>-path</string>
		<string>/opt/homebrew/bin:/usr/local/bin:/usr/local/go/bin:/nix/var/nix/profiles/default/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardErrorPath</key>
	<string>$logins_log</string>
</dict>
</plist>
PLIST
	start "$logins_label" "$logins_plist"
}

remove_logins() {
	stop "$logins_label"
	local slot
	# It knows best what claims leave, such as mounted disk images
	if [ -x "$logins_program" ] && [ -e "$dir" ]; then
		"$logins_program" -end-all -slots "$count" -port "$port" -dir "$dir" -run-dir "$dir/run" ||
			die "the claims' files can't be deleted, see above. Run this again once that is solved"
	fi
	for slot in $(seq "$count"); do
		remove_user "foxcompute-$slot"
		allow_cron "foxcompute-$slot"
	done
	rm -f "$logins_plist" "$logins_program" "$logins_log" "$sshd_deny"
	delete_dir "$dir"
}

# What claims could get at that they shouldn't, and what they will miss
hints() {
	local home
	for home in /Users/*; do
		case "$home" in /Users/Shared | /Users/Guest) continue ;; esac
		if [ -n "$(find "$home" -maxdepth 0 -perm +007 2>/dev/null)" ]; then
			echo "Note: claims can look into $home. To change that: chmod o-rwx $home"
		fi
	done
	mount | sed -n 's/^.* on \(.*\) (.*noowners.*$/Note: claims can read and write \1, as it ignores who owns its files/p'
	find /Applications -maxdepth 4 ! -type l -perm -0002 2>/dev/null | cut -d / -f 1-3 | sort -u | while IFS= read -r app; do
		echo "Note: claims can change $app, which runs as you when you open it. To change that: sudo chmod -R o-w \"$app\""
	done
	if [ ! -d /Applications/Xcode.app ]; then
		echo "Note: there is no Xcode here, so claims can't build apps."
	elif ! /usr/bin/xcodebuild -checkFirstLaunchStatus >/dev/null 2>&1; then
		echo "Note: Xcode isn't set up yet, which claims can't do: sudo xcodebuild -license accept && sudo xcodebuild -runFirstLaunch"
	fi
}

uninstall() {
	confirm "Remove the foxcompute agent from this Mac, and end all claims on it?" || die "nothing was changed"
	stop "$label"
	remove_logins
	remove_user _foxcompute
	rm -f "$plist" "$program" "$log"
	rm -rf "$config"
	echo "Removed. The hub forgets this Mac after 30 days, or when it is deleted on the admin page."
}

# Everything is in functions, so that half a download does nothing
main() {
	[ "$(uname -s)" = Darwin ] || die "this is for macOS: use $hub/agent/install.sh"
	[ "$(id -u)" = 0 ] || die "this has to run as root: curl -fsSL $hub/agent/install.sh | sudo bash"
	[ "$(uname -m)" = arm64 ] || die "this needs a Mac with Apple silicon"

	local update=false code user args="" old_token=""
	name="" token="" claimable=false
	case "${1-}" in
	"") if previous_answers; then update=true; fi ;;
	--reconfigure) if previous_answers; then old_token=$token; fi ;;
	--uninstall) ;;
	*) die "unknown argument for a Mac: $1" ;;
	esac
	$update || { exec 3<>/dev/tty; } 2>/dev/null || die "this asks before it does anything, so it needs a terminal"
	if [ "${1-}" = --uninstall ]; then
		uninstall
		return
	fi

	if $update; then
		token=${FOXCOMPUTE_TOKEN:-$token}
		echo "Updating the foxcompute agent on $name, with the settings it has:"
		if $claimable; then
			echo "  AI agents may run work here"
		else
			echo "  AI agents may not run work here, it is only listed"
		fi
		echo "To be asked again, run this with --reconfigure."
	else
		# Kept, as macOS may change the host name by itself, and the token is for one name
		local now
		now=$(scutil --get LocalHostName 2>/dev/null || hostname -s)
		if [ -n "$name" ] && [ "$name" != "$now" ]; then
			confirm "This Mac is $name on the hub, but is called $now now. Keep $name there?" || name="" old_token=""
		fi
		name=${name:-$now}
		cat <<TEXT
This installs the foxcompute agent on this Mac and binds it to a hub:

  Machine:  $name
  Hub:      $hub

- A service starts at every boot and reports the machine's hardware, load, disks
  and busiest programs to the hub every 15 seconds.
- The people and the AI agents that use the hub see all of that.
- The token it reports with is stored here, readable by root and the service.

If you allow it in the next step, AI agents run their work on this Mac, too, with
its Xcode. Each gets a user that isn't an admin, for as long as it needs it. For that, this

- adds the hidden users foxcompute-1 to foxcompute-$count, which Remote Login refuses,
- runs a service as root that starts an SSH server for each on the ports $ports,
  and keeps the Mac awake while there are claims and it is plugged in,
- keeps their files in disk images in $dir, for as long as a claim lasts.

The service needs Full Disk Access, which you give it in System Settings at the end.

macOS can't keep them apart as well as Linux: they can read whatever is open to all
users, reach what listens on localhost and in your network, and use all of the CPU,
though behind your own programs.

While the Mac sleeps, it is shown as offline.

TEXT
		confirm "Are you sure you want to bind $name to $hub?" || die "nothing was changed"
		claimable=false
		if confirm "Let AI agents run work here? (No: it is only listed)"; then claimable=true; fi
		token=${FOXCOMPUTE_TOKEN-}
		if [ -z "$token" ]; then
			IFS= read -r -s -p "Token (from the hub's admin page$([ -z "$old_token" ] || echo "; empty keeps the one it has")): " token <&3 2>&3 ||
				die "no answer; nothing was changed"
			echo
			token=${token:-$old_token}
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
	download foxcompute-agent "$program"

	local logins=0
	if $claimable; then
		prepare_logins
		set_up_logins
		logins=$count
		# What it writes makes logins, so nothing else may run as this user
		user=_foxcompute
		make_user "$user" "$first_uid" /var/empty /usr/bin/false
		mkdir -p "$dir/agent"
		chown "$user" "$dir/agent"
		chmod 700 "$dir/agent"
		local arg
		for arg in -orders "$dir/agent/orders.json" -logins "$dir/run/status.json" -claim-uids "$first_uid"; do
			args="$args
		<string>$arg</string>"
		done
	else
		remove_logins
		remove_user _foxcompute
		user=nobody # it has no rights, and needs none
	fi

	(umask 077 && printf '%s\n' "$token" >"$config/token")
	chown "$user" "$config/token"
	chmod 400 "$config/token"
	printf '%s\n' "$name" >"$config/name"
	cat >"$config/meta.json" <<JSON
{
  "ssh": "$(address)",
  "claimable": $claimable,
  "logins": $logins,
  "login_port": $port
}
JSON
	touch "$log"
	chown "$user" "$log"

	stop "$label"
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
		<string>/</string>$args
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
	start "$label" "$plist"

	code=""
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		sleep 3
		if runs "$label"; then
			code=$(status) || code=""
			[ "$code" != 200 ] || break
		fi
	done
	[ "$code" = 200 ] || die "the agent doesn't report. Its log is $log"
	echo
	echo "Done: $name reports to $hub"
	echo "What it keeps for itself and its description are set on the hub's admin page. Log: $log"
	if $claimable; then
		runs "$logins_label" || die "foxcompute-logins doesn't stay up. Its log is $logins_log"
		if allow "$logins_program" "$dir/run"; then
			echo "Agents log in at $(address), ports $ports. Log: $logins_log"
		else
			echo "Not allowed yet, so this Mac is only listed. That changes by itself once it is"
		fi
		hints
	fi
}

main "$@"
