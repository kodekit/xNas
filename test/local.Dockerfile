# A systemd container for quick local checks. The authoritative test is the
# Debian 13 virtual machine in test/vm.sh.
FROM ubuntu:24.04
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends \
  systemd systemd-sysv dbus udev util-linux fdisk passwd e2fsprogs btrfs-progs smartmontools samba samba-vfs-modules \
  nfs-kernel-server rsync openssh-client mergerfs snapraid rclone smbclient docker.io docker-compose-v2 iproute2 curl acl attr
RUN systemctl disable docker docker.socket smbd nmbd nfs-server systemd-resolved 2>/dev/null; true
CMD ["/sbin/init"]
