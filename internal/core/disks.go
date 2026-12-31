package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Block is one node of lsblk output.
type Block struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Type     string   `json:"type"`
	Size     int64    `json:"size"`
	RO       bool     `json:"ro"`
	RM       bool     `json:"rm"`
	Rota     bool     `json:"rota"`
	Tran     string   `json:"tran"`
	Model    string   `json:"model"`
	Serial   string   `json:"serial"`
	WWN      string   `json:"wwn"`
	FSType   string   `json:"fstype"`
	Label    string   `json:"label"`
	UUID     string   `json:"uuid"`
	PartUUID string   `json:"partuuid"`
	PTType   string   `json:"pttype"`
	Mounts   []string `json:"mountpoints"`
	MajMin   string   `json:"maj:min"`
	Children []*Block `json:"children,omitempty"`

	top *Block // physical disk that holds this node
}

func (b *Block) UnmarshalJSON(p []byte) error {
	type plain Block
	aux := struct {
		*plain
		Mounts []*string `json:"mountpoints"`
	}{plain: (*plain)(b)}
	if err := json.Unmarshal(p, &aux); err != nil {
		return err
	}
	b.Mounts = nil
	for _, m := range aux.Mounts {
		if m != nil && *m != "" {
			b.Mounts = append(b.Mounts, *m)
		}
	}
	b.Model, b.Serial = strings.TrimSpace(b.Model), strings.TrimSpace(b.Serial)
	return nil
}

func (b *Block) walk(fn func(*Block)) {
	fn(b)
	for _, c := range b.Children {
		c.walk(fn)
	}
}

var allowLoop = os.Getenv("XNAS_TEST_LOOP") == "1" // used only by the test suite

func parseLsblk(out string) ([]*Block, error) {
	var v struct {
		Devs []*Block `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("lsblk output: %w", err)
	}
	var disks []*Block
	for _, d := range v.Devs {
		if d.Size == 0 || strings.HasPrefix(d.Name, "zram") || d.Type != "disk" && !(allowLoop && d.Type == "loop") {
			continue
		}
		d.walk(func(b *Block) { b.top = d })
		disks = append(disks, d)
	}
	return disks, nil
}

func scanBlocks() ([]*Block, error) {
	out, err := run("lsblk", "-J", "-b", "-o", "NAME,PATH,TYPE,SIZE,RO,RM,ROTA,TRAN,MODEL,SERIAL,WWN,FSTYPE,LABEL,UUID,PARTUUID,PTTYPE,MOUNTPOINTS,MAJ:MIN")
	if err != nil {
		return nil, err
	}
	return parseLsblk(out)
}

// print changes whenever anything about the device that matters to a destructive
// step changes, so a confirmation is only valid for exactly what was reviewed.
func (b *Block) print() string {
	var s strings.Builder
	b.walk(func(n *Block) {
		fmt.Fprintf(&s, "%s|%s|%d|%s|%s|%s|%s|%s|%s\n", n.Path, n.Type, n.Size, n.Model, n.Serial, n.WWN, n.FSType, n.UUID, n.PartUUID)
	})
	return hashHex(s.String())[:32]
}

// confirmText is what an administrator must type before a disk is erased.
func (b *Block) confirmText() string {
	if b.Serial != "" {
		return b.Serial
	}
	return b.Name
}

const (
	stMissing  = "missing"
	stOK       = "ok"
	stMismatch = "mismatch"
	stConflict = "conflict"
)

// identify looks for a registered disk among the attached devices.
func identify(d *Disk, scan []*Block) (*Block, string, string) {
	var hits []*Block
	for _, t := range scan {
		t.walk(func(b *Block) {
			if b.UUID != "" && strings.EqualFold(b.UUID, d.UUID) {
				hits = append(hits, b)
			}
		})
	}
	switch {
	case len(hits) == 0:
		return nil, stMissing, "not attached"
	case len(hits) > 1:
		return nil, stConflict, "two attached devices carry the same filesystem UUID; remove the copy"
	}
	b := hits[0]
	why := ""
	switch {
	case b.FSType != d.FSType:
		why = fmt.Sprintf("expected %s but found %s", d.FSType, b.FSType)
	case d.PartUUID != "" && !strings.EqualFold(b.PartUUID, d.PartUUID):
		why = "the partition identity differs"
	case d.Serial != "" && b.top.Serial != d.Serial:
		why = fmt.Sprintf("expected serial %s but found %q", d.Serial, b.top.Serial)
	case d.WWN != "" && b.top.WWN != d.WWN:
		why = "the hardware identity (WWN) differs"
	case d.Size != 0 && b.Size != d.Size:
		why = "the size differs"
	}
	if why != "" {
		return b, stMismatch, why
	}
	return b, stOK, ""
}

func fstabRefs() string {
	b, _ := os.ReadFile("/etc/fstab")
	var s strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && !strings.HasPrefix(f[0], "#") {
			s.WriteString(strings.ToLower(strings.ReplaceAll(f[0], `"`, "")) + "\n")
		}
	}
	return s.String()
}

