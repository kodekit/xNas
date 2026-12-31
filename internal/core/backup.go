package core

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Backup holds configuration and identities only: no file contents, passwords,
// rclone secrets or SSH keys.
type Backup struct {
	Kind    string            `json:"kind"`
	Created time.Time         `json:"created"`
	State   *State            `json:"state"`
	Stacks  map[string]string `json:"stacks"`
}

const backupKind = "xnas-config-1"

func (c *Core) makeBackup() ([]byte, error) {
	s := c.st.get().clone()
	s.Admins = nil
	b := Backup{Kind: backupKind, Created: time.Now(), State: s, Stacks: map[string]string{}}
	files, _ := filepath.Glob(stateDir + "/stacks/*/compose.yaml")
	for _, f := range files {
		if t, err := os.ReadFile(f); err == nil {
			b.Stacks[filepath.Base(filepath.Dir(f))] = string(t)
		}
	}
	var out bytes.Buffer
	err := encode(&out, b)
	return out.Bytes(), err
}

func (c *Core) writeBackup() (string, error) {
	b, err := c.makeBackup()
	if err != nil {
		return "", err
	}
	name := "xnas-" + time.Now().Format("20060102-150405") + ".json"
	dir := stateDir + "/backups"
	if err := writeAtomic(dir+"/"+name, b, 0o600); err != nil {
		return "", err
	}
	files, _ := filepath.Glob(dir + "/xnas-*.json")
	slices.Sort(files)
	for len(files) > 14 {
		os.Remove(files[0])
		files = files[1:]
	}
	s := c.st.get()
	if d := s.disk(s.Settings.BackupDisk); d != nil {
		root, err := openMount(d.mount())
		if err != nil {
			return name, errors.New("the second copy was not written: disk " + d.Name + " is not available")
		}
		defer root.Close()
		if err := root.Mkdir(".xnas-config", 0o700); err != nil && !os.IsExist(err) {
			return name, err
		}
		// One file per weekday keeps a bounded history without extra bookkeeping.
		return name, root.WriteFile(".xnas-config/xnas-"+time.Now().Format("Mon")+".json", b, 0o600)
	}
	return name, nil
}

func (c *Core) backupNow(r *http.Request) (any, error) {
	n, err := c.writeBackup()
	return map[string]string{"name": n}, err
}

var reBackup = regexp.MustCompile(`^xnas-[0-9]{8}-[0-9]{6}\.json$`)

func (c *Core) backupDownload(w http.ResponseWriter, r *http.Request) error {
	n := r.PathValue("name")
	if !reBackup.MatchString(n) {
		return errNotFound
	}
	b, err := os.ReadFile(stateDir + "/backups/" + n)
	if err != nil {
		return errNotFound
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", attachment(n))
	w.Write(b)
	return nil
}

// restoreBackup replaces the registry. Disks are matched by identity as usual, so
// a restore never formats anything and never mounts an unverified disk.
func (c *Core) restoreBackup(r *http.Request, in Backup) (any, error) {
	if in.Kind != backupKind || in.State == nil {
		return nil, bad("this is not an xNas configuration backup")
	}
	if in.State.Version > stateVersion {
		return nil, conflict("the backup was made by a newer version of xNas")
	}
	for n := range in.Stacks {
		if !reStack.MatchString(n) {
			return nil, bad("invalid stack name in the backup")
		}
	}
	in.State.Admins = nil
	if err := in.State.validate(); err != nil {
		return nil, bad("the backup is not valid: %v", err)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	for _, j := range c.jobs.all() {
		if j.State == "running" {
			return nil, conflict("wait for running jobs to finish")
		}
	}
	old := c.st.get()
	for _, d := range old.Disks { // storage in use must not vanish from the registry
		if n := in.State.disk(d.ID); n == nil || n.UUID != d.UUID {
			if _, ok := mountAt(d.mount()); ok {
				return nil, conflict("disk %s is mounted but not in the backup; detach it first", d.Name)
			}
		}
	}
	for _, p := range old.Pools {
		if n := in.State.pool(p.ID); n == nil || !slices.Equal(n.Disks, p.Disks) {
			if _, ok := mountAt(p.mount()); ok {
				return nil, conflict("pool %s is mounted but differs in the backup; detach it first", p.Name)
			}
		}
	}
	if _, err := c.writeBackup(); err != nil {
		return nil, err
	}
	for _, u := range in.State.Users {
		if err := ensureAccount(u.Name); err != nil {
			return nil, err
		}
	}
	err := c.st.update(func(s *State) error {
		admins := s.Admins
		for i := range in.State.Users {
			u := &in.State.Users[i]
			u.NeedsPassword = s.user(u.Name) == nil // existing accounts keep their password
		}
		*s = *in.State
		s.Admins, s.Version = admins, stateVersion
		return nil
	})
	if err != nil {
		return nil, err
	}
	for n, t := range in.Stacks {
		f, _ := stackFile(n)
		if _, err := os.Stat(f); err == nil {
			continue // never overwrite a stack that exists
		}
		os.MkdirAll(filepath.Dir(f), 0o700)
		if err := writeAtomic(f, []byte(t), 0o600); err != nil {
			return nil, err
		}
	}
	c.reconcileLocked()
	return nil, nil
}

func (c *Core) saveSettings(r *http.Request, in Settings) (any, error) {
	return nil, c.st.update(func(s *State) error { s.Settings = in; return nil })
}
