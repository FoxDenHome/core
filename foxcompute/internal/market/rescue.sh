#!/bin/bash
# Runs in the rescue system of a dedicated server that foxcompute rented at Hetzner
# (foxcompute/ in FoxDen/core): has installimage put Ubuntu on it, which then runs the
# user data at its first boot. https://github.com/hetzneronline/installimage
set -euo pipefail
umask 077
dir=/root/foxcompute
images=/root/.oldroot/nfs/images
installimage=/root/.oldroot/nfs/install/installimage

# Never touch the disks of a system that is in use already
if [ ! -x "$installimage" ]; then
	echo "this isn't the rescue system" >&2
	exit 1
fi
# Going on already; the hub asks again if it didn't get the answer
[ ! -e "$dir/started" ] || exit 0
mkdir -p "$dir"

base64 -d <<<'@KEYS@' > "$dir/keys"
# To look at what went wrong, if it does
cat "$dir/keys" >> /root/.ssh/authorized_keys

# In the new system, but not booted
cat > "$dir/post-install" <<'POST'
#!/bin/bash
set -eu
umask 077
base64 -d > /root/foxcompute-setup.sh <<<'@USERDATA@'
cat > /etc/systemd/system/foxcompute-setup.service <<'UNIT'
[Unit]
Description=Sets this server up for foxcompute
Wants=network-online.target
After=network-online.target
ConditionPathExists=/root/foxcompute-setup.sh

[Service]
Type=oneshot
Environment=HOME=/root
ExecStart=/bin/bash /root/foxcompute-setup.sh
ExecStartPost=/bin/rm -f /root/foxcompute-setup.sh
TimeoutStartSec=infinity

[Install]
WantedBy=multi-user.target
UNIT
chmod 644 /etc/systemd/system/foxcompute-setup.service
systemctl enable foxcompute-setup.service
rm -f /post-install
POST
chmod 700 "$dir/post-install"

case $(uname -m) in
	aarch64) arch=arm64 ;;
	*) arch=amd64 ;;
esac
# The newest LTS
image=$(find "$images/" -maxdepth 1 -name "Ubuntu-[0-9][02468]04-*-$arch-base.tar.*" ! -name "*.sig" | sort -V | tail -n 1)
[ -n "$image" ] || { echo "there is no image of Ubuntu" >&2; exit 1; }

# The fastest kind of disk there is, and of those all that are as big as the biggest.
# Nothing on them has to last, so they are striped.
mapfile -t disks < <(lsblk -dbnro NAME,TYPE,ROTA,TRAN,SIZE | awk '
	$2 != "disk" || $4 == "usb" || $1 !~ /^(sd|nvme|vd)/ { next }
	{ kind = $1 ~ /^nvme/ ? 3 : $3 == 0 ? 2 : 1; size = $NF
	  name[NR] = $1; k[NR] = kind; s[NR] = size
	  if (kind > best || (kind == best && size > big)) { best = kind; big = size } }
	END { for (i = 1; i <= NR; i++) if (name[i] != "" && k[i] == best && s[i] >= big * 0.95) print name[i] }')
[ "${#disks[@]}" -gt 0 ] || { echo "there are no disks" >&2; exit 1; }

{
	for i in "${!disks[@]}"; do echo "DRIVE$((i + 1)) /dev/${disks[i]}"; done
	if [ "${#disks[@]}" -gt 1 ]; then
		echo "SWRAID 1"
		echo "SWRAIDLEVEL 0"
	else
		echo "SWRAID 0"
	fi
	echo "BOOTLOADER grub"
	echo "HOSTNAME @HOSTNAME@"
	[ ! -d /sys/firmware/efi ] || echo "PART /boot/efi esp 256M"
	# No swap: claims can't use it
	echo "PART /boot ext3 1024M"
	echo "PART / ext4 all"
	echo "SSHKEYS_URL $dir/keys"
	echo "IMAGE $image"
} > "$dir/config"

# It takes minutes. installimage opens an editor if it doesn't like the config, hence the timeout.
cat > "$dir/run" <<RUN
#!/bin/bash
export TERM=xterm
if timeout -k 10 3600 $installimage -a -c $dir/config -x $dir/post-install; then
	echo "installed"
	sync
	reboot
else
	echo "installing failed: \$?"
fi
RUN
touch "$dir/started"
setsid nohup bash "$dir/run" > "$dir/log" 2>&1 < /dev/null &