// blockers lists every reason a device must not be erased.
func blockers(b *Block, s *State, fstab string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(f string, a ...any) {
		if m := fmt.Sprintf(f, a...); !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	if b.Size < 64<<20 {
		add("the device is too small")
	}
	b.walk(func(n *Block) {
		if n.RO {
			add("%s is read-only", n.Name)
		}
		for _, m := range n.Mounts {
			if m == "[SWAP]" {
				add("%s is used as swap", n.Name)
			} else {
				add("%s is mounted at %s", n.Name, m)
			}
		}
		switch n.Type {
		case "crypt", "lvm", "dm", "mpath":
			add("%s is in use by the device mapper", n.Name)
		}
		if strings.HasPrefix(n.Type, "raid") || n.Type == "linear" {
			add("%s is in use by software RAID", n.Name)
		}
		switch n.FSType {
		case "zfs_member":
			add("%s belongs to a ZFS pool", n.Name)
		case "LVM2_member":
			add("%s belongs to LVM", n.Name)
		case "linux_raid_member":
			add("%s belongs to a software RAID", n.Name)
		}
		for _, ref := range []string{n.Path, "uuid=" + n.UUID, "partuuid=" + n.PartUUID, "label=" + n.Label} {
			if ref != "" && !strings.HasSuffix(ref, "=") && strings.Contains(fstab, strings.ToLower(ref)+"\n") {
				add("%s is listed in /etc/fstab", n.Name)
			}
		}
		for i := range s.Disks {
			d := &s.Disks[i]
			if n.UUID != "" && strings.EqualFold(n.UUID, d.UUID) {
				add("it is registered in xNas as “%s”", d.Name)
			}
		}
	})
	return out
}

type diskStatus struct {
	State   string `json:"state"`
	Reason  string `json:"reason"`
	Path    string `json:"path"` // current device node, for display only
	Mounted bool   `json:"mounted"`
	Used    int64  `json:"used"`
	Total   int64  `json:"total"`
	Free    int64  `json:"free"`
}

func fsUsage(p string) (used, total, free int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(p, &st) != nil {
		return
	}
	bs := int64(st.Bsize)
	total = int64(st.Blocks) * bs
	free = int64(st.Bavail) * bs
	used = total - int64(st.Bfree)*bs
	return
}

// ---- API ----

type deviceView struct {
	*Block
	Print    string     `json:"print"`
	Confirm  string     `json:"confirm"`
	Blockers []string   `json:"blockers"`
	Smart    *smartInfo `json:"smart"`
	DiskIDs  []string   `json:"diskIds"` // registered disks on this device
}

type diskView struct {
	Disk
	Mount  string     `json:"mount"`
	Status diskStatus `json:"status"`
	Shares []string   `json:"shares"`
	Pool   string     `json:"pool"`
	Array  string     `json:"array"`
	Smart  *smartInfo `json:"smart"`
}

func (c *Core) diskViews() []diskView {
	s, rt := c.st.get(), c.runtime()
	out := []diskView{}
	for _, d := range s.Disks {
		v := diskView{Disk: d, Mount: d.mount(), Status: rt.Disks[d.ID], Shares: s.sharesOn(d.ID), Smart: c.smartFor(d.Serial, rt.Disks[d.ID].Path)}
		if v.Status.State == "" {
			v.Status.State = stMissing
		}
		if v.Status.Mounted {
			v.Status.Used, v.Status.Total, v.Status.Free = fsUsage(d.mount())
		}
		if p := s.poolOf(d.ID); p != nil {
			v.Pool = p.Name
		}
		if a := s.arrayOf(d.ID); a != nil {
			v.Array = a.Name
		}
		out = append(out, v)
	}
	return out
}

func (c *Core) listDisks(r *http.Request) (any, error) {
	scan, err := scanBlocks()
	if err != nil {
		return nil, err
	}
	s, fstab := c.st.get(), fstabRefs()
	devs := []deviceView{}
	for _, b := range scan {
		v := deviceView{Block: b, Print: b.print(), Confirm: b.confirmText(), Blockers: blockers(b, s, fstab), Smart: c.smartFor(b.Serial, b.Path)}
		for i := range s.Disks {
			if n, _, _ := identify(&s.Disks[i], []*Block{b}); n != nil {
				v.DiskIDs = append(v.DiskIDs, s.Disks[i].ID)
			}
		}
		devs = append(devs, v)
	}
	return map[string]any{"devices": devs, "disks": c.diskViews()}, nil
}

type formatReq struct {
	Path    string `json:"path"`
	Print   string `json:"print"`
	Confirm string `json:"confirm"`
	FSType  string `json:"fstype"`
	Name    string `json:"name"`
	Role    string `json:"role"`
}

func findTop(scan []*Block, path string) *Block {
	for _, b := range scan {
		if b.Path == path {
			return b
		}
	}
	return nil
}

func (c *Core) formatDisk(r *http.Request, in formatReq) (any, error) {
	if in.FSType != "ext4" && in.FSType != "btrfs" {
		return nil, bad("choose ext4 or Btrfs")
	}
	if !reName.MatchString(in.Name) {
		return nil, bad("give the disk a name of up to 40 letters, digits, spaces, . _ or -")
	}
	if in.Role != RoleStandalone && in.Role != RoleData && in.Role != RoleParity {
		return nil, bad("choose how the disk will be used")
	}
	// check runs now for a quick answer and again, under the lock, right before erasing.
	check := func() (*Block, error) {
		scan, err := scanBlocks()
		if err != nil {
			return nil, err
		}
		b := findTop(scan, in.Path)
		if b == nil {
			return nil, conflict("that device is no longer attached")
		}
		if b.print() != in.Print {
			return nil, conflict("the device changed since you reviewed it; review it again")
		}
		if bl := blockers(b, c.st.get(), fstabRefs()); len(bl) > 0 {
			return nil, conflict("refusing to erase %s: %s", b.Name, strings.Join(bl, "; "))
		}
		if in.Confirm != b.confirmText() {
			return nil, bad("type %s to confirm", b.confirmText())
		}
		return b, nil
	}
	b, err := check()
	if err != nil {
		return nil, err
	}
	return c.jobs.start("format", fmt.Sprintf("Format %s as %s", b.Name, in.FSType), false, []string{"disk:" + in.Path}, func(ctx context.Context, j *Job) error {
		c.opMu.Lock()
		defer c.opMu.Unlock()
		b, err := check()
		if err != nil {
			return err
		}
		d := Disk{ID: newID(in.Name), Name: in.Name, UUID: newUUID(), FSType: in.FSType, Serial: b.Serial, WWN: b.WWN, Model: b.Model, Role: in.Role, Created: time.Now()}
		j.logf("Erasing %s (%s, serial %s, %d bytes)", b.Path, b.Model, b.Serial, b.Size)
		for i := len(b.Children) - 1; i >= 0; i-- {
			if _, err := run("wipefs", "-a", b.Children[i].Path); err != nil {
				return err
			}
		}
		if _, err := run("wipefs", "-a", b.Path); err != nil {
			return err
		}
		j.logf("Creating a GPT partition table")
		if _, err := runCmd(ctx, cmdOpts{stdin: "label: gpt\ntype=linux, name=\"xnas\"\n"}, "sfdisk", "--quiet", "--wipe", "always", "--wipe-partitions", "always", b.Path); err != nil {
			return err
		}
		part, err := waitBlock(b.Path, func(t *Block) *Block {
			if len(t.Children) == 1 {
				return t.Children[0]
			}
			return nil
		})
		if err != nil {
			return errors.New("the new partition did not appear")
		}
		j.logf("Creating %s on %s", in.FSType, part.Path)
		o := cmdOpts{stream: j, timeout: time.Hour}
		label := "xnas-" + randHex(3)
		if in.FSType == "ext4" {
			args := []string{"-F", "-q", "-U", d.UUID, "-L", label, "-m", "0"}
			if in.Role == RoleParity {
				args = append(args, "-T", "largefile4")
			}
			_, err = runCmd(ctx, o, "mkfs.ext4", append(args, part.Path)...)
		} else {
			_, err = runCmd(ctx, o, "mkfs.btrfs", "-f", "-q", "-U", d.UUID, "-L", label, part.Path)
		}
		if err != nil {
			return err
		}
		part, err = waitBlock(b.Path, func(t *Block) *Block {
			for _, n := range t.Children {
				if strings.EqualFold(n.UUID, d.UUID) && n.FSType == d.FSType {
					return n
				}
			}
			return nil
		})
		if err != nil {
			return errors.New("the new filesystem could not be verified")
		}
		d.PartUUID, d.Size = part.PartUUID, part.Size
		if err := c.st.update(func(s *State) error { s.Disks = append(s.Disks, d); return nil }); err != nil {
			return err
		}
		c.reconcileLocked()
		if st := c.runtime().Disks[d.ID]; !st.Mounted {
			return fmt.Errorf("formatted, but the disk could not be mounted: %s", st.Reason)
		}
		j.logf("Mounted at %s", d.mount())
		return nil
	})
}

// waitBlock polls until pick finds what it wants on the device.
func waitBlock(path string, pick func(*Block) *Block) (*Block, error) {
	for i := 0; i < 40; i++ {
		run("udevadm", "settle", "--timeout=10")
		if scan, err := scanBlocks(); err == nil {
			if t := findTop(scan, path); t != nil {
				if b := pick(t); b != nil {
					return b, nil
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil, errors.New("timed out waiting for the device")
}

// adoptDisk registers an existing filesystem without changing it.
func (c *Core) adoptDisk(r *http.Request, in struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	scan, err := scanBlocks()
	if err != nil {
		return nil, err
	}
	b, st, why := identify(&Disk{UUID: in.UUID}, scan)
	if b == nil {
		return nil, conflict("%s: %s", st, why)
	}
	if b.FSType != "ext4" && b.FSType != "btrfs" {
		return nil, bad("only ext4 and Btrfs filesystems can be used")
	}
	if len(b.Mounts) > 0 {
		return nil, conflict("the filesystem is already mounted at %s", strings.Join(b.Mounts, ", "))
	}
	if f := fstabRefs(); strings.Contains(f, "uuid="+strings.ToLower(b.UUID)+"\n") {
		return nil, conflict("the filesystem is managed by /etc/fstab")
	}
	d := Disk{ID: newID(in.Name), Name: in.Name, UUID: b.UUID, PartUUID: b.PartUUID, FSType: b.FSType, Serial: b.top.Serial, WWN: b.top.WWN, Model: b.top.Model, Size: b.Size, Role: RoleStandalone, Created: time.Now()}
	if err := c.st.update(func(s *State) error { s.Disks = append(s.Disks, d); return nil }); err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if st := c.runtime().Disks[d.ID]; !st.Mounted {
		reason := st.Reason
		c.removeUnit(d.mount())
		c.st.update(func(s *State) error { s.Disks = dropDisk(s.Disks, d.ID); return nil })
		c.reconcileLocked()
		return nil, conflict("the filesystem could not be mounted: %s", reason)
	}
	return d, nil
}

func dropDisk(l []Disk, id string) (out []Disk) {
	for _, d := range l {
		if d.ID != id {
			out = append(out, d)
		}
	}
	return
}

// detachDisk stops shares and unmounts, after checking nothing else needs the disk.
func (c *Core) detachDisk(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	d := c.st.get().disk(id)
	if d == nil {
		return nil, errNotFound
	}
	if p := c.st.get().poolOf(id); p != nil && !p.Detached {
		return nil, conflict("detach pool %s first", p.Name)
	}
	if a := c.st.get().arrayOf(id); a != nil && c.jobs.busy("array:"+a.ID) {
		return nil, conflict("array %s is busy", a.Name)
	}
	return nil, c.detach(d.mount(), id, func(s *State, v bool) { s.disk(id).Detached = v })
}

// detach is shared by disks and pools: take shares offline, then unmount.
func (c *Core) detach(mount, backing string, set func(*State, bool)) error {
	if c.jobs.busy("backing:" + backing) {
		return conflict("a job is still using this storage")
	}
	if n := c.docker.usersOf(mount); len(n) > 0 {
		return conflict("stop these containers first: %s", strings.Join(n, ", "))
	}
	if err := c.st.update(func(s *State) error { set(s, true); return nil }); err != nil {
		return err
	}
	c.reconcileLocked()
	if _, ok := mountAt(mount); ok {
		who := openBy(mount)
		c.st.update(func(s *State) error { set(s, false); return nil })
		c.reconcileLocked()
		if len(who) > 0 {
			return conflict("still in use by %s; shares are back online", strings.Join(who, ", "))
		}
		return conflict("the storage could not be unmounted; shares are back online")
	}
	return nil
}

func (c *Core) attachDisk(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.st.update(func(s *State) error {
		d := s.disk(id)
		if d == nil {
			return errNotFound
		}
		d.Detached = false
		return nil
	}); err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if st := c.runtime().Disks[id]; !st.Mounted {
		return nil, conflict("not mounted: %s", st.Reason)
	}
	return nil, nil
}

// acceptDisk records new hardware details after an administrator reviewed them,
// for example when a drive moved into a different USB enclosure.
func (c *Core) acceptDisk(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	d := c.st.get().disk(id)
	if d == nil {
		return nil, errNotFound
	}
	scan, err := scanBlocks()
	if err != nil {
		return nil, err
	}
	b, st, why := identify(d, scan)
	if st != stMismatch {
		return nil, conflict("nothing to accept: %s", why)
	}
	if b.FSType != d.FSType {
		return nil, conflict("this is a different filesystem; it cannot replace %s", d.Name)
	}
	err = c.st.update(func(s *State) error {
		n := s.disk(id)
		n.PartUUID, n.Serial, n.WWN, n.Model, n.Size = b.PartUUID, b.top.Serial, b.top.WWN, b.top.Model, b.Size
		return nil
	})
	c.reconcileLocked()
	return nil, err
}

func (c *Core) roleDisk(r *http.Request, in struct {
	Role string `json:"role"`
}) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	return nil, c.st.update(func(s *State) error {
		d := s.disk(id)
		if d == nil {
			return errNotFound
		}
		if n := s.sharesOn(id); len(n) > 0 {
			return conflict("move or remove these shares first: %s", strings.Join(n, ", "))
		}
		if s.poolOf(id) != nil || s.arrayOf(id) != nil {
			return conflict("the disk is part of a pool or array")
		}
		d.Role = in.Role
		return nil
	})
}

// forgetDisk removes the registry entry. The data on the disk is untouched.
func (c *Core) forgetDisk(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	d := c.st.get().disk(id)
	if d == nil {
		return nil, errNotFound
	}
	if _, ok := mountAt(d.mount()); ok {
		return nil, conflict("detach the disk first")
	}
	if err := c.st.update(func(s *State) error {
		if n := s.sharesOn(id); len(n) > 0 {
			return conflict("remove these shares first: %s", strings.Join(n, ", "))
		}
		if s.poolOf(id) != nil || s.arrayOf(id) != nil {
			return conflict("the disk is part of a pool or array")
		}
		if s.Settings.BackupDisk == id {
			s.Settings.BackupDisk = ""
		}
		s.Disks = dropDisk(s.Disks, id)
		return nil
	}); err != nil {
		return nil, err
	}
	c.removeUnit(d.mount())
	run("chattr", "-i", d.mount())
	os.Remove(d.mount())
	c.reconcileLocked()
	return nil, nil
}

// diskFolders lists top-level folders so an adopted disk can share existing data.
func (c *Core) diskFolders(r *http.Request) (any, error) {
	s := c.st.get()
	id := r.PathValue("id")
	m := s.backingMount(id)
	if m == "" {
		return nil, errNotFound
	}
	root, err := openMount(m)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	es, _ := f.ReadDir(2000)
	out := []string{}
	for _, e := range es {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "lost+found" && e.Name() != "shares" {
			if p, err := cleanDir(e.Name()); err == nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// openBy names processes that keep a mount busy.
func openBy(mount string) (out []string) {
	seen := map[string]bool{}
	under := func(p string) bool { return p == mount || strings.HasPrefix(p, mount+"/") }
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, p := range procs {
		hit := false
		if l, err := os.Readlink(p + "/cwd"); err == nil && under(l) {
			hit = true
		}
		if !hit {
			fds, _ := os.ReadDir(p + "/fd")
			for _, fd := range fds {
				if l, err := os.Readlink(p + "/fd/" + fd.Name()); err == nil && under(l) {
					hit = true
					break
				}
			}
		}
		if hit {
			b, _ := os.ReadFile(p + "/comm")
			if n := strings.TrimSpace(string(b)); n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return
}
