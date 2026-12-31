package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	rcloneConf = syncDir + "/rclone.conf"
	sshKey     = syncDir + "/id_ed25519"
	knownHosts = syncDir + "/known_hosts"
)

func (s *State) validateTask(t *Task) error {
	if !reName.MatchString(t.Name) {
		return fmt.Errorf("task name %q is invalid", t.Name)
	}
	if t.Tool != "rsync" && t.Tool != "rclone" {
		return errors.New("choose rsync or rclone")
	}
	for _, e := range []*Endpoint{&t.Src, &t.Dst} {
		if e.Share != "" {
			if s.share(e.Share) == nil {
				return fmt.Errorf("task %s refers to a share that does not exist", t.Name)
			}
			p, err := rel(e.Path)
			if err != nil {
				return err
			}
			if p == "." {
				p = ""
			}
			e.Path, e.Remote = p, ""
			continue
		}
		if t.Tool == "rsync" && (!reHost.MatchString(e.Remote) || !strings.HasPrefix(e.Path, "/")) {
			return errors.New("an rsync remote needs user@host and an absolute path")
		}
		if t.Tool == "rclone" && !reRemote.MatchString(e.Remote) {
			return errors.New("choose a configured rclone remote")
		}
		if !plainText(e.Path, 1024) {
			return errors.New("the remote path contains control characters")
		}
	}
	if t.Src.Share == "" && t.Dst.Share == "" {
		return errors.New("at least one side must be a share on this server")
	}
	if t.Src.Share != "" && t.Src.Share == t.Dst.Share {
		a, b := t.Src.Path+"/", t.Dst.Path+"/"
		if a == "/" || b == "/" || strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
			return errors.New("source and destination overlap")
		}
	}
	return t.Schedule.check()
}

func (sc Schedule) calendar() string {
	switch sc.Every {
	case "hourly":
		return "hourly"
	case "daily":
		return "*-*-* " + sc.Time + ":00"
	case "weekly":
		return sc.Day + " *-*-* " + sc.Time + ":00"
	}
	return ""
}

