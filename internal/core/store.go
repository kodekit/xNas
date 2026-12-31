package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const stateVersion = 1

// State is the registry: every resource xNas owns. It never holds runtime status.
type State struct {
	Version  int       `json:"version"`
	Admins   []Admin   `json:"admins"`
	Disks    []Disk    `json:"disks"`
	Pools    []Pool    `json:"pools"`
	Arrays   []Array   `json:"arrays"`
	Shares   []Share   `json:"shares"`
	Users    []NasUser `json:"users"`
	Tasks    []Task    `json:"tasks"`
	Settings Settings  `json:"settings"`
}

type Admin struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

type Settings struct {
	BackupDisk string `json:"backupDisk"` // optional disk that receives a second copy of the config backup
}

const (
	RoleStandalone = "standalone"
	RoleData       = "data"
	RoleParity     = "parity"
)

type Disk struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	UUID     string    `json:"uuid"`
	PartUUID string    `json:"partuuid"`
	FSType   string    `json:"fstype"`
	Serial   string    `json:"serial"`
	WWN      string    `json:"wwn"`
	Model    string    `json:"model"`
	Size     int64     `json:"size"` // filesystem partition size in bytes
	Role     string    `json:"role"`
	Detached bool      `json:"detached"` // the administrator unmounted it on purpose
	Created  time.Time `json:"created"`
}

type Pool struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Disks    []string `json:"disks"`
	MinFree  int64    `json:"minFree"`
	Detached bool     `json:"detached"`
}

type ArrayData struct {
	Name string `json:"name"` // stable SnapRAID data name, never reused
	Disk string `json:"disk"`
}

type Array struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	PoolID      string      `json:"poolId"`
	Data        []ArrayData `json:"data"`
	Parity      []string    `json:"parity"`
	MaxRemoved  int         `json:"maxRemoved"` // a scheduled sync stops above this many removed files
	SyncAt      Schedule    `json:"syncAt"`
	ScrubAt     Schedule    `json:"scrubAt"`
	LastSync    time.Time   `json:"lastSync"`
	LastScrub   time.Time   `json:"lastScrub"`
	LastProblem string      `json:"lastProblem"`
}

type ShareUser struct {
	Name  string `json:"name"`
	Write bool   `json:"write"`
}

type NFSClient struct {
	Net   string `json:"net"`
	Write bool   `json:"write"`
}

type Share struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Desc    string      `json:"desc"`
	Backing string      `json:"backing"` // disk or pool ID
	Dir     string      `json:"dir"`     // path relative to the backing mount
	SMB     bool        `json:"smb"`
	Users   []ShareUser `json:"users"`
	NFS     bool        `json:"nfs"`
	Clients []NFSClient `json:"clients"`
	Bin     BinPolicy   `json:"bin"`
}

type BinPolicy struct {
	Enabled bool     `json:"enabled"`
	Days    int      `json:"days"`
	MaxGB   int      `json:"maxGB"` // 0 means no size limit
	Exclude []string `json:"exclude"`
}

type NasUser struct {
	Name          string `json:"name"`
	Desc          string `json:"desc"`
	NeedsPassword bool   `json:"needsPassword"`
}

type Schedule struct {
	Every string `json:"every"` // off, hourly, daily, weekly
	Time  string `json:"time"`  // HH:MM
	Day   string `json:"day"`   // Mon..Sun for weekly
}

type Endpoint struct {
	Share  string `json:"share"` // share ID, empty for remote
	Path   string `json:"path"`
	Remote string `json:"remote"` // rsync user@host or rclone remote name
}

type Task struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Tool       string    `json:"tool"` // rsync or rclone
	Src        Endpoint  `json:"src"`
	Dst        Endpoint  `json:"dst"`
	Mirror     bool      `json:"mirror"`
	Schedule   Schedule  `json:"schedule"`
	LastRun    time.Time `json:"lastRun"`
	LastOK     bool      `json:"lastOK"`
	LastDetail string    `json:"lastDetail"`
}

// ---- lookups ----

func (s *State) disk(id string) *Disk {
	for i := range s.Disks {
		if s.Disks[i].ID == id {
			return &s.Disks[i]
		}
	}
	return nil
}
func (s *State) pool(id string) *Pool {
	for i := range s.Pools {
		if s.Pools[i].ID == id {
			return &s.Pools[i]
		}
	}
	return nil
}
func (s *State) array(id string) *Array {
	for i := range s.Arrays {
		if s.Arrays[i].ID == id {
			return &s.Arrays[i]
		}
	}
	return nil
}
func (s *State) share(id string) *Share {
	for i := range s.Shares {
		if s.Shares[i].ID == id {
			return &s.Shares[i]
		}
	}
	return nil
}
func (s *State) user(name string) *NasUser {
	for i := range s.Users {
		if s.Users[i].Name == name {
			return &s.Users[i]
		}
	}
	return nil
}
func (s *State) task(id string) *Task {
	for i := range s.Tasks {
		if s.Tasks[i].ID == id {
			return &s.Tasks[i]
		}
	}
	return nil
}

