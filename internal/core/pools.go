package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type poolView struct {
	Pool
	Mount  string     `json:"mount"`
	Status poolStatus `json:"status"`
	Used   int64      `json:"used"`
	Total  int64      `json:"total"`
	Free   int64      `json:"free"`
	Shares []string   `json:"shares"`
	Array  *Array     `json:"array"`
	Busy   bool       `json:"busy"`
}

func (c *Core) poolViews() []poolView {
	s, rt := c.st.get(), c.runtime()
	out := []poolView{}
	for _, p := range s.Pools {
		v := poolView{Pool: p, Mount: p.mount(), Status: rt.Pools[p.ID], Shares: s.sharesOn(p.ID)}
		if v.Status.Mounted {
			v.Used, v.Total, v.Free = fsUsage(p.mount())
		}
		for i := range s.Arrays {
			if s.Arrays[i].PoolID == p.ID {
				v.Array = &s.Arrays[i]
				v.Busy = c.jobs.busy("array:" + v.Array.ID)
			}
		}
		out = append(out, v)
	}
	return out
}

func (c *Core) listPools(r *http.Request) (any, error) {
	return map[string]any{"pools": c.poolViews(), "mergerfs": hasBin("mergerfs"), "snapraid": hasBin("snapraid"), "disks": c.diskViews()}, nil
}

type poolReq struct {
	Name   string   `json:"name"`
	Data   []string `json:"data"`
	Parity []string `json:"parity"`
}

func minFree(s *State, disks []string) int64 {
	small := int64(400 << 30)
	for _, id := range disks {
		if d := s.disk(id); d != nil {
			small = min(small, d.Size)
		}
	}
	return max(small/20, 16<<20) // 5% of the smallest disk, at most 20 GB
}

