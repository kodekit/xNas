# xNas

A self-hosted NAS web server for Debian 13. One program, managed from a browser: disks, pools with parity, SMB and NFS shares, a file manager, network settings, sync tasks and Docker.

## Install

In a shell on the Debian 13 server. If you are signed in as root on a system without `sudo`, leave out `sudo` everywhere below:

```sh
wget https://github.com/kodekit/xNas/releases/download/v0.1.1/xnas-0.1.1-linux-amd64.tar.gz
wget https://github.com/kodekit/xNas/releases/download/v0.1.1/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
tar -xzf xnas-0.1.1-linux-amd64.tar.gz
cd xnas-0.1.1-linux-amd64
sudo ./install.sh            # add --minimal to leave out mergerfs, SnapRAID, rclone and Docker
```

The script installs the needed Debian packages, starts the services and prints an address and a setup code. Open `https://<server>:8443`, accept the self-signed certificate, and create the administrator with that code.

| Task | Command |
|---|---|
| Show the setup code again | `sudo xnas setup-code` |
| Reset an administrator password | `sudo xnas reset-password <name>`, then type the new password |
| Change the address or port | set `XNAS_LISTEN=:443` in `/etc/default/xnas`, then `sudo systemctl restart xnas-web` |
| Update | unpack the new archive and run `sudo ./install.sh` |
| Go back one version | `sudo mv /usr/local/bin/xnas.previous /usr/local/bin/xnas && sudo systemctl restart xnas-core xnas-web` |
| Remove, keep settings | `sudo ./install.sh --uninstall` |
| Remove with settings | `sudo ./install.sh --purge` (files on your disks are never touched) |
| Logs | `journalctl -u xnas-core -u xnas-web` |

For an ARM server, use `arm64` instead of `amd64`. To build on the server instead of downloading an archive:

```sh
sudo apt update && sudo apt install -y git golang-go
git clone -b v0.1.1 https://github.com/kodekit/xNas.git
cd xNas
GOTOOLCHAIN=go1.27.5 GOTMPDIR=/var/tmp ./build.sh amd64
cd dist/xnas-0.1.1-linux-amd64
sudo ./install.sh
```

`GOTOOLCHAIN` fetches the newer Go that xNas needs, and `GOTMPDIR` keeps the build out of memory.

To use your own certificate, put `cert.pem` and `key.pem` in `/etc/xnas/tls`, readable by group `xnas`. It is picked up within a minute.

xNas is made for a home or office network. Do not forward port 8443 to the internet; use a VPN such as WireGuard for remote access.

## What protects your data

- A disk is recognised by its filesystem, partition and hardware identity, never by a name such as `sda`. If anything differs, the disk stays offline until you review it.
- Erasing needs the disk's name typed in, and is refused for the system disk and for any disk in use.
- Files deleted over SMB or in the file manager stay in the hidden folder `.recycle/<user>` of their own share, for as long as you set on that share.
- A network change is undone after 2 minutes unless you confirm it, so a wrong address cannot lock you out.
- If a disk is missing, its shares close. Nothing is written to the empty folder beneath.
- Samba and mount settings are checked before they replace working ones, and files edited by hand are not overwritten silently.
- SnapRAID sync stops when unusually many files vanished. xNas never starts a parity recovery by itself.
- Parity, mirrors and deleted files kept in a share are not backups. Keep a copy elsewhere.

## Limits of this version

- ZFS is not managed. ZFS disks are detected and refused, so they cannot be erased by accident.
- No Btrfs snapshots or RAID, filesystem repair, SMART self-tests or custom ACLs. Shares use one shared group with per-user read or write access.
- The network page edits IPv4 (DHCP or one fixed address) and DNS on servers that use `/etc/network/interfaces` or systemd-networkd. It leaves IPv6 as it is, and is read-only with NetworkManager, for bridges, bonds and VLANs made with systemd-networkd, and in containers.
- Use a virtual machine or a real server rather than a container: in a Proxmox container NFS usually cannot start, and disks and network settings belong to the host.
- Administrators have full control. Network users can only open SMB shares; they cannot sign in to the website.
- NFS has no user sign-in: access is by client address, and files deleted over NFS are gone at once.
- If a share already has a `.recycle` folder, for example from OpenMediaVault, xNas applies the share's removal time to it too.
- Anyone who may edit Docker stacks effectively has root access to the server.
- Docker images come from public registries only.

See [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) for the design and tests, and [CHANGELOG.md](CHANGELOG.md) for versions.