func (s *State) sharesOn(backing string) (names []string) {
	for _, sh := range s.Shares {
		if sh.Backing == backing {
			names = append(names, sh.Name)
		}
	}
	return
}

func (s *State) poolOf(disk string) *Pool {
	for i := range s.Pools {
		for _, d := range s.Pools[i].Disks {
			if d == disk {
				return &s.Pools[i]
			}
		}
	}
	return nil
}

func (s *State) arrayOf(disk string) *Array {
	for i := range s.Arrays {
		for _, d := range s.Arrays[i].Data {
			if d.Disk == disk {
				return &s.Arrays[i]
			}
		}
		for _, d := range s.Arrays[i].Parity {
			if d == disk {
				return &s.Arrays[i]
			}
		}
	}
	return nil
}

func (d *Disk) mount() string { return filepath.Join(disksDir, d.ID) }
func (p *Pool) mount() string { return filepath.Join(poolsDir, p.ID) }

// backingMount returns the mount point that must be live for a share to be served.
func (s *State) backingMount(id string) string {
	if d := s.disk(id); d != nil {
		return d.mount()
	}
	if p := s.pool(id); p != nil {
		return p.mount()
	}
	return ""
}

func (s *State) sharePath(sh *Share) string {
	return filepath.Join(s.backingMount(sh.Backing), sh.Dir)
}

// ---- validation ----
// Everything that reaches a root-owned config file is validated here, on every
// write, including restored backups.

var (
	reID       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	reName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)
	reUser     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)
	reUUID     = regexp.MustCompile(`^[0-9A-Fa-f-]{4,64}$`)
	reDataName = regexp.MustCompile(`^d[0-9]{1,3}$`)
	reTime     = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	reHost     = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31}@)([A-Za-z0-9][A-Za-z0-9.-]{0,252})$`)
	reRemote   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_ .+@-]{0,63}$`)
	reExclude  = regexp.MustCompile(`^[A-Za-z0-9 ._~$*?@#+=-]{1,64}$`)
)

var reservedShares = map[string]bool{"global": true, "homes": true, "printers": true, "print$": true, "ipc$": true}

func plainText(s string, n int) bool {
	if len(s) > n {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0xFFFD {
			return false
		}
	}
	return true
}

// cleanDir accepts a relative directory that is safe in smb.conf, exports and unit files.
func cleanDir(p string) (string, error) {
	c := path.Clean("/" + p)[1:]
	if c == "" {
		return "", errors.New("a folder is required; the top of a disk cannot be shared")
	}
	if len(c) > 512 || !plainText(c, 512) || strings.ContainsAny(c, "\"\\%`$;#:*?<>|") {
		return "", errors.New("the folder path contains characters that are not supported")
	}
	for _, part := range strings.Split(c, "/") {
		if part == binDir || strings.HasSuffix(part, " ") || strings.HasPrefix(part, " ") {
			return "", errors.New("the folder path is not supported")
		}
	}
	return c, nil
}

func (sc *Schedule) check() error {
	switch sc.Every {
	case "", "off":
		*sc = Schedule{Every: "off"}
		return nil
	case "hourly":
		sc.Time, sc.Day = "", ""
		return nil
	case "daily", "weekly":
		if !reTime.MatchString(sc.Time) {
			return errors.New("schedule time must look like 03:30")
		}
		if sc.Every == "weekly" {
			switch sc.Day {
			case "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun":
			default:
				return errors.New("choose a weekday")
			}
		} else {
			sc.Day = ""
		}
		return nil
	}
	return errors.New("unknown schedule")
}

