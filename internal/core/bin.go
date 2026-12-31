package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Deleted files stay inside their share, in a hidden folder that users can also
// open over SMB and NFS:
//
//	.recycle/<who deleted it>/<original path>
//
// Samba's vfs_recycle and the file manager write the same layout. Everything is a
// plain rename on the same filesystem, which sets ctime: the deletion time.

func isBin(name string) bool { return name == binDir || name == oldBinDir }

type binEntry struct {
	ID      string    `json:"id"`   // path inside the recycle folder
	Path    string    `json:"path"` // where it came from
	By      string    `json:"by"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Deleted time.Time `json:"deleted"`
}

func (a *area) isDir(p string) bool {
	st, err := a.Lstat(p)
	return err == nil && st.IsDir()
}

func (a *area) names(p string) []string {
	f, err := a.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	n, _ := f.Readdirnames(-1)
	sort.Strings(n)
	return n
}

// discard moves from into the recycle folder as if by had deleted orig.
func (a *area) discard(from, by, orig string) error {
	// Renaming a folder leaves the ctime of its contents alone, so set it here.
	// Otherwise old files would expire on the first night.
	err := walk(a.Root, from, func(p string, st fs.FileInfo) error {
		s, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("the file owner cannot be read")
		}
		return a.Lchown(p, int(s.Uid), int(s.Gid))
	})
	if err != nil {
		return err
	}
	dir := path.Join(binDir, by, path.Dir(orig))
	if err := a.mkdirs(dir); err != nil || !a.isDir(dir) {
		// A deleted file already has the name of one of the folders.
		dir = fmt.Sprintf("%s/%s/deleted-%d", binDir, by, time.Now().UnixNano())
		if err := a.mkdirs(dir); err != nil {
			return err
		}
	}
	name := path.Base(orig)
	for i := 1; ; i++ {
		if _, err := a.Lstat(path.Join(dir, name)); errors.Is(err, fs.ErrNotExist) {
			return a.Rename(from, path.Join(dir, name))
		} else if err != nil {
			return err
		}
		name = fmt.Sprintf("Copy #%d of %s", i, path.Base(orig)) // the way Samba names versions
	}
}

// binFiles lists every deleted file, newest first.
func (a *area) binFiles() ([]binEntry, error) {
	out := []binEntry{}
	err := walk(a.Root, binDir, func(p string, st fs.FileInfo) error {
		if !st.IsDir() {
			out = append(out, binEntry{ID: strings.TrimPrefix(p, binDir+"/"), Size: st.Size(), Deleted: ctime(st)})
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Deleted.After(out[j].Deleted) })
	return out, err
}

// binEntries lists one folder of the recycle folder, or for "" the top level of every user.
func (a *area) binEntries(id string) ([]binEntry, error) {
	dirs := []string{id}
	if id == "" {
		dirs = a.names(binDir)
	}
	out := []binEntry{}
	for _, d := range dirs {
		if !a.isDir(binDir + "/" + d) {
			continue
		}
		for _, n := range a.names(binDir + "/" + d) {
			e := binEntry{ID: d + "/" + n}
			e.By, e.Path, _ = strings.Cut(e.ID, "/")
			err := walk(a.Root, binDir+"/"+e.ID, func(p string, st fs.FileInfo) error {
				if p == binDir+"/"+e.ID {
					e.Dir, e.Deleted = st.IsDir(), ctime(st)
				}
				if !st.IsDir() {
					e.Size += st.Size()
				}
				if t := ctime(st); t.After(e.Deleted) {
					e.Deleted = t
				}
				return nil
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Deleted.After(out[j].Deleted) })
	return out, nil
}

func ctime(st fs.FileInfo) time.Time {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctim.Unix())
	}
	return st.ModTime()
}

// binID validates an item ID: the name of a user's folder and a path inside it.
func binID(id string) (string, error) {
	c := path.Clean("/" + id)[1:]
	if c != id || strings.ContainsRune(id, 0) || !strings.Contains(c, "/") {
		return "", bad("invalid item")
	}
	return binDir + "/" + c, nil
}

func (c *Core) listBin(r *http.Request) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	id := r.URL.Query().Get("path")
	if id != "" {
		if _, err := binID(id); err != nil {
			return nil, err
		}
	}
	items, err := a.binEntries(id)
	if err != nil {
		return nil, fileErr(err)
	}
	var total int64
	for _, i := range items {
		total += i.Size
	}
	n := len(items)
	return map[string]any{"items": items[:min(n, 5000)], "count": n, "size": total, "policy": a.share.Bin}, nil
}

type binReq struct {
	Items []string `json:"items"`
}

// restore puts one item back. A folder that exists again is merged file by file;
// nothing is ever overwritten.
func (a *area) restore(from, to string) (n int, failed []string) {
	fail := func(err error) (int, []string) {
		return n, append(failed, fmt.Sprintf("%s: %s", path.Base(to), fileErr(err)))
	}
	st, err := a.Lstat(from)
	if err != nil {
		return fail(err)
	}
	if st.IsDir() && a.isDir(to) {
		for _, name := range a.names(from) {
			k, f := a.restore(path.Join(from, name), path.Join(to, name))
			n, failed = n+k, append(failed, f...)
		}
		if len(failed) == 0 {
			a.Remove(from)
		}
		return
	}
	if _, err := a.Lstat(to); err == nil {
		return fail(conflict("a file with that name exists"))
	}
	if err := a.mkdirs(path.Dir(to)); err != nil {
		return fail(err)
	}
	if err := a.Rename(from, to); err != nil {
		return fail(err)
	}
	return n + 1, failed
}

func (c *Core) restoreBin(r *http.Request, in binReq) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	n, failed := 0, []string{}
	for _, id := range in.Items {
		from, err := binID(id)
		if err != nil {
			return nil, err
		}
		_, orig, _ := strings.Cut(id, "/")
		to, err := relItem(orig)
		if err != nil {
			return nil, err
		}
		k, f := a.restore(from, to)
		n, failed = n+k, append(failed, f...)
		a.pruneBin(path.Dir(from))
	}
	if n == 0 && len(failed) > 0 {
		return nil, conflict("nothing was restored. %s", failed[0])
	}
	return map[string]any{"restored": n, "failed": failed[:min(len(failed), 20)]}, nil
}

// pruneBin removes emptied folders, up to and including the user's folder.
func (a *area) pruneBin(dir string) {
	for strings.HasPrefix(dir, binDir+"/") && a.Remove(dir) == nil {
		dir = path.Dir(dir)
	}
}

func (a *area) purge(id string) error {
	p, err := binID(id)
	if err != nil {
		return err
	}
	if err := a.RemoveAll(p); err != nil {
		return err
	}
	a.pruneBin(path.Dir(p))
	return nil
}

func (c *Core) purgeBin(r *http.Request, in binReq) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	for _, id := range in.Items {
		if err := a.purge(id); err != nil {
			return nil, fileErr(err)
		}
	}
	return nil, nil
}

// expired picks what the retention policy removes: first by age, then the oldest
// items until the folder fits its size limit. items must be sorted newest first.
func expired(items []binEntry, p BinPolicy, now time.Time) (out []binEntry) {
	cut := now.AddDate(0, 0, -p.Days)
	limit, sum := int64(p.MaxGB)<<30, int64(0)
	for _, i := range items {
		sum += i.Size
		if i.Deleted.Before(cut) || limit > 0 && sum > limit {
			out = append(out, i)
		}
	}
	return
}

func (a *area) expire(now time.Time) (n int, err error) {
	items, err := a.binFiles()
	if err != nil {
		return 0, err
	}
	for _, i := range expired(items, a.share.Bin, now) {
		// Files directly in the recycle folder were not put there by xNas or Samba.
		if !strings.Contains(i.ID, "/") {
			continue
		}
		if err := a.purge(i.ID); err != nil {
			return n, err
		}
		n++
	}
	// Folders that were empty when they were deleted.
	var dirs []string
	walk(a.Root, binDir, func(p string, st fs.FileInfo) error {
		if st.IsDir() && p != binDir && ctime(st).Before(now.AddDate(0, 0, -a.share.Bin.Days)) {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		a.Remove(dirs[i]) // fails, as it should, when the folder is not empty
	}
	return n, nil
}

// upgradeBin moves deleted files from the layout of xNas 0.1.0 to the current one.
func (a *area) upgradeBin() error {
	if !a.isDir(oldBinDir) {
		return nil
	}
	for _, id := range a.names(oldBinDir + "/web") {
		d := oldBinDir + "/web/" + id
		if _, err := a.Lstat(d + "/item"); err != nil {
			continue
		}
		var m struct{ Path, By string }
		if f, err := openRegular(a.Root, d+"/meta.json"); err == nil {
			json.NewDecoder(f).Decode(&m)
			f.Close()
		}
		orig, err := relItem(m.Path)
		if err != nil {
			orig = "recovered-" + id
		}
		if fileName(m.By) != nil {
			m.By = "unknown"
		}
		if err := a.discard(d+"/item", m.By, orig); err != nil {
			return err
		}
	}
	for _, u := range a.names(oldBinDir + "/smb") {
		base := oldBinDir + "/smb/" + u
		for _, n := range a.names(base) {
			if err := a.discard(base+"/"+n, u, n); err != nil {
				return err
			}
		}
	}
	return a.RemoveAll(oldBinDir) // only metadata and empty folders are left
}

func (c *Core) eachShare(ctx context.Context, fn func(*area) error) error {
	var errs []error
	for _, sh := range c.st.get().Shares {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a, err := c.openArea("share:" + sh.ID)
		if err != nil {
			continue // offline
		}
		if err := fn(a); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sh.Name, err))
		}
		a.Close()
	}
	return errors.Join(errs...)
}

func (c *Core) cleanBins(ctx context.Context, j *Job) error {
	return c.eachShare(ctx, func(a *area) error {
		if err := a.upgradeBin(); err != nil {
			return err
		}
		n, err := a.expire(time.Now())
		if n > 0 {
			j.logf("%s: removed %d expired files", a.share.Name, n)
		}
		return err
	})
}
