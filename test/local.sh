#!/bin/sh
# Quick local run in a privileged systemd container with loop devices.
# Needs Docker on a Linux host. Usage: test/local.sh [up|test|down]
set -eu
cd "$(dirname "$0")/.."
box=xnas-local; work=${XNAS_WORK:-/tmp/xnas-local}
up() {
    down
    mkdir -p "$work"
    # A shared mount lets the host's Docker see the disks that xNas mounts.
    mkdir -p /srv/xnas
    mountpoint -q /srv/xnas || mount --bind /srv/xnas /srv/xnas
    mount --make-shared /srv/xnas
    docker image inspect xnas-local >/dev/null 2>&1 || docker build -q --network host -t xnas-local -f test/local.Dockerfile test
    docker run -d --name $box --privileged --cgroupns=private --network host --tmpfs /run --tmpfs /tmp -v /dev:/dev -v /srv/xnas:/srv/xnas:shared \
        -v "$work:/work" -v /var/run/docker.sock:/var/run/docker.sock xnas-local >/dev/null
    CGO_ENABLED=0 go build -trimpath -o "$work/xnas" ./cmd/xnas
    cp -R deploy install.sh "$work/"
    for i in 1 2 3 4 5; do truncate -s 400M "$work/disk$i.img"; done
    until docker exec $box systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded'; do sleep 1; done
    docker exec -i $box sh -s <<'IN'
set -e
mkdir -p /etc/default; echo XNAS_TEST_LOOP=1 > /etc/default/xnas
for i in 1 2 3 4 5; do losetup -fP --show /work/disk$i.img; done
# Some container kernels cannot read GPT, so partx adds the new partition.
printf '#!/bin/sh\n/usr/sbin/sfdisk "$@" || exit\nfor d; do :; done\npartx -u "$d" 2>/dev/null || partx -a "$d"\n' > /usr/local/sbin/sfdisk
chmod +x /usr/local/sbin/sfdisk
XNAS_SKIP_APT=1 XNAS_ANY_OS=1 /work/install.sh
IN
}
down() {
    if docker inspect $box >/dev/null 2>&1; then
        docker exec $box sh -c 'xnas version >/dev/null 2>&1 && /work/install.sh --purge; for m in $(findmnt -rno TARGET | grep /srv/xnas/ | sort -r); do umount -l $m; done; losetup -n -O NAME,BACK-FILE | grep /work/disk | cut -d" " -f1 | xargs -r losetup -d' >/dev/null 2>&1 || true
        docker rm -f $box >/dev/null
    fi
    if mountpoint -q /srv/xnas; then umount /srv/xnas; fi
    rm -rf "$work"
}
run() {
    # The first loop device plays the disk that is unplugged.
    dev=$(docker exec $box sh -c 'losetup -n -O NAME,BACK-FILE | grep disk1.img | cut -d" " -f1')
    export XNAS_SH="docker exec -i $box sh -s"
    export XNAS_UNPLUG="${XNAS_UNPLUG-}" XNAS_PLUG="${XNAS_PLUG-}"
    echo "first disk: $dev"
    node test/e2e.mjs
}
case ${1:-all} in up) up ;; test) run ;; down) down ;; all) up; run; down ;; esac
