cat > /etc/systemd/system/foxcompute.slice <<'UNIT'
[Unit]
Description=Work of agents, behind everything else
[Slice]
CPUWeight=idle
IOWeight=1
UNIT
# Claims have no logins of their own here, as everyone is root
cat > /usr/local/bin/foxcompute-run <<'RUN'
#!/bin/bash
if [ $# -lt 4 ]; then
	echo "usage: foxcompute-run THREADS MEMORY_MB MINUTES COMMAND..." >&2
	exit 2
fi
limits=(-p "CPUQuota=$(($1 * 100))%" -p "MemoryMax=$2M")
[ "$3" -gt 0 ] && limits+=(-p "RuntimeMaxSec=$3min")
shift 3
exec systemd-run --scope --quiet --collect --slice=foxcompute.slice "${limits[@]}" \
	nice -n 19 ionice -c 3 choom -n 1000 -- "$@"
RUN
chmod 755 /usr/local/bin/foxcompute-run
