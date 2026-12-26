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
(umask 077 && printf '%s\n' @TOKEN@ > /etc/foxcompute/token)

# The usual tools first, so that the machine is listed when it's ready for work
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y build-essential clang cmake curl git jq pciutils podman python3-venv ripgrep rsync tmux uidmap xz-utils zstd
# Runs programs and containers of other architectures (emulated in internal/market/market.go).
# On its own, so that the rest is there if a release doesn't have it any more
apt-get install -y qemu-user-static

# The same as on any other machine; with the token from above
for _ in $(seq 60); do
	curl -fsSL --retry 3 -o /root/foxcompute-install.sh "$hub/agent/install.sh" &&
		bash /root/foxcompute-install.sh --unattended && break
	sleep 5
done
