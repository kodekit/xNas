package core

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const lsblkSample = `{"blockdevices":[
 {"name":"sda","path":"/dev/sda","type":"disk","size":1000204886016,"ro":false,"model":"SYS ","serial":"S1","wwn":"w1","fstype":null,"uuid":null,"partuuid":null,"mountpoints":[null],"maj:min":"8:0",
  "children":[{"name":"sda1","path":"/dev/sda1","type":"part","size":1000000000000,"ro":false,"fstype":"ext4","uuid":"aaaa-1111","partuuid":"1111-01","mountpoints":["/"],"maj:min":"8:1"}]},
 {"name":"sdb","path":"/dev/sdb","type":"disk","size":4000787030016,"ro":false,"model":"WD","serial":"S2","wwn":"w2","fstype":null,"uuid":null,"mountpoints":[null],"maj:min":"8:16",
  "children":[{"name":"sdb1","path":"/dev/sdb1","type":"part","size":4000000000000,"ro":false,"fstype":"ext4","uuid":"BBBB-2222","partuuid":"2222-02","mountpoints":[null],"maj:min":"8:17"}]},
 {"name":"sdc","path":"/dev/sdc","type":"disk","size":4000787030016,"ro":false,"serial":"S3","fstype":"zfs_member","uuid":"77","mountpoints":[null],"maj:min":"8:32"},
 {"name":"sr0","path":"/dev/sr0","type":"rom","size":1073741312,"ro":false,"mountpoints":[null],"maj:min":"11:0"}]}`

func sampleScan(t *testing.T) []*Block {
	t.Helper()
	s, err := parseLsblk(lsblkSample)
	if err != nil || len(s) != 3 {
		t.Fatalf("scan: %v, %d devices", err, len(s))
	}
	return s
}

func sampleState() *State {
	return &State{Version: 1,
		Disks: []Disk{
			{ID: "media-1", Name: "Media", UUID: "bbbb-2222", PartUUID: "2222-02", FSType: "ext4", Serial: "S2", WWN: "w2", Size: 4000000000000, Role: RoleStandalone},
			{ID: "d-1", Name: "D1", UUID: "11-11", FSType: "ext4", Size: 100, Role: RoleData},
			{ID: "d-2", Name: "D2", UUID: "22-22", FSType: "ext4", Size: 100, Role: RoleData},
			{ID: "p-1", Name: "P1", UUID: "33-33", FSType: "ext4", Size: 100, Role: RoleParity}},
		Users:  []NasUser{{Name: "maria"}, {Name: "sam"}},
		Pools:  []Pool{{ID: "pool-1", Name: "Pool", Disks: []string{"d-1", "d-2"}, MinFree: 1 << 30}},
		Arrays: []Array{{ID: "arr-1", Name: "Pool", PoolID: "pool-1", Data: []ArrayData{{"d1", "d-1"}, {"d2", "d-2"}}, Parity: []string{"p-1"}}},
		Shares: []Share{{ID: "photos-1", Name: "Photos", Backing: "media-1", Dir: "shares/Photos", SMB: true, Users: []ShareUser{{"maria", true}, {"sam", false}},
			NFS: true, Clients: []NFSClient{{"192.168.1.0/24", true}, {"10.0.0.5", false}}, Bin: BinPolicy{Enabled: true, Days: 30, Exclude: []string{"*.tmp"}}}},
	}
}

