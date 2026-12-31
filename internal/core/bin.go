package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Layout inside each share:
//   .xnas-bin/smb/<user>/<original path>   written by Samba's vfs_recycle
//   .xnas-bin/web/<id>/{item,meta.json}    written by the xNas file manager
// Both are plain renames on the same filesystem.

type binMeta struct {
	Path    string    `json:"path"`
	Deleted time.Time `json:"deleted"`
	By      string    `json:"by"`
	Owner   string    `json:"owner"`
}

type binItem struct {
	ID      string    `json:"id"` // path inside .xnas-bin that identifies the item
	Path    string    `json:"path"`
	By      string    `json:"by"`
	Via     string    `json:"via"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Deleted time.Time `json:"deleted"`
}

func (a *area) toBin(p, by string) error {
	st, err := a.Lstat(p)
	if err != nil {
		return err
	}
	if err := a.mkdirs(binDir + "/web"); err != nil {
		return err
	}
	nc := nameCache{map[uint32]string{}, map[uint32]string{}}
	owner, _ := nc.of(st)
	d := fmt.Sprintf("%s/web/%d-%s", binDir, time.Now().UnixNano(), randHex(3))
	if err := a.mkdirs(d); err != nil {
		return err
	}
	b, _ := json.Marshal(binMeta{Path: p, Deleted: time.Now(), By: by, Owner: owner})
	err = a.WriteFile(d+"/meta.json", b, 0o600)
	if err == nil {
		err = a.Rename(p, d+"/item")
	}
	if err != nil {
		a.RemoveAll(d)
	}
	return err
}

func sizeOf(r *os.Root, p string) (n int64) {
	walk(r, p, func(_ string, st fs.FileInfo) error {
		if st.Mode().IsRegular() {
			n += st.Size()
		}
		return nil
	})
	return
}

func (a *area) binItems() ([]binItem, error) {
	out := []binItem{}
	names := func(p string) []string {
		f, err := a.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		n, _ := f.Readdirnames(-1)
		return n
	}
	for _, id := range names(binDir + "/web") {
		p := binDir + "/web/" + id
		st, err := a.Lstat(p + "/item")
		if err != nil {
			continue
		}
		var m binMeta
		if f, err := openRegular(a.Root, p+"/meta.json"); err == nil {
			json.NewDecoder(f).Decode(&m)
			f.Close()
		}
		if m.Path == "" { // metadata lost: still recoverable
			m.Path, m.Deleted = "recovered-"+id, ctime(st)
		}
		out = append(out, binItem{ID: "web/" + id, Path: m.Path, By: m.By, Via: "File manager", Dir: st.IsDir(), Size: sizeOf(a.Root, p+"/item"), Deleted: m.Deleted})
	}
	for _, u := range names(binDir + "/smb") {
		base := binDir + "/smb/" + u
		err := walk(a.Root, base, func(p string, st fs.FileInfo) error {
			if st.IsDir() {
				return nil
			}
			// A rename updates ctime, which makes it the deletion time.
			out = append(out, binItem{ID: strings.TrimPrefix(p, binDir+"/"), Path: strings.TrimPrefix(p, base+"/"), By: u, Via: "SMB", Size: st.Size(), Deleted: ctime(st)})
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Deleted.After(out[j].Deleted) })
	return out, nil
}

func ctime(st fs.FileInfo) time.Time {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(s.Ctim.Unix())
	}
	return st.ModTime()
}

// binPath validates an item ID and returns its data path and its removal path.
func binPath(id string) (item, whole string, err error) {
	c := path.Clean("/" + id)[1:]
	parts := strings.Split(c, "/")
	if c != id || strings.ContainsRune(id, 0) {
		return "", "", bad("invalid item")
	}
	switch {
	case parts[0] == "web" && len(parts) == 2:
		return binDir + "/" + c + "/item", binDir + "/" + c, nil
	case parts[0] == "smb" && len(parts) >= 3:
		return binDir + "/" + c, binDir + "/" + c, nil
	}
	return "", "", bad("invalid item")
}

func (c *Core) listBin(r *http.Request) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	items, err := a.binItems()
	if err != nil {
		return nil, err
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
	ToDir *string  `json:"toDir"` // nil restores to the original folder
}

func (c *Core) restoreBin(r *http.Request, in binReq) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	items, err := a.binItems()
	if err != nil {
		return nil, err
	}
	known := map[string]binItem{}
	for _, i := range items {
		known[i.ID] = i
	}
	n, failed := 0, []string{}
	for _, id := range in.Items {
		err := func() error {
			it, ok := known[id]
			if !ok {
				return errNotFound
			}
			from, whole, err := binPath(id)
			if err != nil {
				return err
			}
			to, err := relItem(it.Path)
			if err != nil {
				return err
			}
			if in.ToDir != nil {
				d, err := rel(*in.ToDir)
				if err != nil {
					return err
				}
				to = path.Join(d, path.Base(to))
			}
			if _, err := a.Lstat(to); err == nil {
				return conflict("a file with that name exists")
			}
			if err := a.mkdirs(path.Dir(to)); err != nil {
				return err
			}
			if err := a.Rename(from, to); err != nil {
				return err
			}
			if strings.HasPrefix(id, "web/") {
				return a.RemoveAll(whole)
			}
			a.pruneBin(path.Dir(whole))
			return nil
		}()
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %s", path.Base(known[id].Path), fileErr(err)))
			continue
		}
		n++
	}
	if n == 0 && len(failed) > 0 {
		return nil, conflict("nothing was restored. %s", failed[0])
	}
	return map[string]any{"restored": n, "failed": failed}, nil
}

// pruneBin removes emptied folders up to the user's bin folder.
func (a *area) pruneBin(dir string) {
	for strings.Count(dir, "/") >= 3 {
		if a.Remove(dir) != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

func (a *area) purge(id string) error {
	_, whole, err := binPath(id)
	if err != nil {
		return err
	}
	if err := a.RemoveAll(whole); err != nil {
		return err
	}
	if strings.HasPrefix(id, "smb/") {
		a.pruneBin(path.Dir(whole))
	}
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
// items until the bin fits its size limit. items must be sorted newest first.
func expired(items []binItem, p BinPolicy, now time.Time) (out []binItem) {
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

func (c *Core) cleanBins(ctx context.Context, j *Job) error {
	var errs []error
	for _, sh := range c.st.get().Shares {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a, err := c.openArea("share:" + sh.ID)
		if err != nil {
			j.logf("%s: skipped, %v", sh.Name, err)
			continue
		}
		items, err := a.binItems()
		n := 0
		for _, i := range expired(items, sh.Bin, time.Now()) {
			if e := a.purge(i.ID); e != nil {
				err = e
				break
			}
			n++
		}
		a.Close()
		if n > 0 || err != nil {
			j.logf("%s: removed %d expired items", sh.Name, n)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
