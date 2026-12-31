# Development guide

## Design

```
browser ── HTTPS :8443 ── xnas web (user xnas) ── /run/xnas/core.sock ── xnas core (root)
                          TLS, static UI, proxy     authentication, disks, shares, jobs
```

A flaw in the network-facing process does not give access to disks: it runs in a tight systemd sandbox and can only forward requests, which the core authenticates. The core exposes typed operations, never "run this command".

| Path | Purpose |
|---|---|
| `cmd/xnas` | subcommands: `core`, `web`, `run`, `setup-code`, `reset-password`, `version` |
| `internal/core` | all privileged logic, one file per subject |
| `internal/gateway` | TLS, security headers, proxy, embedded UI in `ui/` |
| `deploy`, `install.sh`, `build.sh` | systemd units, installation, release archives |
| `test` | end-to-end test and the two ways to start a target |

On the server:

| Path | Purpose |
|---|---|
| `/var/lib/xnas/state.json` | the registry (previous copy in `.bak`), nightly backups alongside |
| `/etc/xnas` | generated Samba and SnapRAID files, own certificate in `tls/` |
| `/etc/systemd/system/srv-xnas-*.mount`, `xnas-job-*.timer` | generated mounts and schedules |
| `/srv/xnas/disks`, `/srv/xnas/pools` | mount points, immutable while nothing is mounted |

A loop compares the registry with the real system every 30 seconds and on device events. It mounts what matches, and closes shares for what is missing or different.

Network changes (`network.go`) are on trial: the old files are saved to `network.json` first and come back unless an administrator confirms over a working connection, also after a crash or reboot. `ifup` and `ifdown` run through `systemd-run`, because a DHCP client must outlive xNas and not inherit its sandbox.

## Requirements

Go 1.27 or later. Older versions, including Debian 13's own Go, lack an `os.Root` security fix (CVE-2026-39822). The UI needs no tools. `build.sh` cross-compiles, so it also suits macOS. The server uses Linux system calls, so on macOS run the unit tests in a container:

```sh
docker run --rm -v "$PWD:/src" -w /src golang:1.27 go test ./...
```

## Tests

- `go test ./...`: validation, identity checks, path handling, authentication, generated files, proxy.
- `test/local.sh`: a systemd container with loop devices, for quick work on a Linux host with Docker. It cannot unplug a disk or reboot, and skips NFS if the kernel has no server for it.
- `test/vm.sh`: the official Debian 13 image in QEMU with five disks. It installs the way a user would, then also unplugs a disk, presents a different disk with the same filesystem, reboots, updates and removes xNas. `XNAS_VM_MEMORY=512` tests a small server; `XNAS_VM_NETWORK=ifupdown` switches from the cloud image's netplan to the setup of the Debian installer. GitHub Actions runs 4096 MB with netplan and 512 MB with ifupdown.
- `test/e2e.mjs`: the scenarios used by both, with a real browser, SMB client and NFS mount. Results and screenshots go to `test/out`.

## Decisions that differ from the original specification

| Specification | Here | Why |
|---|---|---|
| ZFS as an advanced mode | Detected and refused | It needs kernel modules built outside Debian's main archive, and mixing it with pools is the riskiest part. Better as its own version. |
| Several administrator roles | One administrator role; network users are SMB only | A partial role with Docker or disk access is effectively full access. |
| Permission and ACL editor | One share group, plus "Repair permissions" | Custom ACLs are the most common way to lose access across SMB, NFS and Docker. |

## Release

1. Change `Version` in `internal/core/core.go` and add a `CHANGELOG.md` entry.
2. Push the version's branch and wait for both workflow jobs.
3. Publish a release on GitHub with the tag `v<version>` on that branch. The `release` workflow builds the amd64 and arm64 archives, attaches them with checksums and checks the public download.