func TestIdentify(t *testing.T) {
	s := sampleState()
	d := &s.Disks[0]
	if b, st, why := identify(d, sampleScan(t)); st != stOK || b.Path != "/dev/sdb1" {
		t.Fatalf("expected a match, got %s %s", st, why)
	}
	for name, change := range map[string]func(*Disk){
		"serial": func(d *Disk) { d.Serial = "other" }, "partuuid": func(d *Disk) { d.PartUUID = "abcd" },
		"fs": func(d *Disk) { d.FSType = "btrfs" }, "size": func(d *Disk) { d.Size++ }, "wwn": func(d *Disk) { d.WWN = "z" }} {
		c := *d
		change(&c)
		if _, st, _ := identify(&c, sampleScan(t)); st != stMismatch {
			t.Errorf("%s: a different device was accepted (%s)", name, st)
		}
	}
	if _, st, _ := identify(&Disk{UUID: "none"}, sampleScan(t)); st != stMissing {
		t.Errorf("missing disk reported as %s", st)
	}
	twice := sampleScan(t)
	twice = append(twice, sampleScan(t)[1])
	if _, st, _ := identify(d, twice); st != stConflict {
		t.Errorf("a cloned filesystem was reported as %s", st)
	}
}

func TestBlockers(t *testing.T) {
	scan := sampleScan(t)
	empty := &State{}
	if b := blockers(scan[0], empty, ""); len(b) == 0 {
		t.Error("the system disk can be erased")
	}
	if b := blockers(scan[1], empty, ""); len(b) != 0 {
		t.Errorf("a free disk is blocked: %v", b)
	}
	if b := blockers(scan[1], sampleState(), ""); len(b) == 0 {
		t.Error("a registered disk can be erased")
	}
	if b := blockers(scan[1], empty, "uuid=bbbb-2222\n"); len(b) == 0 {
		t.Error("a disk in fstab can be erased")
	}
	if b := blockers(scan[2], empty, ""); len(b) == 0 {
		t.Error("a ZFS member can be erased")
	}
	before := scan[1].print()
	scan[1].Children[0].UUID = "changed"
	if scan[1].print() == before {
		t.Error("the review fingerprint ignores content changes")
	}
}