func (c *Core) addPool(r *http.Request, in poolReq) (any, error) {
	if !hasBin("mergerfs") {
		return nil, conflict("mergerfs is not installed; run: apt install mergerfs snapraid")
	}
	if len(in.Parity) > 0 && !hasBin("snapraid") {
		return nil, conflict("snapraid is not installed; run: apt install snapraid")
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	rt := c.runtime()
	for _, id := range append(slices.Clone(in.Data), in.Parity...) {
		if !rt.Disks[id].Mounted {
			return nil, conflict("every selected disk must be mounted")
		}
	}
	p := Pool{ID: newID(in.Name), Name: in.Name, Disks: in.Data, MinFree: minFree(c.st.get(), in.Data)}
	err := c.st.update(func(s *State) error {
		s.Pools = append(s.Pools, p)
		if len(in.Parity) > 0 {
			a := Array{ID: newID(in.Name + "-parity"), Name: in.Name, PoolID: p.ID, Parity: in.Parity, MaxRemoved: 100,
				SyncAt: Schedule{Every: "daily", Time: "03:00"}, ScrubAt: Schedule{Every: "weekly", Day: "Sun", Time: "05:00"}}
			for i, d := range in.Data {
				a.Data = append(a.Data, ArrayData{fmt.Sprintf("d%d", i+1), d})
			}
			s.Arrays = append(s.Arrays, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if st := c.runtime().Pools[p.ID]; !st.Mounted {
		return nil, conflict("the pool was saved but could not be mounted: %s", st.Reason)
	}
	return p, nil
}

// growPool adds one prepared data disk to a pool and its array.
func (c *Core) growPool(r *http.Request, in struct {
	Disk string `json:"disk"`
}) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	s := c.st.get()
	p := s.pool(id)
	if p == nil {
		return nil, errNotFound
	}
	if !c.runtime().Disks[in.Disk].Mounted {
		return nil, conflict("the disk must be mounted")
	}
	for _, a := range s.Arrays {
		if a.PoolID == id && c.jobs.busy("array:"+a.ID) {
			return nil, conflict("wait for the running parity job")
		}
	}
	trial := s.clone()
	grow := func(s *State) error {
		p := s.pool(id)
		p.Disks = append(p.Disks, in.Disk)
		p.MinFree = minFree(s, p.Disks)
		for i := range s.Arrays {
			if a := &s.Arrays[i]; a.PoolID == id {
				n := 0
				for _, d := range a.Data {
					k, _ := strconv.Atoi(d.Name[1:])
					n = max(n, k)
				}
				a.Data = append(a.Data, ArrayData{fmt.Sprintf("d%d", n+1), in.Disk})
			}
		}
		return nil
	}
	grow(trial)
	if err := trial.validate(); err != nil {
		return nil, bad("%s", err.Error())
	}
	// The mount has to be restarted with the new branch list.
	if !p.Detached {
		if err := c.detach(p.mount(), id, func(s *State, v bool) { s.pool(id).Detached = v }); err != nil {
			return nil, err
		}
	}
	err := c.st.update(func(s *State) error { s.pool(id).Detached = false; return grow(s) })
	c.reconcileLocked()
	return nil, err
}

func (c *Core) detachPool(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	p := c.st.get().pool(id)
	if p == nil {
		return nil, errNotFound
	}
	return nil, c.detach(p.mount(), id, func(s *State, v bool) { s.pool(id).Detached = v })
}

func (c *Core) attachPool(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if err := c.st.update(func(s *State) error {
		if s.pool(id) == nil {
			return errNotFound
		}
		s.pool(id).Detached = false
		return nil
	}); err != nil {
		return nil, err
	}
	c.reconcileLocked()
	if st := c.runtime().Pools[id]; !st.Mounted {
		return nil, conflict("not mounted: %s", st.Reason)
	}
	return nil, nil
}

// removePool deletes the pool and array definitions. Files and parity stay on the disks.
func (c *Core) removePool(r *http.Request) (any, error) {
	id := r.PathValue("id")
	c.opMu.Lock()
	defer c.opMu.Unlock()
	s := c.st.get()
	p := s.pool(id)
	if p == nil {
		return nil, errNotFound
	}
	if n := s.sharesOn(id); len(n) > 0 {
		return nil, conflict("remove these shares first: %s", strings.Join(n, ", "))
	}
	for _, a := range s.Arrays {
		if a.PoolID == id && c.jobs.busy("array:"+a.ID) {
			return nil, conflict("wait for the running parity job")
		}
	}
	if !p.Detached {
		if err := c.detach(p.mount(), id, func(s *State, v bool) { s.pool(id).Detached = v }); err != nil {
			return nil, err
		}
	}
	err := c.st.update(func(s *State) error {
		s.Pools = slices.DeleteFunc(s.Pools, func(p Pool) bool { return p.ID == id })
		s.Arrays = slices.DeleteFunc(s.Arrays, func(a Array) bool { return a.PoolID == id })
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.removeUnit(p.mount())
	run("chattr", "-i", p.mount())
	os.Remove(p.mount())
	c.reconcileLocked()
	return nil, nil
}

// ---- SnapRAID ----

func snapraidConfig(a *Array, s *State) string {
	var b strings.Builder
	b.WriteString("# Managed by xNas. Manual changes are reported, not overwritten.\n")
	for i, id := range a.Parity {
		key := "parity"
		if i > 0 {
			key = fmt.Sprintf("%d-parity", i+1)
		}
		fmt.Fprintf(&b, "%s %s/snapraid.parity\n", key, s.disk(id).mount())
	}
	fmt.Fprintf(&b, "content %s/snapraid/%s.content\n", stateDir, a.ID)
	for _, d := range a.Data {
		fmt.Fprintf(&b, "content %s/.snapraid.content\n", s.disk(d.Disk).mount())
	}
	for _, d := range a.Data {
		fmt.Fprintf(&b, "data %s %s/pool/\n", d.Name, s.disk(d.Disk).mount())
	}
	b.WriteString("autosave 500\nexclude *.unrecoverable\nexclude .recycle/\nexclude .xnas-bin/\nexclude .xnas-upload-*\nexclude /lost+found/\n")
	return b.String()
}

func (c *Core) arrayReady(id string) (*Array, string, error) {
	s := c.st.get()
	a := s.array(id)
	if a == nil {
		return nil, "", errNotFound
	}
	rt := c.runtime()
	var all []string
	for _, d := range a.Data {
		all = append(all, d.Disk)
	}
	for _, did := range append(all, a.Parity...) {
		d := s.disk(did)
		if !rt.Disks[did].Mounted {
			return nil, "", conflict("disk %s is not available; nothing was changed", d.Name)
		}
		root, err := openMount(d.mount()) // last check: never sync an empty mount point
		if err != nil {
			return nil, "", conflict("disk %s is not available; nothing was changed", d.Name)
		}
		root.Close()
	}
	conf := filepath.Join(etcDir, "snapraid", a.ID+".conf")
	_, err := c.gen.write(conf, snapraidConfig(a, s), 0o644)
	return a, conf, err
}

var reDiff = regexp.MustCompile(`(?m)^\s*(\d+)\s+(equal|added|removed|updated|moved|copied|restored)\s*$`)

func parseDiff(out string) map[string]int {
	m := map[string]int{}
	for _, x := range reDiff.FindAllStringSubmatch(out, -1) {
		m[x[2]], _ = strconv.Atoi(x[1])
	}
	return m
}

// arrayJob runs sync, scrub, status or diff. "fix" is deliberately not offered:
// recovery overwrites files and belongs in a supervised terminal session.
func (c *Core) arrayJob(id, op string, force bool) (*Job, error) {
	a, conf, err := c.arrayReady(id)
	if err != nil {
		return nil, err
	}
	locks := []string{"array:" + id}
	for _, d := range a.Data {
		locks = append(locks, "backing:"+d.Disk)
	}
	for _, d := range a.Parity {
		locks = append(locks, "backing:"+d)
	}
	titles := map[string]string{"sync": "Parity sync", "scrub": "Parity scrub", "status": "Parity status", "diff": "Changes since last sync"}
	if titles[op] == "" {
		return nil, bad("unknown operation")
	}
	return c.jobs.start("snapraid", titles[op]+" · "+a.Name, true, locks, func(ctx context.Context, j *Job) error {
		o := cmdOpts{stream: j, timeout: -1}
		if op == "status" {
			_, err := runCmd(ctx, o, "snapraid", "-c", conf, "status")
			return err
		}
		if op == "diff" {
			o.okCodes = []int{2}
			_, err := runCmd(ctx, o, "snapraid", "-c", conf, "diff")
			return err
		}
		err := func() error {
			if op == "scrub" {
				if a.LastSync.IsZero() {
					return errors.New("run the first sync before a scrub")
				}
				_, err := runCmd(ctx, o, "snapraid", "-c", conf, "-p", "8", "-o", "10", "scrub")
				return err
			}
			if !a.LastSync.IsZero() && !force {
				out, err := runCmd(ctx, cmdOpts{timeout: -1, okCodes: []int{2}}, "snapraid", "-c", conf, "diff")
				if err != nil {
					return err
				}
				d := parseDiff(out)
				j.logf("%d added, %d removed, %d updated, %d moved", d["added"], d["removed"], d["updated"], d["moved"])
				// A sync makes deletions permanent, so an unusual number needs a person.
				if d["removed"] > a.MaxRemoved {
					return fmt.Errorf("%d files were removed since the last sync, above the limit of %d. Check that nothing is missing, then run the sync by hand", d["removed"], a.MaxRemoved)
				}
			}
			_, err := runCmd(ctx, o, "snapraid", "-c", conf, "sync")
			return err
		}()
		if ctx.Err() == nil {
			c.st.update(func(s *State) error {
				n := s.array(id)
				if n == nil {
					return nil
				}
				n.LastProblem = ""
				if err != nil {
					n.LastProblem = titles[op] + ": " + err.Error()
				} else if op == "sync" {
					n.LastSync = time.Now()
				} else {
					n.LastScrub = time.Now()
				}
				return nil
			})
		}
		return err
	})
}

func (c *Core) runArray(r *http.Request, in struct {
	Op    string `json:"op"`
	Force bool   `json:"force"`
}) (any, error) {
	return c.arrayJob(r.PathValue("id"), in.Op, in.Force)
}

func (c *Core) editArray(r *http.Request, in struct {
	SyncAt     Schedule `json:"syncAt"`
	ScrubAt    Schedule `json:"scrubAt"`
	MaxRemoved int      `json:"maxRemoved"`
}) (any, error) {
	if in.MaxRemoved < 0 || in.MaxRemoved > 1_000_000 {
		return nil, bad("the removal limit is out of range")
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	err := c.st.update(func(s *State) error {
		a := s.array(r.PathValue("id"))
		if a == nil {
			return errNotFound
		}
		a.SyncAt, a.ScrubAt, a.MaxRemoved = in.SyncAt, in.ScrubAt, in.MaxRemoved
		return nil
	})
	if err == nil {
		c.reconcileLocked()
	}
	return nil, err
}
