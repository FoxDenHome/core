#!/bin/bash
# First boot of a server that foxcompute rented (foxcompute/ in FoxDen/core)
set -u
hub=@HUB@

install -d -m 700 /root/.ssh
printf '%s\n' @KEYS@ >> /root/.ssh/authorized_keys
chmod 600 /root/.ssh/authorized_keys
cat > /etc/ssh/sshd_config.d/00-foxcompute.conf <<'CONF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
CONF
systemctl reload ssh || systemctl restart ssh || true

install -d -m 700 /etc/foxcompute
printf '%s' @TOKEN@ > /etc/foxcompute/token
chmod 600 /etc/foxcompute/token
for _ in $(seq 60); do
	curl -fsSL --retry 3 -o /usr/local/bin/foxcompute-agent "$hub/agent/download/$(uname -m)" && break
	sleep 5
done
chmod 755 /usr/local/bin/foxcompute-agent
cat > /etc/systemd/system/foxcompute-agent.service <<UNIT
[Unit]
Description=Reports this machine to foxcompute
Wants=network-online.target
After=network-online.target
[Service]
ExecStart=/usr/local/bin/foxcompute-agent -hub $hub -token-file /etc/foxcompute/token
Restart=always
RestartSec=5
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
[Install]
WantedBy=multi-user.target
UNIT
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
systemctl daemon-reload

# The usual tools first, so that the machine is listed when it's ready for work
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y build-essential clang cmake git jq pciutils podman python3-venv ripgrep rsync tmux zstd
systemctl enable --now foxcompute-agent.service
