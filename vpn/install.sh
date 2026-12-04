#!/bin/sh
# Installs the GODsend VPN manager on the LXC. Run as root from this folder.
set -eu
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }
for t in python3 curl wg wg-quick iptables ip runuser; do
  command -v "$t" >/dev/null || { echo "missing tool: $t"; exit 1; }
done
getent group godsend >/dev/null || { echo "group 'godsend' not found"; exit 1; }
id piagen >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin piagen
install -m 0755 godsend-vpn /usr/local/sbin/godsend-vpn
install -d -m 0755 /usr/local/share/godsend-vpn
install -m 0644 ca.rsa.4096.crt /usr/local/share/godsend-vpn/ca.rsa.4096.crt
install -d -m 0700 /var/lib/godsend-vpn
install -m 0644 godsend-vpn.socket /etc/systemd/system/godsend-vpn.socket
install -m 0644 godsend-vpn@.service /etc/systemd/system/godsend-vpn@.service
systemctl daemon-reload
systemctl enable --now godsend-vpn.socket
echo "installed. try: godsend-vpn status"