func (s *State) validate() error {
	ids := map[string]bool{}
	id := func(v string) error {
		if !reID.MatchString(v) {
			return fmt.Errorf("invalid id %q", v)
		}
		if ids[v] {
			return fmt.Errorf("duplicate id %q", v)
		}
		ids[v] = true
		return nil
	}
	for _, a := range s.Admins {
		if !reUser.MatchString(a.Name) {
			return fmt.Errorf("invalid administrator name %q", a.Name)
		}
	}
	uuids := map[string]bool{}
	for i := range s.Disks {
		d := &s.Disks[i]
		if err := id(d.ID); err != nil {
			return err
		}
		if !reName.MatchString(d.Name) {
			return fmt.Errorf("invalid disk name %q", d.Name)
		}
		if !reUUID.MatchString(d.UUID) || uuids[strings.ToLower(d.UUID)] {
			return fmt.Errorf("disk %s has an invalid or duplicate UUID", d.Name)
		}
		uuids[strings.ToLower(d.UUID)] = true
		if d.PartUUID != "" && !reUUID.MatchString(d.PartUUID) {
			return fmt.Errorf("disk %s has an invalid PARTUUID", d.Name)
		}
		if d.FSType != "ext4" && d.FSType != "btrfs" {
			return fmt.Errorf("disk %s: filesystem %q is not supported", d.Name, d.FSType)
		}
		if d.Role != RoleStandalone && d.Role != RoleData && d.Role != RoleParity {
			return fmt.Errorf("disk %s has an unknown role", d.Name)
		}
		if !plainText(d.Serial+d.WWN+d.Model, 512) {
			return fmt.Errorf("disk %s has invalid hardware details", d.Name)
		}
	}
	owner := map[string]string{}
	names := map[string]bool{}
	for i := range s.Pools {
		p := &s.Pools[i]
		if err := id(p.ID); err != nil {
			return err
		}
		if !reName.MatchString(p.Name) || names[p.Name] {
			return fmt.Errorf("pool name %q is invalid or already used", p.Name)
		}
		names[p.Name] = true
		if len(p.Disks) == 0 {
			return fmt.Errorf("pool %s has no disks", p.Name)
		}
		for _, did := range p.Disks {
			d := s.disk(did)
			if d == nil || d.Role != RoleData {
				return fmt.Errorf("pool %s may only use disks with the pool data role", p.Name)
			}
			if owner[did] != "" {
				return fmt.Errorf("disk %s is already in a pool", d.Name)
			}
			owner[did] = p.ID
		}
	}
	inArray := map[string]bool{}
	for i := range s.Arrays {
		a := &s.Arrays[i]
		if err := id(a.ID); err != nil {
			return err
		}
		if !reName.MatchString(a.Name) {
			return fmt.Errorf("invalid array name %q", a.Name)
		}
		if s.pool(a.PoolID) == nil {
			return fmt.Errorf("array %s has no pool", a.Name)
		}
		if err := errors.Join(a.SyncAt.check(), a.ScrubAt.check()); err != nil {
			return err
		}
		var largest int64
		dn := map[string]bool{}
		for _, m := range a.Data {
			d := s.disk(m.Disk)
			if d == nil || d.Role != RoleData || inArray[m.Disk] || owner[m.Disk] != a.PoolID {
				return fmt.Errorf("array %s: data disks must belong to its pool", a.Name)
			}
			if !reDataName.MatchString(m.Name) || dn[m.Name] {
				return fmt.Errorf("array %s has invalid data names", a.Name)
			}
			dn[m.Name], inArray[m.Disk] = true, true
			largest = max(largest, d.Size)
		}
		if len(a.Data) == 0 {
			return fmt.Errorf("array %s has no data disks", a.Name)
		}
		if need := (len(a.Data)-1)/4 + 1; len(a.Parity) < min(need, 2) || len(a.Parity) > 2 {
			return fmt.Errorf("%d data disks need %d parity disk(s); at most 2 are supported", len(a.Data), min(need, 2))
		}
		for _, did := range a.Parity {
			d := s.disk(did)
			if d == nil || d.Role != RoleParity || inArray[did] {
				return fmt.Errorf("array %s: parity disks must have the parity role", a.Name)
			}
			inArray[did] = true
			if d.Size < largest {
				return fmt.Errorf("parity disk %s is smaller than the largest data disk", d.Name)
			}
			if d.FSType == "ext4" && largest > 16<<40 {
				return fmt.Errorf("parity disk %s must use Btrfs: ext4 files are limited to 16 TB", d.Name)
			}
		}
	}
	users := map[string]bool{}
	for _, u := range s.Users {
		if !reUser.MatchString(u.Name) || users[u.Name] || !plainText(u.Desc, 80) || strings.ContainsAny(u.Desc, ":,") {
			return fmt.Errorf("user %q is invalid or already exists", u.Name)
		}
		users[u.Name] = true
	}
	snames := map[string]bool{}
	for i := range s.Shares {
		sh := &s.Shares[i]
		if err := id(sh.ID); err != nil {
			return err
		}
		ln := strings.ToLower(sh.Name)
		if !reName.MatchString(sh.Name) || strings.HasSuffix(sh.Name, " ") || reservedShares[ln] || snames[ln] {
			return fmt.Errorf("share name %q is invalid or already used", sh.Name)
		}
		snames[ln] = true
		if !plainText(sh.Desc, 120) || strings.ContainsAny(sh.Desc, "%\\") {
			return errors.New("the share description contains unsupported characters")
		}
		if d := s.disk(sh.Backing); d != nil {
			if d.Role != RoleStandalone {
				return fmt.Errorf("disk %s belongs to pooled storage and cannot be shared directly", d.Name)
			}
		} else if s.pool(sh.Backing) == nil {
			return fmt.Errorf("share %s has no storage", sh.Name)
		}
		dir, err := cleanDir(sh.Dir)
		if err != nil {
			return err
		}
		sh.Dir = dir
		for j := range s.Shares[:i] {
			o := &s.Shares[j]
			if o.Backing == sh.Backing && (o.Dir == dir || strings.HasPrefix(o.Dir+"/", dir+"/") || strings.HasPrefix(dir+"/", o.Dir+"/")) {
				return fmt.Errorf("the folder overlaps with share %s", o.Name)
			}
		}
		if sh.SMB && len(sh.Users) == 0 {
			return errors.New("SMB needs at least one user; guest access is not supported")
		}
		seen := map[string]bool{}
		for _, u := range sh.Users {
			if !users[u.Name] || seen[u.Name] {
				return fmt.Errorf("share %s refers to an unknown or repeated user %q", sh.Name, u.Name)
			}
			seen[u.Name] = true
		}
		if sh.NFS && len(sh.Clients) == 0 {
			return errors.New("NFS needs at least one allowed client address or network")
		}
		for j := range sh.Clients {
			n, err := cleanNet(sh.Clients[j].Net)
			if err != nil {
				return err
			}
			sh.Clients[j].Net = n
		}
		if sh.Bin.Days < 1 || sh.Bin.Days > 3650 || sh.Bin.MaxGB < 0 || sh.Bin.MaxGB > 1<<20 {
			return errors.New("recycle bin retention must be between 1 and 3650 days")
		}
		for _, e := range sh.Bin.Exclude {
			if !reExclude.MatchString(e) {
				return fmt.Errorf("recycle bin exclusion %q is not supported", e)
			}
		}
	}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if err := id(t.ID); err != nil {
			return err
		}
		if err := s.validateTask(t); err != nil {
			return err
		}
	}
	if s.Settings.BackupDisk != "" {
		if d := s.disk(s.Settings.BackupDisk); d == nil || d.Role != RoleStandalone {
			return errors.New("the backup copy needs a standalone disk")
		}
	}
	return nil
}

