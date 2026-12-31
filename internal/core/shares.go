package core

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"strings"
	"time"
)

const (
	smbMain    = "/etc/samba/smb.conf"
	smbShares  = etcDir + "/samba/shares.conf"
	nfsExports = "/etc/exports.d/xnas.exports"
	smbInclude = "include = " + smbShares
)

func smbConfig(s *State, live map[string]bool) string {
	var b strings.Builder
	b.WriteString(`# Managed by xNas. Manual changes are reported, not overwritten.
[global]
   server min protocol = SMB3_00
   map to guest = Never
   restrict anonymous = 2
   usershare max shares = 0
   # PAM sessions would apply the login umask and break shared write access.
   obey pam restrictions = no
   load printers = no
   disable spoolss = yes
   wide links = no
   server multi channel support = yes
   fruit:metadata = stream
   fruit:model = MacSamba
   fruit:posix_rename = yes
   fruit:nfs_aces = no
   fruit:delete_empty_adfiles = yes
   fruit:wipe_intentionally_left_blank_rfork = yes
`)
	// The stock Debian config publishes home folders; NAS accounts have none.
	b.WriteString("\n[homes]\n   available = no\n   browseable = no\n")
	for i := range s.Shares {
		sh := &s.Shares[i]
		if !sh.SMB || !live[sh.ID] {
			continue
		}
		var all, rw []string
		for _, u := range sh.Users {
			all = append(all, u.Name)
			if u.Write {
				rw = append(rw, u.Name)
			}
		}
		vfs := "catia fruit streams_xattr"
		if sh.Bin.Enabled {
			vfs += " recycle"
		}
		fmt.Fprintf(&b, `
[%s]
   comment = %s
   path = %s
   available = yes
   browseable = yes
   guest ok = no
   valid users = %s
   read only = yes
   write list = %s
   force group = %s
   create mask = 0660
   force create mode = 0660
   directory mask = 2770
   force directory mode = 2770
   veto files = /%s/.xnas-upload-*/
   vfs objects = %s
`, sh.Name, sh.Desc, s.sharePath(sh), strings.Join(all, " "), strings.Join(rw, " "), shareUser, oldBinDir, vfs)
		if sh.Bin.Enabled {
			fmt.Fprintf(&b, `   recycle:repository = %s/%%U
   recycle:exclude_dir = %s
   recycle:directory_mode = 2770
   recycle:keeptree = yes
   recycle:versions = yes
   recycle:touch = yes
   recycle:exclude = %s
`, binDir, binDir, strings.Join(sh.Bin.Exclude, ", "))
		}
	}
	return b.String()
}

