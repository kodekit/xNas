package core

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type poolStatus struct {
	State   string   `json:"state"` // ok, missing, detached, error
	Reason  string   `json:"reason"`
	Mounted bool     `json:"mounted"`
	Missing []string `json:"missing"`
}

func (c *Core) runtime() runtimeState {
	c.rtMu.RLock()
	defer c.rtMu.RUnlock()
	return c.rt
}

func (c *Core) reconcile() {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.reconcileLocked()
}

// reconcileLocked drives the system towards the registry: mount what is verified,
// publish only shares whose storage is live, and take down everything else.
// It never formats, repairs, or changes data.
func (c *Core) reconcileLocked() {
	s := c.st.get()
	rt := runtimeState{Disks: map[string]diskStatus{}, Pools: map[string]poolStatus{}, Shares: map[string]bool{}, Errors: map[string]string{}, At: time.Now()}
	scan, err := scanBlocks()
	if err != nil { // a device can vanish while it is being read
		time.Sleep(500 * time.Millisecond)
		scan, err = scanBlocks()
	}
	if err != nil {
		// Not knowing is no reason to take working disks down. Try again on the next round.
		log.Printf("reconcile: cannot list devices, nothing changed: %v", err)
		return
	}

	// 1. Disks: identify, then mount.
	var staleDisks []string
	for i := range s.Disks {
		d := &s.Disks[i]
		b, state, why := identify(d, scan)
		st := diskStatus{State: state, Reason: why}
		if b != nil {
			st.Path = b.Path
		}
		_, mounted := mountAt(d.mount())
		switch {
		case state != stOK:
			if mounted {
				staleDisks = append(staleDisks, d.mount())
			}
		case d.Detached:
			st.Reason = "detached by an administrator"
			if mounted {
				staleDisks = append(staleDisks, d.mount())
			}
		default:
			unit, err := c.ensureUnit(d.mount(), diskUnit(d))
			if err == nil && !mounted {
				err = startMount(unit)
			}
			if err == nil {
				err = mountedFrom(d.mount(), b, d.FSType)
			}
			if err == nil {
				err = c.prepareDisk(d)
			}
			if err != nil {
				st.Reason = err.Error()
				if _, m := mountAt(d.mount()); m {
					staleDisks = append(staleDisks, d.mount())
				}
			} else {
				st.Mounted = true
			}
		}
		rt.Disks[d.ID] = st
	}

	// 2. Pools: available only when every branch is.
	var stalePools []string
	for i := range s.Pools {
		p := &s.Pools[i]
		ps := poolStatus{State: "ok", Missing: []string{}}
		for _, id := range p.Disks {
			if !rt.Disks[id].Mounted {
				ps.Missing = append(ps.Missing, s.disk(id).Name)
			}
		}
		_, mounted := mountAt(p.mount())
		if len(ps.Missing) > 0 || p.Detached {
			ps.State, ps.Reason = "missing", "waiting for "+strings.Join(ps.Missing, ", ")
			if p.Detached {
				ps.State, ps.Reason = "detached", "detached by an administrator"
			}
			if mounted {
				stalePools = append(stalePools, p.mount())
			}
		} else {
			unit, err := c.ensureUnit(p.mount(), poolUnit(p, s))
			if err == nil && !mounted {
				err = startMount(unit)
			}
			if m, ok := mountAt(p.mount()); err == nil && (!ok || m.Type != "fuse.mergerfs") {
				err = fmt.Errorf("mergerfs is not mounted")
			}
			if err != nil {
				ps.State, ps.Reason = "error", err.Error()
			} else {
				ps.Mounted = true
			}
		}
		rt.Pools[p.ID] = ps
	}

	// 3. Shares: publish exactly the ones whose folder is on live storage.
	for i := range s.Shares {
		sh := &s.Shares[i]
		live := rt.Disks[sh.Backing].Mounted || rt.Pools[sh.Backing].Mounted
		if live {
			if err := c.checkShareDir(s, sh); err != nil {
				live = false
				rt.Errors["share "+sh.Name] = err.Error()
			}
		}
		rt.Shares[sh.ID] = live
	}
	prev := c.runtime()
	if err := c.applySamba(s, rt.Shares); err != nil {
		rt.Errors["smb"] = err.Error()
	}
	if err := c.applyNFS(s, rt.Shares); err != nil {
		rt.Errors["nfs"] = err.Error()
	}
	for i := range s.Shares {
		if sh := &s.Shares[i]; !rt.Shares[sh.ID] && prev.Shares[sh.ID] && sh.SMB {
			run("smbcontrol", "smbd", "close-share", sh.Name)
		}
	}

	// 4. Timers for arrays and tasks.
	if err := c.applyTimers(s); err != nil {
		rt.Errors["timers"] = err.Error()
	}

	for id, st := range rt.Disks {
		if o, ok := prev.Disks[id]; ok && (o.State != st.State || o.Mounted != st.Mounted) {
			audit("system", "", fmt.Sprintf("disk %s: %s, mounted=%v", s.disk(id).Name, st.State, st.Mounted), nil)
		}
	}
	c.rtMu.Lock()
	c.rt = rt
	c.rtMu.Unlock()

	// 5. Tear down stale mounts, pools before their disks.
	for _, m := range append(stalePools, staleDisks...) {
		err := stopMount(m)
		if err == nil {
			continue
		}
		id := filepath.Base(m)
		if d := s.disk(id); d != nil && rt.Disks[id].State == stOK || s.pool(id) != nil && s.pool(id).Detached {
			log.Printf("unmount %s: %v", m, err) // healthy but busy: the caller reports it
			continue
		}
		// The device is gone. A lazy unmount only detaches the dead tree.
		run("umount", "-l", m)
		log.Printf("detached dead mount %s", m)
	}
}