func cleanNet(v string) (string, error) {
	v = strings.TrimSpace(v)
	if a, err := netip.ParseAddr(v); err == nil && a.Zone() == "" && !a.IsUnspecified() {
		return a.String(), nil
	}
	p, err := netip.ParsePrefix(v)
	if err != nil || p.Addr().Zone() != "" {
		return "", fmt.Errorf("%q is not an IP address or network such as 192.168.1.0/24", v)
	}
	if p.Bits() == 0 {
		return "", errors.New("exporting to every address is not allowed")
	}
	return p.Masked().String(), nil
}

// ---- persistence ----

type store struct {
	mu   sync.Mutex
	rw   sync.RWMutex
	cur  *State
	path string
}

func loadStore(p string) (*store, error) {
	st := &store{path: p}
	read := func(f string) (*State, error) {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var s State
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, err
		}
		if s.Version > stateVersion {
			return nil, fmt.Errorf("registry version %d is newer than this xNas", s.Version)
		}
		return &s, s.validate()
	}
	s, err := read(p)
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Stat(p + ".bak"); e == nil {
			s, err = read(p + ".bak")
		} else {
			s, err = &State{Version: stateVersion}, nil
		}
	} else if err != nil {
		// Never start with a guess: fall back to the previous complete version only.
		if b, e := read(p + ".bak"); e == nil {
			os.Rename(p, p+".corrupt-"+time.Now().Format("20060102-150405"))
			s, err = b, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("registry %s: %w", p, err)
	}
	st.cur = s
	return st, nil
}

// get returns the current snapshot. Callers must treat it as read-only.
func (st *store) get() *State {
	st.rw.RLock()
	defer st.rw.RUnlock()
	return st.cur
}

func (s *State) clone() *State {
	b, _ := json.Marshal(s)
	var n State
	json.Unmarshal(b, &n)
	return &n
}

// update applies fn to a copy, validates it and saves it before it becomes visible.
func (st *store) update(fn func(*State) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := st.get().clone()
	if err := fn(n); err != nil {
		return err
	}
	if err := n.validate(); err != nil {
		return bad("%s", err.Error())
	}
	b, err := json.MarshalIndent(n, "", " ")
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(st.path); err == nil {
		if err := writeAtomic(st.path+".bak", old, 0o600); err != nil {
			return err
		}
	}
	if err := writeAtomic(st.path, b, 0o600); err != nil {
		return err
	}
	st.rw.Lock()
	st.cur = n
	st.rw.Unlock()
	return nil
}

func writeAtomic(p string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(p)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func hashHex(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

func newID(name string) string {
	s := strings.Trim(reSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > 24 {
		s = strings.Trim(s[:24], "-")
	}
	if s == "" {
		s = "x"
	}
	return s + "-" + randHex(3)
}