func TestStateValidation(t *testing.T) {
	if err := sampleState().validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*State){
		"parity disk in pool":     func(s *State) { s.Pools[0].Disks = append(s.Pools[0].Disks, "p-1") },
		"standalone disk in pool": func(s *State) { s.Pools[0].Disks = append(s.Pools[0].Disks, "media-1") },
		"share on data disk":      func(s *State) { s.Shares[0].Backing = "d-1" },
		"share on parity disk":    func(s *State) { s.Shares[0].Backing = "p-1" },
		"small parity":            func(s *State) { s.Disks[3].Size = 99 },
		"no parity in array":      func(s *State) { s.Arrays[0].Parity = nil },
		"smb.conf injection":      func(s *State) { s.Shares[0].Name = "x]\n[y" },
		"description injection":   func(s *State) { s.Shares[0].Desc = "x\n guest ok = yes" },
		"substitution in desc":    func(s *State) { s.Shares[0].Desc = "%U" },
		"exports injection":       func(s *State) { s.Shares[0].Clients[0].Net = "*(rw)" },
		"world export":            func(s *State) { s.Shares[0].Clients[0].Net = "0.0.0.0/0" },
		"path escape":             func(s *State) { s.Shares[0].Dir = "../.." },
		"whole disk":              func(s *State) { s.Shares[0].Dir = "." },
		"quote in path":           func(s *State) { s.Shares[0].Dir = `a"b` },
		"bin as share":            func(s *State) { s.Shares[0].Dir = "shares/.xnas-bin" },
		"reserved share":          func(s *State) { s.Shares[0].Name = "Global" },
		"guest share":             func(s *State) { s.Shares[0].Users = nil },
		"unknown user":            func(s *State) { s.Shares[0].Users[0].Name = "root" },
		"nested shares": func(s *State) {
			x := s.Shares[0]
			x.ID, x.Name, x.Dir = "n-1", "N", "shares/Photos/in"
			s.Shares = append(s.Shares, x)
		},
		"option in exclude":      func(s *State) { s.Shares[0].Bin.Exclude = []string{"a\nb"} },
		"unit injection by id":   func(s *State) { s.Disks[0].ID = "a/../b" },
		"unit injection by uuid": func(s *State) { s.Disks[0].UUID = "a\nb" },
		"timer injection":        func(s *State) { s.Arrays[0].SyncAt = Schedule{Every: "daily", Time: "1\n"} },
		"rsync option as remote": func(s *State) {
			s.Tasks = []Task{{ID: "t-1", Name: "T", Tool: "rsync", Src: Endpoint{Share: "photos-1"}, Dst: Endpoint{Remote: "-e@x", Path: "/a"}}}
		},
		"task overlapping itself": func(s *State) {
			s.Tasks = []Task{{ID: "t-1", Name: "T", Tool: "rsync", Src: Endpoint{Share: "photos-1"}, Dst: Endpoint{Share: "photos-1", Path: "a"}}}
		},
	} {
		s := sampleState()
		change(s)
		if s.validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestGeneratedConfig(t *testing.T) {
	s := sampleState()
	on, off := map[string]bool{"photos-1": true}, map[string]bool{}
	smb := smbConfig(s, on)
	for _, w := range []string{"[Photos]", "path = /srv/xnas/disks/media-1/shares/Photos", "valid users = maria sam", "write list = maria\n", "guest ok = no", "recycle:repository = .xnas-bin/smb/%U"} {
		if !strings.Contains(smb, w) {
			t.Errorf("smb config lacks %q", w)
		}
	}
	if strings.Contains(smbConfig(s, off), "[Photos]") || strings.Contains(nfsConfig(s, off, 1, 1), "Photos") {
		t.Error("an offline share is still published")
	}
	nfs := nfsConfig(s, on, 990, 991)
	for _, w := range []string{`"/srv/xnas/disks/media-1/shares/Photos"`, "192.168.1.0/24(rw,", "10.0.0.5(ro,", "all_squash,anonuid=990,anongid=991", "mountpoint=/srv/xnas/disks/media-1"} {
		if !strings.Contains(nfs, w) {
			t.Errorf("exports lack %q", w)
		}
	}
	if u := poolUnit(&s.Pools[0], s); strings.Contains(u, "p-1") || !strings.Contains(u, "What=/srv/xnas/disks/d-1/pool:/srv/xnas/disks/d-2/pool") {
		t.Errorf("pool unit:\n%s", u)
	}
	sr := snapraidConfig(&s.Arrays[0], s)
	if !strings.Contains(sr, "data d1 /srv/xnas/disks/d-1/pool/") || strings.Contains(sr, poolsDir) || !strings.Contains(sr, "parity /srv/xnas/disks/p-1/snapraid.parity") {
		t.Errorf("snapraid config:\n%s", sr)
	}
	if e := unitEscape("/srv/xnas/disks/a-b"); e != `srv-xnas-disks-a\x2db` {
		t.Errorf("unit name %s", e)
	}
}

func testArea(t *testing.T) *area {
	t.Helper()
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return &area{Root: r, share: &Share{ID: "x"}, uid: os.Getuid(), gid: os.Getgid()}
}

func TestPaths(t *testing.T) {
	for in, want := range map[string]string{"": ".", "/": ".", "../../etc": "etc", "a/./b//c/": "a/b/c"} {
		if got, err := rel(in); err != nil || got != want {
			t.Errorf("rel(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{".xnas-bin/web", "a/../.xnas-bin", "x\x00y"} {
		if _, err := rel(in); err == nil {
			t.Errorf("rel(%q) accepted", in)
		}
	}
	for _, id := range []string{"web/../../x", "web", "smb/u", "/web/a", "web/a/b", "smb/../web/x"} {
		if _, _, err := binPath(id); err == nil {
			t.Errorf("binPath(%q) accepted", id)
		}
	}
}

func TestSymlinkCannotEscape(t *testing.T) {
	a := testArea(t)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("x"), 0o600)
	a.Symlink(secret, "link")
	a.Symlink(filepath.Dir(secret), "dir")
	if _, err := openRegular(a.Root, "link"); err == nil {
		t.Error("followed a symlink to a file")
	}
	if _, err := a.Open("dir/secret"); err == nil {
		t.Error("followed a symlink to a folder")
	}
}

func TestRecycleBin(t *testing.T) {
	a := testArea(t)
	a.MkdirAll("docs/sub", 0o755)
	a.WriteFile("docs/sub/a.txt", []byte("hello"), 0o644)
	old := time.Now().AddDate(-1, 0, 0)
	a.Chtimes("docs/sub/a.txt", old, old)
	if err := a.toBin("docs/sub", "admin"); err != nil {
		t.Fatal(err)
	}
	a.MkdirAll(binDir+"/smb/maria/x", 0o755)
	a.WriteFile(binDir+"/smb/maria/x/b.txt", []byte("bb"), 0o644)
	items, err := a.binItems()
	if err != nil || len(items) != 2 {
		t.Fatalf("%v %+v", err, items)
	}
	for _, i := range items {
		if i.Path != "docs/sub" && i.Path != "x/b.txt" {
			t.Errorf("original path lost: %+v", i)
		}
		if time.Since(i.Deleted) > time.Minute {
			t.Errorf("an old file would expire at once: %+v", i)
		}
		if err := a.purge(i.ID); err != nil {
			t.Error(err)
		}
	}
	if items, _ = a.binItems(); len(items) != 0 {
		t.Errorf("left after purge: %+v", items)
	}
}

func TestRetention(t *testing.T) {
	now := time.Now()
	items := []binItem{{ID: "new", Size: 1 << 30, Deleted: now}, {ID: "mid", Size: 1 << 30, Deleted: now.Add(-time.Hour)}, {ID: "old", Size: 1, Deleted: now.AddDate(0, 0, -31)}}
	ids := func(p BinPolicy) (s string) {
		for _, i := range expired(items, p, now) {
			s += i.ID + " "
		}
		return
	}
	if got := ids(BinPolicy{Days: 30}); got != "old " {
		t.Errorf("by age: %q", got)
	}
	if got := ids(BinPolicy{Days: 60, MaxGB: 1}); got != "mid old " {
		t.Errorf("by size: %q", got)
	}
}

func TestStoreRecovers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	st, err := loadStore(p)
	if err != nil {
		t.Fatal(err)
	}
	add := func(n string) error {
		return st.update(func(s *State) error { s.Users = append(s.Users, NasUser{Name: n}); return nil })
	}
	if err := add("one"); err != nil {
		t.Fatal(err)
	}
	if add("Bad Name") == nil || len(st.get().Users) != 1 {
		t.Error("an invalid change was stored")
	}
	add("two")
	os.WriteFile(p, []byte(`{"version":1,"us`), 0o600) // torn by a disk problem
	st, err = loadStore(p)
	if err != nil || len(st.get().Users) != 1 {
		t.Fatalf("no recovery from the backup: %v", err)
	}
	os.WriteFile(p, []byte("x"), 0o600)
	os.WriteFile(p+".bak", []byte("x"), 0o600)
	if _, err := loadStore(p); err == nil {
		t.Error("started with an empty registry although both copies are damaged")
	}
}

func TestDriftIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	g, p := loadGenerated(dir+"/g.json"), dir+"/x.conf"
	g.write(p, "one", 0o644)
	os.WriteFile(p, []byte("edited"), 0o644)
	if _, err := g.write(p, "two", 0o644); err == nil || len(g.drifted()) != 1 {
		t.Error("drift was not reported")
	}
	if b, _ := os.ReadFile(p); string(b) != "edited" {
		t.Error("a manual edit was overwritten")
	}
	g.reset()
	g.write(p, "two", 0o644)
	if b, _ := os.ReadFile(p); string(b) != "two" {
		t.Error("the managed version did not return")
	}
}

