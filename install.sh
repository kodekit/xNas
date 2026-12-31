#!/bin/sh
# Installs, updates or removes the xNas web server on Debian 13.
#   sudo ./install.sh              install or update
#   sudo ./install.sh --minimal    leave out mergerfs, SnapRAID, rclone and Docker
#   sudo ./install.sh --uninstall  remove the web server; keep settings and all data
#   sudo ./install.sh --purge      also remove xNas settings; files on disks are never touched
set -eu
cd "$(dirname "$0")"
units=/etc/systemd/system
say() { printf '%s\n' "$*"; }
die() { printf 'xnas: %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run this script as root (with sudo, or after su -)"
[ -d /run/systemd/system ] || die "systemd is required"

uninstall() {
    systemctl disable --now xnas-web.service xnas-core.service xnas-daily.timer >/dev/null 2>&1 || true
    for t in "$units"/xnas-job-*.timer; do
        if [ -e "$t" ]; then
            systemctl disable --now "$(basename "$t")" >/dev/null 2>&1 || true
            rm -f "$t"
        fi
    done
    # Stop publishing the shares. Disks stay mounted until the next reboot.
    if [ -f /etc/samba/smb.conf ]; then
        sed -i '/^# Added by xNas$/d;\|^include = /etc/xnas/samba/shares.conf$|d' /etc/samba/smb.conf
        smbcontrol smbd reload-config >/dev/null 2>&1 || true
    fi
    rm -f /etc/exports.d/xnas.exports
    exportfs -ra >/dev/null 2>&1 || true
    rm -f "$units/xnas-core.service" "$units/xnas-web.service" "$units/xnas-run@.service" "$units/xnas-daily.timer" /usr/local/bin/xnas /usr/local/bin/xnas.previous
    if [ "$1" = purge ]; then
        rm -f "$units"/srv-xnas-disks-*.mount "$units"/srv-xnas-pools-*.mount
        rm -rf /etc/xnas /var/lib/xnas /var/lib/xnas-web /var/lib/xnas-sync
    fi
    systemctl daemon-reload
    say "xNas was removed. Files on your disks were not touched."
}

minimal=no
case ${1:-} in
    '') ;;
    --minimal) minimal=yes ;;
    --uninstall) uninstall keep; exit 0 ;;
    --purge) uninstall purge; exit 0 ;;
    *) die "unknown option $1" ;;
esac

. /etc/os-release
if [ "${ID:-}" != debian ] || [ "${VERSION_ID:-}" != 13 ]; then
    [ "${XNAS_ANY_OS:-}" = 1 ] || die "xNas is tested on Debian 13 only (found ${PRETTY_NAME:-unknown}). Set XNAS_ANY_OS=1 to continue anyway."
fi

if [ ! -x ./xnas ]; then
    command -v go >/dev/null || die "no xnas program next to this script. Use a release archive, or run ./build.sh on a machine with Go and copy the archive here."
    say "Building xNas"
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ./xnas ./cmd/xnas
fi
./xnas version >/dev/null || die "this build does not run on $(uname -m)"

pkgs="udev util-linux fdisk passwd e2fsprogs btrfs-progs smartmontools samba samba-vfs-modules nfs-kernel-server rsync openssh-client"
[ $minimal = yes ] || pkgs="$pkgs mergerfs snapraid rclone docker.io docker-cli docker-compose"
if [ "${XNAS_SKIP_APT:-}" != 1 ]; then
    say "Installing Debian packages"
    apt-get update -q
    # shellcheck disable=SC2086
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends $pkgs
fi

getent group xnas >/dev/null || groupadd --system xnas
getent passwd xnas >/dev/null || useradd --system --gid xnas --home-dir /var/lib/xnas-web --no-create-home --shell /usr/sbin/nologin xnas
getent group xnas-share >/dev/null || groupadd --system xnas-share
getent passwd xnas-share >/dev/null || useradd --system --gid xnas-share --home-dir /var/lib/xnas-sync --no-create-home --shell /usr/sbin/nologin xnas-share
install -d -m 0755 /etc/xnas
install -d -m 0750 -o root -g xnas /etc/xnas/tls
install -d -m 0700 -o xnas-share -g xnas-share /var/lib/xnas-sync

# Replace the program in one step and keep the previous one for a rollback.
[ ! -f /usr/local/bin/xnas ] || cp -p /usr/local/bin/xnas /usr/local/bin/xnas.previous
install -m 0755 ./xnas /usr/local/bin/xnas.new
mv -f /usr/local/bin/xnas.new /usr/local/bin/xnas
install -m 0644 deploy/*.service deploy/*.timer "$units/"

systemctl daemon-reload
systemctl enable -q xnas-core.service xnas-web.service xnas-daily.timer
systemctl restart xnas-core.service xnas-web.service
systemctl start xnas-daily.timer

ip=$(hostname -I 2>/dev/null | cut -d' ' -f1)
say ""
if ! systemctl is-active -q nfs-server; then
    if systemd-detect-virt --container --quiet; then
        say "NFS cannot start in this container. SMB is not affected. For NFS and direct disk access, use a virtual machine."
    else
        say "The NFS server did not start. SMB is not affected. See: journalctl -u nfs-server"
    fi
fi
say "xNas $(xnas version) is running at https://${ip:-this-server}:8443"
if code=$(xnas setup-code 2>/dev/null); then say "Setup code: $code"; fi
