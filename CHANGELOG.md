# Changelog

Each version is developed on its own branch.

## 0.1.1 (2026-12-31)

- Deleted files stay in a hidden `.recycle` folder inside their share, visible over SMB and NFS. The separate Recycle bin page is gone; each share has "Deleted files" instead. Files deleted with 0.1.0 are moved over.
- The network page sets DHCP or a fixed address, gateway and DNS servers. A change that is not confirmed within 2 minutes is undone.
- Menu names: Pools, Sync.
- A failed device scan no longer takes working disks offline.
- The installer says so when NFS cannot start, for example in a container.

## 0.1.0 (2026-12-31)

First version: disks (ext4, Btrfs), mergerfs pools, SnapRAID parity, SMB and NFS shares, file manager, recycle bin, rsync and rclone tasks, Docker containers and Compose stacks, configuration backup, install script, and end-to-end tests on Debian 13.
