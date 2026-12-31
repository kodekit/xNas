#!/bin/sh
# Boots the official Debian 13 image with five empty disks, installs xNas the way
# a user would and runs the end-to-end test, including unplugging a disk and a reboot.
# XNAS_VM_IMAGE uses another local cloud image, and XNAS_VM_PREPARE runs a script against it first.
# XNAS_VM_MEMORY sets the memory in MB. Memory use is sampled every second and summed up at the end.
# Needs: qemu-system-x86, qemu-utils, genisoimage, node with playwright. KVM is used if available.
set -eu
cd "$(dirname "$0")/.."
work=${XNAS_WORK:-/tmp/xnas-vm}
mkdir -p "$work" test/out
base=https://cloud.debian.org/images/cloud/trixie/latest
img=debian-13-generic-amd64.qcow2
source=${XNAS_VM_IMAGE:-$work/$img}
if [ ! -f "$source" ]; then
    curl -fsSL --retry 3 -o "$work/$img.part" "$base/$img"
    want=$(curl -fsSL --retry 3 "$base/SHA512SUMS" | awk -v f="$img" '$2 == f {print $1}')
    [ -n "$want" ] && echo "$want  $work/$img.part" | sha512sum -c - >/dev/null
    mv "$work/$img.part" "$work/$img"
fi
[ -f "$work/key" ] || ssh-keygen -q -t ed25519 -N '' -f "$work/key"
rm -f "$work"/root.qcow2 "$work"/DISK*.qcow2 "$work/qmp"
qemu-img create -q -f qcow2 -b "$source" -F qcow2 "$work/root.qcow2" 12G
printf 'instance-id: xnas\nlocal-hostname: nas01\n' > "$work/meta-data"
printf '#cloud-config\ndisable_root: false\nssh_pwauth: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$(cat "$work/key.pub")" > "$work/user-data"
genisoimage -quiet -output "$work/seed.iso" -volid cidata -joliet -rock "$work/user-data" "$work/meta-data"
disks=
for i in 1 2 3 4 5; do
    qemu-img create -q -f qcow2 "$work/DISK$i.qcow2" 1G
    disks="$disks -blockdev driver=qcow2,node-name=DISK$i,file.driver=file,file.filename=$work/DISK$i.qcow2 -device scsi-hd,bus=scsi0.0,drive=DISK$i,id=dev-DISK$i,serial=DISK$i"
done
accel=tcg
[ -w /dev/kvm ] && accel=kvm:tcg
cpu=max
# shellcheck disable=SC2086
qemu-system-x86_64 -machine q35,accel=$accel -cpu $cpu -smp 3 -m ${XNAS_VM_MEMORY:-4096} -display none -serial "file:$work/console.log" \
    -qmp "unix:$work/qmp,server=on,wait=off" -pidfile "$work/pid" -daemonize \
    -drive "if=none,id=root,file=$work/root.qcow2,format=qcow2" -device virtio-blk-pci,drive=root,bootindex=1 -drive "if=virtio,file=$work/seed.iso,format=raw,readonly=on" \
    -device virtio-scsi-pci,id=scsi0 $disks \
    -netdev user,id=n0,hostfwd=tcp:127.0.0.1:2222-:22,hostfwd=tcp:127.0.0.1:8443-:8443 -device virtio-net-pci,netdev=n0
trap 'kill "$(cat "$work/pid")" 2>/dev/null || true' EXIT INT TERM
ssh="ssh -i $work/key -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 root@127.0.0.1"
n=0
until $ssh true 2>/dev/null; do
    n=$((n + 1)); [ $n -lt 150 ] || { tail -40 "$work/console.log"; exit 1; }
    sleep 2
done
$ssh 'cloud-init status --wait >/dev/null; . /etc/os-release; echo "$PRETTY_NAME, kernel $(uname -r)"'
if [ "${XNAS_VM_NETWORK:-}" = ifupdown ]; then
    # The cloud image uses netplan. Switch to what the Debian installer sets up on a server.
    boot=$($ssh 'cat /proc/sys/kernel/random/boot_id')
    $ssh 'sh -s' < test/ifupdown.sh
    until now=$($ssh 'cat /proc/sys/kernel/random/boot_id' 2>/dev/null) && [ "$now" != "$boot" ]; do
        n=$((n + 1)); [ $n -lt 200 ] || { tail -40 "$work/console.log"; exit 1; }
        sleep 2
    done
    $ssh 'ps -eo args | grep [d]hcpcd | head -2; grep "^iface" /etc/network/interfaces; systemctl is-active systemd-networkd || true'
fi
[ -z "${XNAS_VM_PREPARE:-}" ] || { echo "BRANCH='${BRANCH:-}'"; cat "$XNAS_VM_PREPARE"; } | $ssh 'sh -s'
$ssh 'cat > /root/mem.sh; printf "[Service]\nExecStart=/bin/sh /root/mem.sh sample\n[Install]\nWantedBy=multi-user.target\n" > /etc/systemd/system/memsample.service; systemctl daemon-reload; systemctl enable -q --now memsample' < test/mem.sh
$ssh 'sh /root/mem.sh now "Debian alone"'
archive=$(./build.sh amd64)
$ssh 'tar -xz -C /root' < "$archive"
$ssh 'cd /root/xnas-*/ && XNAS_ANY_OS='"${XNAS_ANY_OS:-}"' XNAS_SKIP_APT='"${XNAS_SKIP_APT:-}"' ./install.sh >/tmp/install.log 2>&1 || { tail -30 /tmp/install.log; exit 1; }; tail -3 /tmp/install.log; DEBIAN_FRONTEND=noninteractive apt-get install -y -q smbclient curl >/dev/null'
$ssh 'dpkg-query -W -f "\${Package} \${Version}\n" samba nfs-kernel-server mergerfs snapraid docker.io docker-compose rclone; systemd-analyze security xnas-web.service --no-pager | tail -1; ps -o rss=,args= -C xnas'
$ssh 'sleep 5; sh /root/mem.sh now "xNas installed, idle"'
export XNAS_SH="$ssh sh -s" XNAS_REBOOT=1
export XNAS_UNPLUG="python3 test/qmp.py $work/qmp unplug DISK1"
export XNAS_PLUG="python3 test/qmp.py $work/qmp plug DISK1"
export XNAS_CLONE="python3 test/qmp.py $work/qmp plug DISK1 IMPOSTOR"
code=0
node test/e2e.mjs || code=$?
$ssh 'journalctl -o short-precise -b all --no-pager' > test/out/journal.txt 2>/dev/null || true
$ssh 'sh /root/mem.sh now "After the tests and a reboot"; sh /root/mem.sh report; systemctl stop docker.socket docker containerd; sleep 2; sh /root/mem.sh now "The same without Docker"' | tee test/out/memory.txt
if [ $code != 0 ]; then
    grep -E "xnas\[|systemd\[1\]: (srv-xnas|.*xnas)" test/out/journal.txt | grep -v "GET /" | tail -150 || true
fi
if [ $code = 0 ]; then
    # Updating over a running server and removing it must both leave the data alone.
    $ssh 'set -e; cd /root/xnas-*/; XNAS_ANY_OS='"${XNAS_ANY_OS:-}"' XNAS_SKIP_APT=1 ./install.sh >/dev/null; systemctl is-active xnas-core xnas-web
        f=$(find /srv/xnas/disks -name note.txt | head -1); test -n "$f"; ./install.sh --purge
        test ! -e /usr/local/bin/xnas; test ! -e /etc/xnas; test -s "$f"; ! grep -q xnas /etc/samba/smb.conf; echo "update and removal: ok"' || code=1
fi
exit $code
