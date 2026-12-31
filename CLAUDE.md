# xNas

Self-hosted NAS web server for Debian 13. Go standard library only, vanilla JavaScript, no build step for the UI. Read `docs/DEVELOPMENT.md` before changing storage, shares or the privilege boundary.

## Working rules (from the owner)

- No GitHub pull requests. Work locally, test, then push a branch per version. The workflow runs on every push.
- It is a web server installed by `install.sh` with systemd units, not a .deb package.
- Keep it small: no new dependency, service or document without a clear need.
- Never perform a destructive step on real disks. Tests use loop devices or virtual disks only.
- Say plainly what was not verified. Update `CHANGELOG.md` and the version in `internal/core/core.go`.

## Commands

```sh
go vet ./... && go test ./...
test/local.sh up && test/local.sh test   # quick loop in a container, about a minute
test/local.sh down
test/vm.sh                               # Debian 13 virtual machine; also run by GitHub Actions
./build.sh amd64                         # dist/*.tar.gz
```

## Rules the code depends on

- `xnas web` is unprivileged and holds no authority. `xnas core` runs as root and authenticates every request itself.
- No shell. Programs run through the allowlist in `exec.go` with separate arguments.
- User paths go through `os.Root`. Never join a user path and open it directly.
- Every state change goes through `store.go`, which validates the whole state before writing.
- Generated files go through `generated.go`: validate, replace atomically, detect outside edits.
- Shares must fail closed when a disk is missing or its identity differs.
- In the UI, text goes through `h()`, never `innerHTML`. Use `add()` and `fill()` so empty values are skipped, and do not name locals after them.
