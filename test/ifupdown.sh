#!/bin/sh
# Runs inside the test virtual machine: ifupdown with dhcpcd, like a server installed from the Debian ISO.
set -e
export DEBIAN_FRONTEND=noninteractive
apt-get update -q >/dev/null
apt-get install -y -q --no-install-recommends ifupdown dhcpcd-base >/dev/null
dev=$(ip -o -4 route show default | sed 's/.* dev \([^ ]*\).*/\1/')
printf 'source /etc/network/interfaces.d/*\n\nauto lo\niface lo inet loopback\n\n# The primary network interface\nallow-hotplug %s\niface %s inet dhcp\n' "$dev" "$dev" > /etc/network/interfaces
rm -f /etc/netplan/*.yaml /etc/network/interfaces.d/*
echo 'network: {config: disabled}' > /etc/cloud/cloud.cfg.d/99-no-network.cfg
systemctl disable -q systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service
systemctl mask -q systemd-networkd.service
# Its resolvconf command would take the DNS servers away from dhcpcd; the Debian installer does not install it.
apt-get purge -y -q systemd-resolved >/dev/null
rm -f /etc/resolv.conf
echo 'nameserver 10.0.2.3' > /etc/resolv.conf
systemctl enable -q networking.service
systemd-run -q --on-active=1 systemctl reboot
