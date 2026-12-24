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
@LIMITS@
systemctl daemon-reload

# The usual tools first, so that the machine is listed when it's ready for work
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y build-essential clang cmake git jq pciutils podman python3-venv ripgrep rsync tmux zstd
systemctl enable --now foxcompute-agent.service