func nfsConfig(s *State, live map[string]bool, uid, gid int) string {
	var b strings.Builder
	b.WriteString("# Managed by xNas. Manual changes are reported, not overwritten.\n")
	for i := range s.Shares {
		sh := &s.Shares[i]
		if !sh.NFS || !live[sh.ID] {
			continue
		}
		h := hashHex(sh.ID)
		fsid := fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:32])
		fmt.Fprintf(&b, "\"%s\"", s.sharePath(sh))
		for _, cl := range sh.Clients {
			mode := "ro"
			if cl.Write {
				mode = "rw"
			}
			fmt.Fprintf(&b, " %s(%s,sync,no_subtree_check,all_squash,anonuid=%d,anongid=%d,mountpoint=%s,fsid=%s)", cl.Net, mode, uid, gid, s.backingMount(sh.Backing), fsid)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func unitActive(u string) bool {
	_, err := run("systemctl", "is-active", "--quiet", u)
	return err == nil
}

func (c *Core) applySamba(s *State, live map[string]bool) error {
	any := false
	for _, sh := range s.Shares {
		any = any || sh.SMB
	}
	if !hasBin("testparm") {
		if any {
			return errors.New("samba is not installed")
		}
		return nil
	}
	want := smbConfig(s, live)
	main, err := os.ReadFile(smbMain)
	if err != nil {
		return err
	}
	linked := strings.Contains(string(main), "\n"+smbInclude+"\n")
	if cur, err := os.ReadFile(smbShares); err == nil && string(cur) == want && linked {
		c.gen.write(smbShares, want, 0o644)
		return c.wantService("smbd", any)
	}
	if !linked && !any {
		return nil // leave Samba alone until the first SMB share exists
	}
	// Validate the complete candidate before touching the working configuration.
	base := string(main)
	if !linked {
		base = strings.TrimRight(base, "\n") + "\n\n# Added by xNas\n" + smbInclude + "\n"
	}
	cand, test := etcDir+"/samba/.candidate.conf", etcDir+"/samba/.test.conf"
	defer os.Remove(cand)
	defer os.Remove(test)
	if err := errors.Join(
		os.WriteFile(cand, []byte(want), 0o600),
		os.WriteFile(test, []byte(strings.Replace(base, "\n"+smbInclude+"\n", "\ninclude = "+cand+"\n", 1)), 0o600)); err != nil {
		return err
	}
	out, err := run("testparm", "-s", test)
	if err != nil {
		return fmt.Errorf("the new Samba configuration was rejected and not applied: %w", err)
	}
	for i := range s.Shares {
		if sh := &s.Shares[i]; sh.SMB && live[sh.ID] && !strings.Contains(out, "["+sh.Name+"]") {
			return fmt.Errorf("the new Samba configuration lost share %s and was not applied", sh.Name)
		}
	}
	if _, err := c.gen.write(smbShares, want, 0o644); err != nil {
		return err
	}
	if !linked {
		if _, err := os.Stat(smbMain + ".before-xnas"); os.IsNotExist(err) {
			if err := writeAtomic(smbMain+".before-xnas", main, 0o644); err != nil {
				return err
			}
		}
		if err := writeAtomic(smbMain, []byte(base), 0o644); err != nil {
			return err
		}
	}
	if unitActive("smbd") {
		if _, err := run("smbcontrol", "smbd", "reload-config"); err != nil {
			return err
		}
	}
	return c.wantService("smbd", any)
}

func (c *Core) applyNFS(s *State, live map[string]bool) error {
	any := false
	for _, sh := range s.Shares {
		any = any || sh.NFS
	}
	if !hasBin("exportfs") {
		if any {
			return errors.New("the NFS server is not installed")
		}
		return nil
	}
	old, _ := os.ReadFile(nfsExports)
	if len(old) == 0 && !any {
		return nil
	}
	changed, err := c.gen.write(nfsExports, nfsConfig(s, live, c.uid, c.gid), 0o644)
	if err != nil {
		return err
	}
	if changed && unitActive("nfs-server") {
		if _, err := run("exportfs", "-ra"); err != nil {
			// Put the last working exports back so other shares keep running.
			c.gen.write(nfsExports, string(old), 0o644)
			run("exportfs", "-ra")
			return fmt.Errorf("the new NFS exports were rejected: %w", err)
		}
	}
	return c.wantService("nfs-server", any)
}

// wantService starts a file service once it is needed. A service that an
// administrator stopped stays stopped until the next start of xNas.
func (c *Core) wantService(unit string, needed bool) error {
	if !needed {
		return nil
	}
	if _, err := os.Stat("/run/xnas/stopped-" + unit); err == nil || unitActive(unit) {
		return nil
	}
	run("systemctl", "enable", unit)
	// Do not wait: at boot these units are ordered after xNas itself.
	_, err := run("systemctl", "start", "--no-block", unit)
	return err
}

// ---- API ----

type shareView struct {
	Share
	Path   string `json:"path"`
	Online bool   `json:"online"`
	Where  string `json:"where"`
	Pooled bool   `json:"pooled"`
}

func (c *Core) shareViews() []shareView {
	s, rt := c.st.get(), c.runtime()
	out := []shareView{}
	for _, sh := range s.Shares {
		v := shareView{Share: sh, Path: s.sharePath(&sh), Online: rt.Shares[sh.ID]}
		if d := s.disk(sh.Backing); d != nil {
			v.Where = d.Name
		} else if p := s.pool(sh.Backing); p != nil {
			v.Where, v.Pooled = p.Name, true
		}
		out = append(out, v)
	}
	return out
}

func (c *Core) listShares(r *http.Request) (any, error) {
	return map[string]any{"shares": c.shareViews(), "uid": c.uid, "gid": c.gid, "errors": c.runtime().Errors}, nil
}

func (c *Core) saveShare(r *http.Request, in Share) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	id := r.PathValue("id")
	in.Name, in.Desc = strings.TrimSpace(in.Name), strings.TrimSpace(in.Desc)
	if in.Bin.Days == 0 {
		in.Bin.Days = 30
	}
	s := c.st.get()
	if id == "" {
		in.ID = newID(in.Name)
		if in.Dir == "" {
			if !reName.MatchString(in.Name) {
				return nil, bad("use letters, digits, spaces, . _ or - in the share name")
			}
			in.Dir = "shares/" + in.Name
			if s.pool(in.Backing) != nil {
				in.Dir = in.Name
			}
		}
	} else {
		old := s.share(id)
		if old == nil {
			return nil, errNotFound
		}
		in.ID, in.Backing, in.Dir = id, old.Backing, old.Dir // the data never moves on edit
	}
	if m := s.backingMount(in.Backing); m == "" {
		return nil, bad("choose where the share is stored")
	}
	rt := c.runtime()
	if !rt.Disks[in.Backing].Mounted && !rt.Pools[in.Backing].Mounted && id == "" {
		return nil, conflict("that storage is not available")
	}
	save := func(s *State) error {
		if id == "" {
			s.Shares = append(s.Shares, in)
			return nil
		}
		*s.share(id) = in
		return nil
	}
	// Dry run first, so that an invalid request does not create a folder.
	trial := s.clone()
	save(trial)
	if err := trial.validate(); err != nil {
		return nil, bad("%s", err.Error())
	}
	if id == "" {
		if err := c.makeShareDir(trial, trial.share(in.ID)); err != nil {
			return nil, err
		}
	}
	if err := c.st.update(save); err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if errs := c.runtime().Errors; errs["smb"]+errs["nfs"] != "" {
		return nil, conflict("saved, but not active: %s", strings.TrimSpace(errs["smb"]+" "+errs["nfs"]))
	}
	return in, nil
}