func TestJobsSerialise(t *testing.T) {
	js := newJobs(filepath.Join(t.TempDir(), "j.json"))
	hold := make(chan struct{})
	if _, err := js.start("a", "first", true, []string{"array:1"}, func(ctx context.Context, j *Job) error { <-hold; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := js.start("a", "second", true, []string{"array:1"}, nil); err == nil {
		t.Error("two jobs run on the same array")
	}
	close(hold)
	js.wait(time.Second)
	if js.all()[0].State != "done" {
		t.Errorf("%+v", js.all()[0])
	}
}

func TestPasswords(t *testing.T) {
	h, err := hashPassword("correct horse")
	if err != nil || !verifyPassword(h, "correct horse") || verifyPassword(h, "wrong") || verifyPassword("", "") {
		t.Error("password verification is broken")
	}
}

func TestEveryRouteNeedsASession(t *testing.T) {
	st, _ := loadStore(filepath.Join(t.TempDir(), "s.json"))
	c := &Core{st: st, auth: newAuth(st), jobs: newJobs(filepath.Join(t.TempDir(), "j")), docker: newDocker(), met: newMetrics()}
	h := c.routes()
	src, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(src), "\n") {
		_, rest, ok := strings.Cut(l, `("`)
		if !ok || !strings.Contains(rest, `"`) {
			continue
		}
		pat := rest[:strings.Index(rest, `"`)]
		method, path, ok := strings.Cut(pat, " ")
		if !ok || !strings.HasPrefix(path, "/") {
			continue
		}
		switch path {
		case "/api/session", "/api/login", "/api/logout", "/api/setup":
			continue
		}
		for _, s := range []string{"{id}", "{name}", "{unit}", "{action}", "{kind}", "{what}"} {
			path = strings.ReplaceAll(path, s, "x")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("{}")))
		want := 401
		if strings.HasPrefix(path, "/local/") {
			want = 403
		}
		if w.Code != want {
			t.Errorf("%s %s answered %d without a session", method, path, w.Code)
		}
		n++
	}
	if n < 60 {
		t.Errorf("only %d routes checked", n)
	}
}