// applyTimers writes one systemd timer per scheduled item. The timers call
// "xnas run <what>", which asks this process to start the job.
func (c *Core) applyTimers(s *State) error {
	want := map[string]string{}
	add := func(what string, sc Schedule) {
		if cal := sc.calendar(); cal != "" {
			want["xnas-job-"+what+".timer"] = fmt.Sprintf("# Managed by xNas.\n[Unit]\nDescription=xNas schedule %[1]s\n\n[Timer]\nOnCalendar=%[2]s\nPersistent=true\nAccuracySec=1min\nUnit=xnas-run@%[1]s.service\n\n[Install]\nWantedBy=timers.target\n", what, cal)
		}
	}
	for _, a := range s.Arrays {
		add("sync."+a.ID, a.SyncAt)
		add("scrub."+a.ID, a.ScrubAt)
	}
	for _, t := range s.Tasks {
		add("task."+t.ID, t.Schedule)
	}
	have, _ := filepath.Glob(unitDir + "/xnas-job-*.timer")
	var errs []error
	for _, p := range have {
		n := filepath.Base(p)
		if want[n] == "" {
			run("systemctl", "disable", "--now", n)
			c.gen.remove(p)
		}
	}
	var fresh []string
	for n, body := range want {
		ch, err := c.gen.write(filepath.Join(unitDir, n), body, 0o644)
		errs = append(errs, err)
		if ch {
			fresh = append(fresh, n)
		}
	}
	if len(fresh) > 0 {
		run("systemctl", "daemon-reload")
		for _, n := range fresh {
			run("systemctl", "enable", n)
			_, err := run("systemctl", "restart", "--no-block", n)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// runScheduled is called by systemd timers through the local socket.
func (c *Core) runScheduled(what string) (*Job, error) {
	kind, id, _ := strings.Cut(what, ".")
	switch kind {
	case "daily":
		return c.jobs.start("maintenance", "Daily maintenance", true, []string{"maintenance"}, func(ctx context.Context, j *Job) error {
			_, berr := c.writeBackup()
			if berr == nil {
				j.logf("Configuration backup written")
			}
			return errors.Join(berr, c.cleanBins(ctx, j))
		})
	case "sync", "scrub":
		return c.arrayJob(id, kind, false)
	case "task":
		return c.startTask(id, false)
	}
	return nil, bad("unknown job %q", what)
}

// ---- sync tasks ----

func (c *Core) listTasks(r *http.Request) (any, error) {
	key, _ := os.ReadFile(sshKey + ".pub")
	return map[string]any{
		"tasks": append([]Task{}, c.st.get().Tasks...), "remotes": c.remotes(),
		"rsync": hasBin("rsync"), "rclone": hasBin("rclone"), "sshKey": strings.TrimSpace(string(key)),
	}, nil
}

func (c *Core) remotes() []string {
	out := []string{}
	if st, err := os.Stat(rcloneConf); err != nil || st.Size() == 0 {
		return out
	}
	s, err := runCmd(bg, c.syncOpts(20*time.Second), "rclone", "listremotes", "--config", rcloneConf)
	if err != nil {
		return out
	}
	for _, l := range strings.Fields(strings.ReplaceAll(s, " ", "\x01")) {
		if n := strings.ReplaceAll(strings.TrimSuffix(l, ":"), "\x01", " "); reRemote.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// syncOpts runs transfers as the share account, never as root.
func (c *Core) syncOpts(d time.Duration) cmdOpts {
	return cmdOpts{timeout: d, cred: &syscall.Credential{Uid: uint32(c.uid), Gid: uint32(c.gid)}, env: []string{"HOME=" + syncDir, "XDG_CACHE_HOME=" + syncDir + "/cache"}, dir: syncDir}
}

func (c *Core) saveTask(r *http.Request, in Task) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	id := r.PathValue("id")
	err := c.st.update(func(s *State) error {
		if id == "" {
			in.ID = newID(in.Name)
			in.LastRun, in.LastOK, in.LastDetail = time.Time{}, false, ""
			s.Tasks = append(s.Tasks, in)
			return nil
		}
		t := s.task(id)
		if t == nil {
			return errNotFound
		}
		in.ID, in.LastRun, in.LastOK, in.LastDetail = id, t.LastRun, t.LastOK, t.LastDetail
		*t = in
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.reconcileLocked()
	return in, nil
}

func (c *Core) deleteTask(r *http.Request) (any, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	id := r.PathValue("id")
	if c.jobs.busy("task:" + id) {
		return nil, conflict("the task is running")
	}
	err := c.st.update(func(s *State) error {
		n := len(s.Tasks)
		s.Tasks = slices.DeleteFunc(s.Tasks, func(t Task) bool { return t.ID == id })
		if len(s.Tasks) == n {
			return errNotFound
		}
		return nil
	})
	c.reconcileLocked()
	return nil, err
}

func (c *Core) runTask(r *http.Request, in struct {
	Dry bool `json:"dry"`
}) (any, error) {
	return c.startTask(r.PathValue("id"), in.Dry)
}

func (c *Core) startTask(id string, dry bool) (*Job, error) {
	s := c.st.get()
	t := s.task(id)
	if t == nil {
		return nil, errNotFound
	}
	title := t.Name
	if dry {
		title += " (preview)"
	}
	locks := []string{"task:" + id}
	for _, e := range []Endpoint{t.Src, t.Dst} {
		if sh := s.share(e.Share); sh != nil {
			if !c.runtime().Shares[sh.ID] {
				return nil, conflict("share %s is offline", sh.Name)
			}
		}
	}
	if sh := s.share(t.Dst.Share); sh != nil {
		locks = append(locks, "share:"+sh.ID)
	}
	return c.jobs.start(t.Tool, title, true, locks, func(ctx context.Context, j *Job) error {
		err := c.transferTask(ctx, j, s, t, dry)
		if !dry {
			c.st.update(func(s *State) error {
				if n := s.task(id); n != nil {
					n.LastRun, n.LastOK, n.LastDetail = time.Now(), err == nil, "completed"
					if err != nil {
						n.LastDetail = err.Error()
					}
				}
				return nil
			})
		}
		return err
	})
}

// localEnd resolves a share folder and proves that it is on live storage and not a symlink.
func (c *Core) localEnd(s *State, e Endpoint, create bool) (string, error) {
	a, err := c.openArea("share:" + e.Share)
	if err != nil {
		return "", err
	}
	defer a.Close()
	p, err := rel(e.Path)
	if err != nil {
		return "", err
	}
	if create {
		if err := a.mkdirs(p); err != nil {
			return "", fileErr(err)
		}
	}
	cur := ""
	for _, part := range strings.Split(p, "/") {
		cur = filepath.Join(cur, part)
		if st, err := a.Lstat(cur); err != nil || !st.IsDir() {
			return "", conflict("the folder %s does not exist in %s", e.Path, a.share.Name)
		}
	}
	return filepath.Join(s.sharePath(a.share), p) + "/", nil
}

func (c *Core) transferTask(ctx context.Context, j *Job, s *State, t *Task, dry bool) error {
	ends := make([]string, 2)
	remote := false
	for i, e := range []Endpoint{t.Src, t.Dst} {
		if e.Share == "" {
			remote = true
			ends[i] = e.Remote + ":" + e.Path
			if t.Tool == "rsync" {
				ends[i] = e.Remote + ":" + strings.TrimSuffix(e.Path, "/") + "/"
			}
			continue
		}
		p, err := c.localEnd(s, e, i == 1 && !dry)
		if err != nil {
			return err
		}
		ends[i] = p
	}
	// An empty source would make a mirror erase the whole copy.
	if t.Mirror && t.Src.Share != "" {
		f, err := os.Open(ends[0])
		if err != nil {
			return err
		}
		names, _ := f.Readdirnames(-1)
		f.Close()
		if len(slices.DeleteFunc(names, func(n string) bool { return isBin(n) })) == 0 {
			return errors.New("the source is empty; a mirror would delete everything in the destination")
		}
	}
	o := c.syncOpts(-1)
	o.stream = j
	if t.Tool == "rsync" {
		args := []string{"-rlt", "--safe-links", "--omit-dir-times", "--chmod=D2770,F660", "--partial-dir=.rsync-partial", "--exclude=/" + binDir, "--exclude=/" + oldBinDir, "--exclude=.xnas-upload-*", "--info=progress2,stats1", "--no-inc-recursive", "--timeout=300"}
		if t.Mirror {
			args = append(args, "--delete-delay", "--max-delete=10000")
		}
		if dry {
			args = append(args, "--dry-run", "--itemize-changes")
		}
		if remote {
			args = append(args, "-s", "-e", "ssh -i "+sshKey+" -o BatchMode=yes -o ConnectTimeout=20 -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile="+knownHosts)
		}
		_, err := runCmd(ctx, o, "rsync", append(args, "--", ends[0], ends[1])...)
		return err
	}
	verb := "copy"
	if t.Mirror {
		verb = "sync"
	}
	args := []string{verb, "--config", rcloneConf, "--exclude", "/" + binDir + "/**", "--exclude", "/" + oldBinDir + "/**", "--exclude", ".xnas-upload-*", "--stats", "2s", "--stats-one-line", "-v", "--max-delete", "10000", "--skip-links"}
	if dry {
		args = append(args, "--dry-run")
	}
	_, err := runCmd(ctx, o, "rclone", append(args, "--", ends[0], ends[1])...)
	return err
}

// saveRclone replaces the rclone configuration. It holds secrets, so it is write-only.
func (c *Core) saveRclone(r *http.Request, in struct {
	Config string `json:"config"`
}) (any, error) {
	if len(in.Config) > 256<<10 || strings.ContainsRune(in.Config, 0) {
		return nil, bad("the configuration is too large")
	}
	if !hasBin("rclone") {
		return nil, conflict("rclone is not installed; run: apt install rclone")
	}
	f, err := os.CreateTemp(syncDir, ".rclone-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.WriteString(in.Config)
	if err := errors.Join(err, f.Chown(c.uid, c.gid), f.Close()); err != nil {
		return nil, err
	}
	if _, err := runCmd(bg, c.syncOpts(20*time.Second), "rclone", "listremotes", "--config", tmp); err != nil {
		return nil, bad("rclone rejected the configuration: %v", err)
	}
	if err := os.Rename(tmp, rcloneConf); err != nil {
		return nil, err
	}
	return map[string]any{"remotes": c.remotes()}, nil
}

func (c *Core) makeKey(r *http.Request) (any, error) {
	if _, err := os.Stat(sshKey); err == nil {
		return nil, conflict("a key already exists")
	}
	if _, err := runCmd(bg, c.syncOpts(20*time.Second), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "xnas-sync", "-f", sshKey); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(sshKey + ".pub")
	return map[string]string{"sshKey": strings.TrimSpace(string(b))}, err
}
