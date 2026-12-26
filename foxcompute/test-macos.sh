#!/bin/bash
# Tests the logins of claims on this Mac, as macOS can't run in CI: what logins-test.nix is for Linux.
#   make test-macos    (builds foxcompute-logins, and asks for your password)
# It makes a user called foxcompute-test-1 with the functions of the installer, runs foxcompute-logins
# with orders of its own, logs in, builds something, starts a simulator, ends the claim, and
# looks at what is left. Then it removes all of it. It talks to no hub, and leaves what is installed alone.
# shellcheck disable=SC2016,SC2319
set -uo pipefail
cd "$(dirname "$0")" || exit 1
[ "$(uname -s)" = Darwin ] && [ "$(id -u)" = 0 ] || {
	echo "run this with sudo, on a Mac" >&2
	exit 1
}
built=$PWD/bin/foxcompute-logins
[ -x "$built" ] || {
	echo "build it first: make test-macos" >&2
	exit 1
}
installer=$(sed '$d' internal/hub/install-macos.sh | sed "s|^hub=.*|hub=none|")
eval "$installer" # sets variables, too, so ours come after
set +e

user=foxcompute-test-1
uid=60950
port=23990
work=$(mktemp -d /private/tmp/foxcompute-test.XXXXXX)
# A new one every time, as macOS can protect the last one's empty directories for long after its user is gone
dir=/opt/foxcompute-test.${work##*.}
failed=0
# Not one of the names the installer has set, which are of what is installed
readonly test_label=network.foxden.foxcompute-test
# Always at the same place, so that it has to be allowed Full Disk Access only once
program=/opt/foxcompute-test-logins
person=${SUDO_USER:-}
options=(-slots 1 -port "$port" -user foxcompute-test- -dir "$dir" -run-dir "$dir/run")

# shellcheck disable=SC2329 # by the trap
clean_up() {
	trap - EXIT
	launchctl bootout "system/$test_label" 2>/dev/null
	wait 2>/dev/null
	# As the uninstaller does it, which also gets rid of what is left after an interruption
	"$built" -end-all "${options[@]}" 2>>"$work/log" || {
		echo "NOT CLEANED UP: what the claim left can't be deleted, so $user and $dir stay. See above, and:"
		tail -n 5 "$work/log"
		rm -rf "$work"
		return
	}
	(remove_user "$user")
	allow_cron "$user"
	delete_dir "$dir"
	rm -rf "$work" "$program"
	if [ -n "$(user_id "$user")" ] || [ -n "$(find "$dir" ! -type d 2>/dev/null)" ]; then
		echo "NOT CLEANED UP: user $user or $dir"
	fi
}

result() { # STATUS NAME
	if [ "$1" = 0 ]; then
		echo "ok    $2"
	else
		echo "FAIL  $2"
		failed=1
	fi
}

limited() { # SECONDS COMMAND...
	perl -e 'alarm shift; exec @ARGV' "$@"
}

orders() { # CLAIM MEMORY_MB LIMIT_MB, or nothing for none
	local claims=""
	[ $# = 0 ] || claims='{"claim":"'$1'","slot":1,"threads":4,"memory_mb":'$2',"memory_limit_mb":'$3',"cpu_limit_percent":400,"oom_score_adjust":900,"expires":"'$(date -u -v+20M +%Y-%m-%dT%H:%M:%SZ)'","keys":["'$key'"]}'
	echo '{"hash":"x","memory_mb":32000,"claims":['"$claims"']}' >"$work/orders.new"
	mv "$work/orders.new" "$work/orders.json"
}

ready() { # CLAIM
	for _ in $(seq 60); do
		case "$(cat "$dir/run/status.json" 2>/dev/null)" in *'"'"$1"'","host_key"'*) return 0 ;; esac
		sleep 0.5
	done
	return 1
}

login() { # SECONDS COMMAND
	limited "$1" ssh -F none -n -p $((port + 1)) -i "$work/key" -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes \
		-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$user@127.0.0.1" "$2"
}

check() { # NAME SECONDS COMMAND
	login "$2" "$3" >"$work/out" 2>&1
	local status=$?
	result "$status" "$1"
	[ "$status" = 0 ] || tail -n 15 "$work/out" | sed 's/^/        /'
}

[ -z "$(user_id "$user")" ] && [ ! -e "$dir" ] || {
	echo "$user or $dir is there already, from a test that was killed? Look at them, and remove them first" >&2
	rm -rf "$work"
	exit 1
}
trap clean_up EXIT
trap 'exit 130' INT TERM

echo "macOS $(sw_vers -productVersion), making the user $user ..."
(
	set -e
	make_dir "$dir"
	make_user "$user" "$uid" "$dir/homes/1" /bin/zsh
	deny_cron "$user"
) || exit 1
ssh-keygen -q -t ed25519 -N '' -C '' -f "$work/key"
key=$(sed 's/ *$//' "$work/key.pub")
orders c-one 8000 12000
# By launchd, as when it is installed: what is run from a terminal can do what the terminal's app is allowed to
{
	echo '<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>RunAtLoad</key><true/>'
	echo "<key>Label</key><string>$test_label</string><key>StandardErrorPath</key><string>$work/log</string>"
	echo '<key>ProgramArguments</key><array>'
	printf '<string>%s</string>' "$program" "${options[@]}" -orders "$work/orders.json" -sshd /usr/sbin/sshd \
		-path /opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
	echo '</array></dict></plist>'
} >"$work/daemon.plist"
cp "$built" "$program" && chmod 755 "$program" && (sign "$program" "$test_label") || exit 1
launchctl bootstrap system "$work/daemon.plist" || exit 1
allow "$program" "$dir/run" || {
	echo "It wasn't allowed, so there is nothing to test"
	exit 1
}

ready c-one
status=$?
result "$status" "a claim gets a login"
if [ "$status" != 0 ]; then # nothing else can work
	cat "$work/log"
	exit 1
fi
check "logging in" 15 'test "$(id -un)" = '"$user"' && test "$HOME" = '"$dir"'/homes/1 && test "$(pwd -P)" = "$(cd && pwd -P)" && touch file "$TMPDIR/file" && case "$TMPDIR" in /var/folders/*) ;; *) echo "TMPDIR=$TMPDIR"; false ;; esac'
check "it has no Full Disk Access" 15 '! head -c 1 "/Library/Application Support/com.apple.TCC/TCC.db"'
check "it isn't in staff or admin" 15 'id; ! id -Gn | tr " " "\n" | grep -qxE "staff|admin|wheel"'
if [ -n "$person" ]; then
	check "it can't look into ${person}'s home" 15 "! ls ~$person/"
fi
check "it can't read its host key's directory of others, or write there" 15 '! touch '"$dir"'/x && ! touch '"$dir"'/run/1/x'
check "cron refuses it" 15 '! (echo "* * * * * true" | crontab -)'
# Only told, as nothing here can change it: macOS asks people which programs may use the local network
gateway=$(route -n get default 2>/dev/null | awk '$1 == "gateway:" { print $2 }')
login 10 "ping -c 1 -t 3 $gateway" >/dev/null 2>&1 && echo "info  it reaches the LAN" || echo "info  it does not reach the LAN's gateway"

if [ -d /Applications/Xcode.app ]; then
	(
		check "a package builds and runs with swift" 150 \
			'mkdir hello && cd hello && swift package init --type executable --name hello && swift run' >"$work/build" 2>&1
		exit "$failed"
	) &
	build=$!
	# Its own file for the output
	login 150 'type=$(xcrun simctl list devicetypes | sed -n "s/^iPhone.*(\(com\.apple[^)]*\)).*/\1/p" | head -n 1)
		id=$(xcrun simctl create test "$type") && xcrun simctl boot "$id" && xcrun simctl bootstatus "$id" &&
		xcrun simctl spawn "$id" launchctl print system >/dev/null' >"$work/simulator" 2>&1
	simulator=$?
	wait "$build" || failed=1
	cat "$work/build"
	result "$simulator" "an iOS simulator starts"
	[ "$simulator" = 0 ] || tail -n 15 "$work/simulator" | sed 's/^/        /'
	# Not at the same time, as Xcode only knows of the simulators once their service runs
	check "xcodebuild builds for the iOS simulator" 100 \
		'mkdir lib && cd lib && swift package init --type library --name lib >/dev/null &&
		{ xcodebuild -scheme lib -destination "generic/platform=iOS Simulator" build 2>&1 || {
			echo "again, with what it knows:"; xcrun simctl list runtimes; xcodebuild -showsdks | grep -i simulator
			xcodebuild -scheme lib -destination "generic/platform=iOS Simulator" build >again 2>&1; echo "second try: $?"; tail -n 3 again; false; }; }'
else
	echo "info  no Xcode here, so nothing was built"
fi

echo "Leaving things behind ..."
login 15 'nohup sleep 9999 >/dev/null 2>&1 & (trap "" TERM HUP; nohup sh -c "while :; do sleep 1; done" >/dev/null 2>&1 &)
	touch /tmp/'"$user"' /Users/Shared/'"$user"' "$(getconf DARWIN_USER_TEMP_DIR)/left"
	mkdir -p Library/Preferences Library/Mail; touch Library/Preferences/stuck && chflags uchg Library/Preferences/stuck
	hdiutil create -quiet -size 5m -fs HFS+ -volname '"$user"' image.dmg && hdiutil attach -quiet -nobrowse image.dmg
	hdiutil create -quiet -size 5m -fs HFS+ -volname moved moved.dmg && mkdir -p a/mnt && hdiutil attach -quiet -nobrowse -mountpoint a/mnt moved.dmg && mv a b
	touch b/mnt/file
	nohup sleep 9998 >/dev/null 2>&1 &
	launchctl submit -l test-left -- /bin/sleep 9999
	launchctl disable user/'"$uid"'/network.foxden.foxcompute-claim-1; true' >/dev/null 2>&1
result "$([ -e "/private/tmp/$user" ] && [ -d "/Volumes/$user" ] && [ -e "$dir/homes/1/b/mnt/file" ] && pgrep -q -U "$uid" sleep; echo $?)" "it could leave files, processes and disk images"

orders c-one 100 300
login 25 'exec perl -e '"'"'$x = "a" x (1 << 30); $x =~ tr/a/b/; sleep 60'"'" >/dev/null 2>&1
result "$([ $? = 255 ] && grep -q "killing a process.*claim=c-one" "$work/log"; echo $?)" "a process beyond the memory limit is killed"

orders
for _ in $(seq 60); do
	[ -e "$dir/1" ] || break
	sleep 0.5
done
result "$([ ! -e "$dir/1" ] && [ ! -e "$dir/homes/1" ] && [ -z "$(find "$dir/volumes" -mindepth 2)" ]; echo $?)" "the claim's files are gone"
left=$(ps -Axo ruid=,uid=,pid=,comm= | awk -v u="$uid" '$1 == u || $2 == u')
result "$([ -z "$left" ]; echo $?)" "its processes are gone"
[ -z "$left" ] || echo "$left"
left=$(ls -d "/private/tmp/$user" "/Users/Shared/$user" "/Volumes/$user" 2>/dev/null; find /private/var/folders -maxdepth 4 -name left -user "$uid" 2>/dev/null)
result "$([ -z "$left" ]; echo $?)" "nothing is left in shared directories"
[ -z "$left" ] || echo "$left"
left=$(mount | grep -E "$user|$dir"; hdiutil info | grep "$dir")
result "$([ -z "$left" ]; echo $?)" "no disk image is left"
[ -z "$left" ] || echo "$left"
# As after a reboot, launchd has to say so in a way that foxcompute-logins understands
launchctl bootout "user/$uid" 2>/dev/null
echo "info  launchd without the user's domain: $(launchctl print "user/$uid/x" 2>&1 | tail -n 1)"

# As an update: another signature, but the same name. The page size changes nothing else
before=$(codesign -dvvv "$program" 2>&1 | grep '^CDHash=')
(stop "$test_label") || exit 1
cp "$program" "$program.new" && codesign --force --sign - --identifier "$test_label" --pagesize 16384 \
	--requirements "=designated => identifier \"$test_label\"" "$program.new" 2>/dev/null && mv "$program.new" "$program"
launchctl bootstrap system "$work/daemon.plist" || exit 1
sleep 3
result "$([ "$before" != "$(codesign -dvvv "$program" 2>&1 | grep '^CDHash=')" ] && [ ! -e "$dir/run/blocked" ]; echo $?)" "an update keeps Full Disk Access"

orders c-two 1000 2000
ready c-two
result $? "the next claim gets the same login"
check "it is empty, and has a place for temporary files" 15 'ls -AR | head -n 20; test -z "$(ls -A | grep -vE "^(\.|Library$)")" && ! test -e Library/Preferences/stuck && touch "$(getconf DARWIN_USER_TEMP_DIR)/x" && ! launchctl list test-left'

if [ "$failed" != 0 ]; then
	echo "--- foxcompute-logins:"
	tail -n 40 "$work/log"
	echo "--- sshd:"
	tail -n 10 "$dir/run/1/sshd.log" 2>/dev/null
fi
exit "$failed"