func TestLoginThrottle(t *testing.T) {
	st, _ := loadStore(filepath.Join(t.TempDir(), "s.json"))
	a := newAuth(st)
	for range 5 {
		a.failed("ip:1")
	}
	if a.blocked("ip:1") == 0 || a.blocked("ip:2") != 0 {
		t.Error("throttling does not work per address")
	}
}

func TestParsers(t *testing.T) {
	if m := parseDiff("  10 equal\n   2 added\n 101 removed\n   0 updated\nThere are differences!\n"); m["removed"] != 101 || m["added"] != 2 {
		t.Errorf("diff: %v", m)
	}
	s := parseSmart(`{"smart_status":{"passed":false},"temperature":{"current":41},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":8}}]}}`)
	if s.State != "failing" || s.Temp != 41 || s.Realloc != 8 {
		t.Errorf("smart: %+v", s)
	}
	ms := parseMounts("36 35 8:17 / /srv/a\\040b rw,noatime shared:1 - ext4 /dev/sdb1 rw\n")
	if len(ms) != 1 || ms[0].Point != "/srv/a b" || ms[0].Source != "/dev/sdb1" || ms[0].MajMin != "8:17" {
		t.Errorf("mounts: %+v", ms)
	}
	var b bytes.Buffer
	demux(&b, strings.NewReader("\x01\x00\x00\x00\x00\x00\x00\x03abc\x02\x00\x00\x00\x00\x00\x00\x01d"))
	if b.String() != "abcd" {
		t.Errorf("docker logs: %q", b.String())
	}
}

func TestEmptyListsAreNotNull(t *testing.T) {
	var b bytes.Buffer
	v := deviceView{Block: sampleScan(t)[2]}
	if err := encode(&b, map[string]any{"d": v, "s": State{}}); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"blockers":[]`, `"disks":[]`, `"serial":"S3"`} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("%s missing in %s", w, b.String())
		}
	}
}
