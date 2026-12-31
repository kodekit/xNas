package core

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type mountInfo struct {
	Point, Type, Source, MajMin string
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func parseMounts(data string) (out []mountInfo) {
	for _, l := range strings.Split(data, "\n") {
		pre, post, ok := strings.Cut(l, " - ")
		a, b := strings.Fields(pre), strings.Fields(post)
		if !ok || len(a) < 5 || len(b) < 2 {
			continue
		}
		out = append(out, mountInfo{Point: unescapeMount(a[4]), MajMin: a[2], Type: b[0], Source: unescapeMount(b[1])})
	}
	return
}

// mountAt returns the topmost mount on exactly this path.
func mountAt(p string) (mountInfo, bool) {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	ms := parseMounts(string(b))
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Point == p {
			return ms[i], true
		}
	}
	return mountInfo{}, false
}

// mountedFrom confirms that the live mount really comes from the expected device.
func mountedFrom(point string, b *Block, fstype string) error {
	m, ok := mountAt(point)
	if !ok {
		return errors.New("not mounted")
	}
	src, _ := filepath.EvalSymlinks(m.Source)
	if m.Type != fstype || (src != b.Path && m.MajMin != b.MajMin) {
		return fmt.Errorf("unexpected mount of %s (%s)", m.Source, m.Type)
	}
	f, err := os.Open(point)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Readdirnames(1); err != nil && err != io.EOF {
		return fmt.Errorf("the filesystem does not respond: %w", err)
	}
	return nil
}

func devOf(p string) (uint64, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return 0, err
	}
	return uint64(st.Sys().(*syscall.Stat_t).Dev), nil
}

// openMount opens a managed mount, refusing the empty directory beneath a
// missing one. The returned root stays bound to the filesystem that was checked.
func openMount(p string) (*os.Root, error) {
	parent, err := devOf(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		return nil, conflict("the storage is not available")
	}
	st, err := root.Stat(".")
	if err != nil || uint64(st.Sys().(*syscall.Stat_t).Dev) == parent {
		root.Close()
		return nil, conflict("the storage is not available")
	}
	return root, nil
}

func unitEscape(p string) string {
	p = strings.Trim(p, "/")
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		ch := p[i]
		switch {
		case ch == '/':
			b.WriteByte('-')
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '_', ch == ':', ch == '.' && i > 0:
			b.WriteByte(ch)
		default:
			fmt.Fprintf(&b, `\x%02x`, ch)
		}
	}
	return b.String()
}

func diskUnit(d *Disk) string {
	uuid := d.UUID
	dev := "/dev/disk/by-uuid/" + uuid
	return fmt.Sprintf(`# Managed by xNas. Manual changes are reported, not overwritten.
[Unit]
Description=xNas disk %s
BindsTo=%[2]s.device
After=%[2]s.device

[Mount]
What=%[3]s
Where=%[4]s
Type=%[5]s
Options=noatime,nodev,nosuid
TimeoutSec=90
`, d.ID, unitEscape(dev), dev, d.mount(), d.FSType)
}

func poolUnit(p *Pool, s *State) string {
	var branches, req []string
	for _, id := range p.Disks {
		d := s.disk(id)
		branches = append(branches, d.mount()+"/pool")
		req = append(req, unitEscape(d.mount())+".mount")
	}
	r := strings.Join(req, " ")
	return fmt.Sprintf(`# Managed by xNas. Manual changes are reported, not overwritten.
[Unit]
Description=xNas pool %s
BindsTo=%[2]s
After=%[2]s

[Mount]
What=%[3]s
Where=%[4]s
Type=fuse.mergerfs
Options=allow_other,nodev,nosuid,cache.files=off,dropcacheonclose=true,category.create=mfs,moveonenospc=true,minfreespace=%[5]dM,func.getattr=newest,noforget,inodecalc=path-hash,fsname=xnas-%[1]s
TimeoutSec=60
`, p.ID, r, strings.Join(branches, ":"), p.mount(), p.MinFree>>20)
}

// ensureUnit writes the unit if needed and prepares a mount point that cannot
// collect stray files while the filesystem is absent.
func (c *Core) ensureUnit(point, content string) (string, error) {
	if _, mounted := mountAt(point); !mounted {
		if err := os.MkdirAll(point, 0o755); err != nil {
			return "", err
		}
		run("chattr", "+i", point) // best effort: not every root filesystem supports it
	}
	name := unitEscape(point) + ".mount"
	changed, err := c.gen.write(filepath.Join(unitDir, name), content, 0o644)
	if err != nil {
		return "", err
	}
	if changed {
		if _, err := run("systemctl", "daemon-reload"); err != nil {
			return "", err
		}
	}
	return name, nil
}

func (c *Core) removeUnit(point string) {
	name := unitEscape(point) + ".mount"
	run("systemctl", "stop", name)
	c.gen.remove(filepath.Join(unitDir, name))
	run("systemctl", "daemon-reload")
}

func startMount(unit string) error {
	_, err := runCmd(bg, cmdOpts{timeout: 100 * time.Second}, "systemctl", "start", unit)
	if err != nil {
		if out, e := run("journalctl", "-u", unit, "-n", "4", "-o", "cat", "--no-pager"); e == nil && strings.TrimSpace(out) != "" {
			return errors.New(strings.Join(strings.Split(strings.TrimSpace(out), "\n"), "; "))
		}
	}
	return err
}

func stopMount(point string) error {
	run("systemctl", "stop", unitEscape(point)+".mount")
	if _, ok := mountAt(point); ok {
		return errors.New("still mounted")
	}
	return nil
}