// prepareDisk creates the top-level folder for the disk's role.
func (c *Core) prepareDisk(d *Disk) error {
	root, err := openMount(d.mount())
	if err != nil {
		return err
	}
	defer root.Close()
	switch d.Role {
	case RoleStandalone:
		err = root.Mkdir("shares", 0o755)
		if err == nil {
			err = root.Chmod("shares", 0o755)
		}
	case RoleData:
		if err = root.Mkdir("pool", 0o755); err == nil {
			err = root.Chmod("pool", 0o755)
		}
	}
	if os.IsExist(err) {
		err = nil
	}
	return err
}

func (c *Core) checkShareDir(s *State, sh *Share) error {
	root, err := openMount(s.backingMount(sh.Backing))
	if err != nil {
		return err
	}
	defer root.Close()
	// Refuse symlinks anywhere in the path: smbd and nfsd would follow them.
	p := ""
	for _, part := range strings.Split(sh.Dir, "/") {
		p = filepath.Join(p, part)
		st, err := root.Lstat(p)
		if err != nil {
			return fmt.Errorf("the folder %s is missing", sh.Dir)
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a folder", p)
		}
	}
	return nil
}

func (c *Core) reconcileLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.kick:
			time.Sleep(300 * time.Millisecond) // let related device events arrive
			select {
			case <-c.kick:
			default:
			}
		}
		c.reconcile()
	}
}

func (c *Core) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// watchDevices turns udev block events into an immediate reconcile.
func (c *Core) watchDevices(ctx context.Context) {
	for ctx.Err() == nil {
		bin, err := lookBin("udevadm")
		if err != nil {
			return
		}
		cmd := exec.CommandContext(ctx, bin, "monitor", "--udev", "--subsystem-match=block")
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
		out, err := cmd.StdoutPipe()
		if err == nil && cmd.Start() == nil {
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				if l := sc.Text(); strings.HasPrefix(l, "UDEV ") && (strings.Contains(l, " add ") || strings.Contains(l, " remove ") || strings.Contains(l, " change ")) {
					c.poke()
				}
			}
			cmd.Wait()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