func (c *Core) makeShareDir(s *State, sh *Share) error {
	root, err := openMount(s.backingMount(sh.Backing))
	if err != nil {
		return err
	}
	defer root.Close()
	created := false
	if _, err := root.Lstat(sh.Dir); os.IsNotExist(err) {
		if err := root.MkdirAll(sh.Dir, 0o755); err != nil {
			return err
		}
		created = true
	}
	if err := c.checkShareDir(s, sh); err != nil {
		return err
	}
	if created {
		if err := errors.Join(root.Chown(sh.Dir, c.uid, c.gid), root.Chmod(sh.Dir, 0o770|os.ModeSetgid)); err != nil {
			return err
		}
	}
	b := sh.Dir + "/" + binDir
	if err := root.Mkdir(b, 0o770); err != nil && !os.IsExist(err) {
		return err
	}
	return errors.Join(root.Lchown(b, c.uid, c.gid), root.Chmod(b, 0o770|os.ModeSetgid))
}

// deleteShare stops sharing the folder. The files stay where they are.
func (c *Core) deleteShare(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	sh := c.st.get().share(id)
	if sh == nil {
		return nil, errNotFound
	}
	if c.jobs.busy("share:" + id) {
		return nil, conflict("a job is still using this share")
	}
	err := c.st.update(func(s *State) error {
		for _, t := range s.Tasks {
			if t.Src.Share == id || t.Dst.Share == id {
				return conflict("sync task %s uses this share", t.Name)
			}
		}
		var keep []Share
		for _, o := range s.Shares {
			if o.ID != id {
				keep = append(keep, o)
			}
		}
		s.Shares = keep
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if sh.SMB {
		run("smbcontrol", "smbd", "close-share", sh.Name)
	}
	return nil, nil
}

func (c *Core) resetDrift(r *http.Request) (any, error) {
	c.gen.reset()
	c.reconcile()
	return nil, nil
}

// ---- NAS users ----

func (c *Core) listUsers(r *http.Request) (any, error) {
	s := c.st.get()
	type view struct {
		NasUser
		Shares []ShareUser `json:"shares"`
	}
	out := []view{}
	for _, u := range s.Users {
		v := view{NasUser: u, Shares: []ShareUser{}}
		for _, sh := range s.Shares {
			for _, su := range sh.Users {
				if su.Name == u.Name {
					v.Shares = append(v.Shares, ShareUser{sh.Name, su.Write})
				}
			}
		}
		out = append(out, v)
	}
	admins := []string{}
	for _, a := range s.Admins {
		admins = append(admins, a.Name)
	}
	return map[string]any{"users": out, "admins": admins}, nil
}

type userReq struct {
	Name     string `json:"name"`
	Desc     string `json:"desc"`
	Password string `json:"password"`
}

func passwdHas(name string) bool { _, err := user.Lookup(name); return err == nil }

// ensureAccount creates a login-less system account for a NAS user.
func ensureAccount(name string) error {
	if u, err := user.Lookup(name); err == nil {
		// A restored registry must never take over a real system account.
		if g, err := user.LookupGroup(shareUser); err != nil || u.Gid != g.Gid || name == shareUser {
			return conflict("%s is a system account and cannot be a NAS user", name)
		}
		return nil
	}
	_, err := run("useradd", "--no-create-home", "--no-user-group", "--gid", shareUser, "--home-dir", "/nonexistent",
		"--shell", "/usr/sbin/nologin", "--comment", "xNas user", name)
	return err
}

func smbPassword(name, pw string) error {
	_, err := runCmd(bg, cmdOpts{stdin: pw + "\n" + pw + "\n"}, "smbpasswd", "-s", "-a", name)
	return err
}

func (c *Core) addUser(r *http.Request, in userReq) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if !reUser.MatchString(in.Name) {
		return nil, bad("use 1 to 31 lowercase letters, digits, - or _ for the name")
	}
	if err := checkNewPassword(in.Password); err != nil {
		return nil, err
	}
	if passwdHas(in.Name) {
		return nil, conflict("%s already exists on this server", in.Name)
	}
	trial := c.st.get().clone()
	u := NasUser{Name: in.Name, Desc: strings.TrimSpace(in.Desc)}
	trial.Users = append(trial.Users, u)
	if err := trial.validate(); err != nil {
		return nil, bad("%s", err.Error())
	}
	if err := ensureAccount(in.Name); err != nil {
		return nil, err
	}
	err := smbPassword(in.Name, in.Password)
	if err == nil {
		err = c.st.update(func(s *State) error { s.Users = append(s.Users, u); return nil })
	}
	if err != nil {
		run("smbpasswd", "-x", in.Name)
		run("userdel", in.Name)
	}
	return nil, err
}

func (c *Core) editUser(r *http.Request, in userReq) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	name := r.PathValue("name")
	if c.st.get().user(name) == nil {
		return nil, errNotFound
	}
	if in.Password != "" {
		if err := checkNewPassword(in.Password); err != nil {
			return nil, err
		}
		if err := smbPassword(name, in.Password); err != nil {
			return nil, err
		}
	}
	return nil, c.st.update(func(s *State) error {
		u := s.user(name)
		u.Desc = strings.TrimSpace(in.Desc)
		if in.Password != "" {
			u.NeedsPassword = false
		}
		return nil
	})
}

func (c *Core) deleteUser(r *http.Request) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	name := r.PathValue("name")
	if c.st.get().user(name) == nil {
		return nil, errNotFound
	}
	if err := c.st.update(func(s *State) error {
		for _, sh := range s.Shares {
			for _, u := range sh.Users {
				if u.Name == name {
					return conflict("%s still has access to %s", name, sh.Name)
				}
			}
		}
		var keep []NasUser
		for _, u := range s.Users {
			if u.Name != name {
				keep = append(keep, u)
			}
		}
		s.Users = keep
		return nil
	}); err != nil {
		return nil, err
	}
	run("smbpasswd", "-x", name)
	_, err := runCmd(bg, cmdOpts{timeout: 20 * time.Second}, "userdel", name)
	return nil, err
}
