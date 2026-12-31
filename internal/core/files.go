package core

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// area is an opened, verified folder tree. Every file operation goes through
// os.Root, so neither ".." nor a symlink planted by a client can leave it.
type area struct {
	*os.Root
	share    *Share // nil for Docker volumes
	readOnly bool
	uid, gid int
}

// openArea accepts "share:<id>" or "volume:<name>" (read-only).
func (c *Core) openArea(ref string) (*area, error) {
	kind, id, _ := strings.Cut(ref, ":")
	switch kind {
	case "share":
		s := c.st.get()
		sh := s.share(id)
		if sh == nil {
			return nil, errNotFound
		}
		if !c.runtime().Shares[id] {
			return nil, conflict("share %s is offline because its storage is not available", sh.Name)
		}
		m, err := openMount(s.backingMount(sh.Backing))
		if err != nil {
			return nil, err
		}
		defer m.Close()
		r, err := m.OpenRoot(sh.Dir)
		if err != nil {
			return nil, err
		}
		return &area{Root: r, share: sh, uid: c.uid, gid: c.gid}, nil
	case "volume":
		p, err := c.docker.volumePath(id)
		if err != nil {
			return nil, err
		}
		r, err := os.OpenRoot(p)
		if err != nil {
			return nil, conflict("the volume cannot be opened")
		}
		return &area{Root: r, readOnly: true}, nil
	}
	return nil, bad("unknown location")
}

// rel cleans a client path. The recycle bin folder is only reachable through its own API.
func rel(p string) (string, error) {
	if !utf8.ValidString(p) || strings.ContainsRune(p, 0) || len(p) > 4096 {
		return "", bad("invalid path")
	}
	c := path.Clean("/" + p)[1:]
	if c == "" {
		return ".", nil
	}
	if first, _, _ := strings.Cut(c, "/"); isBin(first) {
		return "", bad("open Deleted files to see this folder")
	}
	return c, nil
}

func relItem(p string) (string, error) {
	c, err := rel(p)
	if err == nil && c == "." {
		return "", bad("choose a file or folder")
	}
	return c, err
}

func fileName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") || len(n) > 255 || !utf8.ValidString(n) || !plainText(n, 255) || isBin(n) {
		return bad("that name is not allowed")
	}
	return nil
}

func (a *area) write() error {
	if a.readOnly {
		return bad("this location is read-only")
	}
	return nil
}

// own gives new entries the same owner and mode as files written over SMB.
func (a *area) own(p string, dir bool) error {
	m := os.FileMode(0o660)
	if dir {
		m = 0o770 | os.ModeSetgid
	}
	return errors.Join(a.Lchown(p, a.uid, a.gid), a.Chmod(p, m))
}

type entry struct {
	Name  string    `json:"name"`
	Dir   bool      `json:"dir"`
	Link  bool      `json:"link,omitempty"`
	Size  int64     `json:"size"`
	MTime time.Time `json:"mtime"`
	Mode  string    `json:"mode"`
	Owner string    `json:"owner"`
	Group string    `json:"group"`
}

const maxEntries = 10_000

type nameCache struct{ u, g map[uint32]string }

func (n *nameCache) of(st fs.FileInfo) (string, string) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ""
	}
	if _, ok := n.u[sys.Uid]; !ok {
		n.u[sys.Uid] = strconv.Itoa(int(sys.Uid))
		if u, err := user.LookupId(n.u[sys.Uid]); err == nil {
			n.u[sys.Uid] = u.Username
		}
	}
	if _, ok := n.g[sys.Gid]; !ok {
		n.g[sys.Gid] = strconv.Itoa(int(sys.Gid))
		if g, err := user.LookupGroupId(n.g[sys.Gid]); err == nil {
			n.g[sys.Gid] = g.Name
		}
	}
	return n.u[sys.Uid], n.g[sys.Gid]
}

func (c *Core) listFiles(r *http.Request) (any, error) {
	a, err := c.openArea(r.URL.Query().Get("root"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	p, err := rel(r.URL.Query().Get("path"))
	if err != nil {
		return nil, err
	}
	f, err := a.Open(p)
	if err != nil {
		return nil, fileErr(err)
	}
	defer f.Close()
	des, err := f.ReadDir(maxEntries + 1)
	if err != nil && err != io.EOF {
		return nil, fileErr(err)
	}
	truncated := len(des) > maxEntries
	if truncated {
		des = des[:maxEntries]
	}
	nc := nameCache{map[uint32]string{}, map[uint32]string{}}
	out := []entry{}
	for _, de := range des {
		if p == "." && isBin(de.Name()) || strings.HasPrefix(de.Name(), ".xnas-upload-") {
			continue
		}
		st, err := de.Info()
		if err != nil {
			continue
		}
		e := entry{Name: de.Name(), Dir: st.IsDir(), Link: st.Mode()&os.ModeSymlink != 0, Size: st.Size(), MTime: st.ModTime(), Mode: st.Mode().Perm().String()}
		e.Owner, e.Group = nc.of(st)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	res := map[string]any{"entries": out, "truncated": truncated, "readOnly": a.readOnly}
	if a.share != nil {
		m := c.st.get().backingMount(a.share.Backing)
		used, total, free := fsUsage(m)
		res["used"], res["total"], res["free"] = used, total, free
	}
	return res, nil
}

func fileErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errNotFound
	case errors.Is(err, fs.ErrExist):
		return conflict("something with that name already exists")
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return conflict("the disk is full")
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return bad("%s", pe.Err.Error())
	}
	return err
}

// ---- download ----

// inlineTypes may be shown in the browser. Everything else, notably HTML and SVG,
// is always sent as an attachment.
var inlineTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".flac": "audio/flac", ".ogg": "audio/ogg", ".wav": "audio/wav",
	".txt": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".nfo": "text/plain; charset=utf-8", ".srt": "text/plain; charset=utf-8",
	".json": "text/plain; charset=utf-8", ".yaml": "text/plain; charset=utf-8", ".yml": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8", ".conf": "text/plain; charset=utf-8", ".ini": "text/plain; charset=utf-8",
}

func attachment(name string) string {
	return "attachment; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
}

func (c *Core) download(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	a, err := c.openArea(q.Get("root"))
	if err != nil {
		return err
	}
	defer a.Close()
	paths := q["path"]
	if len(paths) == 0 || len(paths) > 1000 {
		return bad("choose something to download")
	}
	var clean []string
	for _, p := range paths {
		cp, err := relItem(p)
		if err != nil {
			return err
		}
		clean = append(clean, cp)
	}
	if len(clean) == 1 {
		st, err := a.Lstat(clean[0])
		if err != nil {
			return fileErr(err)
		}
		if !st.IsDir() && !st.Mode().IsRegular() {
			return bad("links and special files cannot be downloaded")
		}
		if !st.IsDir() {
			f, err := openRegular(a.Root, clean[0])
			if err != nil {
				return fileErr(err)
			}
			defer f.Close()
			name := path.Base(clean[0])
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", attachment(name))
			if t := inlineTypes[strings.ToLower(path.Ext(name))]; t != "" && q.Get("inline") == "1" {
				w.Header().Set("Content-Type", t)
				w.Header().Set("Content-Disposition", "inline")
			}
			w.Header().Set("Cache-Control", "private, no-cache")
			http.ServeContent(w, r, "", st.ModTime(), f)
			return nil
		}
	}
	name := "files.zip"
	if len(clean) == 1 {
		name = path.Base(clean[0]) + ".zip"
	}
	w.Header().Set("Content-Type", mime.TypeByExtension(".zip"))
	w.Header().Set("Content-Disposition", attachment(name))
	zw := zip.NewWriter(w)
	for _, p := range clean {
		base := path.Dir(p)
		err := walk(a.Root, p, func(p string, st fs.FileInfo) error {
			if r.Context().Err() != nil {
				return r.Context().Err()
			}
			rn := strings.TrimPrefix(p, base+"/")
			if st.IsDir() {
				_, err := zw.CreateHeader(&zip.FileHeader{Name: rn + "/", Modified: st.ModTime()})
				return err
			}
			if !st.Mode().IsRegular() {
				return nil
			}
			f, err := openRegular(a.Root, p)
			if err != nil {
				return err
			}
			defer f.Close()
			fw, err := zw.CreateHeader(&zip.FileHeader{Name: rn, Modified: st.ModTime(), Method: zip.Store})
			if err != nil {
				return err
			}
			_, err = io.Copy(fw, f)
			return err
		})
		if err != nil {
			// Headers are gone; abort the connection so the client sees a broken download.
			panic(http.ErrAbortHandler)
		}
	}
	if err := zw.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

// openRegular never blocks on a FIFO and never follows a final symlink.
func openRegular(r *os.Root, p string) (*os.File, error) {
	f, err := r.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, bad("not a regular file")
	}
	return f, nil
}

// walk visits p and everything below it without following symlinks.
func walk(r *os.Root, p string, fn func(string, fs.FileInfo) error) error {
	st, err := r.Lstat(p)
	if err != nil {
		return err
	}
	if err := fn(p, st); err != nil {
		return err
	}
	if !st.IsDir() {
		return nil
	}
	f, err := r.Open(p)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		if err := walk(r, path.Join(p, n), fn); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ---- upload ----

func (c *Core) upload(r *http.Request) (any, error) {
	q := r.URL.Query()
	a, err := c.openArea(q.Get("root"))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	if err := a.write(); err != nil {
		return nil, err
	}
	p, err := relItem(q.Get("path"))
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(p, "/") {
		if err := fileName(part); err != nil {
			return nil, err
		}
	}
	if r.ContentLength < 0 {
		return nil, &apiErr{http.StatusLengthRequired, "the upload size is required"}
	}
	if st, err := a.Lstat(p); err == nil && (st.IsDir() || q.Get("overwrite") != "1") {
		return nil, conflict("%s already exists", path.Base(p))
	}
	if _, _, free := fsUsage(c.st.get().backingMount(a.share.Backing)); r.ContentLength > free {
		return nil, conflict("not enough free space")
	}
	dir := path.Dir(p)
	if err := a.mkdirs(dir); err != nil {
		return nil, fileErr(err)
	}
	tmp := path.Join(dir, ".xnas-upload-"+randHex(8))
	f, err := a.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fileErr(err)
	}
	defer a.Remove(tmp) // a no-op after the rename
	n, err := io.Copy(f, r.Body)
	if err == nil && n != r.ContentLength {
		err = bad("the upload was interrupted")
	}
	if e := errors.Join(err, f.Sync(), f.Close()); e != nil {
		return nil, fileErr(e)
	}
	if err := a.own(tmp, false); err != nil {
		return nil, fileErr(err)
	}
	if ms, err := strconv.ParseInt(q.Get("mtime"), 10, 64); err == nil && ms > 0 {
		t := time.UnixMilli(ms)
		a.Chtimes(tmp, t, t)
	}
	if q.Get("overwrite") != "1" {
		if _, err := a.Lstat(p); err == nil {
			return nil, conflict("%s already exists", path.Base(p))
		}
	}
	return nil, fileErr(a.Rename(tmp, p))
}

// mkdirs creates missing parents with share ownership.
func (a *area) mkdirs(dir string) error {
	if dir == "." {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		err := a.Mkdir(cur, 0o770)
		if err == nil {
			err = a.own(cur, true)
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// ---- changes ----

type fileReq struct {
	Root  string   `json:"root"`
	Paths []string `json:"paths"`
	Path  string   `json:"path"`
	Name  string   `json:"name"`
	To    string   `json:"to"`    // destination root
	ToDir string   `json:"toDir"` // destination folder
	Purge bool     `json:"purge"` // skip the recycle bin
}

func (c *Core) mkdir(r *http.Request, in fileReq) (any, error) {
	a, err := c.openArea(in.Root)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	if err := errors.Join(a.write(), fileName(in.Name)); err != nil {
		return nil, err
	}
	dir, err := rel(in.Path)
	if err != nil {
		return nil, err
	}
	p := path.Join(dir, in.Name)
	if err := a.Mkdir(p, 0o770); err != nil {
		return nil, fileErr(err)
	}
	return nil, a.own(p, true)
}

func (c *Core) rename(r *http.Request, in fileReq) (any, error) {
	a, err := c.openArea(in.Root)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	if err := errors.Join(a.write(), fileName(in.Name)); err != nil {
		return nil, err
	}
	p, err := relItem(in.Path)
	if err != nil {
		return nil, err
	}
	to := path.Join(path.Dir(p), in.Name)
	if st, err := a.Lstat(to); err == nil {
		old, e := a.Lstat(p)
		if e != nil || !os.SameFile(st, old) {
			return nil, conflict("%s already exists", in.Name)
		}
	}
	return nil, fileErr(a.Rename(p, to))
}

func (c *Core) deleteFiles(r *http.Request, in fileReq) (any, error) {
	if len(in.Paths) == 0 {
		return nil, bad("choose something to delete")
	}
	a, err := c.openArea(in.Root)
	if err != nil {
		return nil, err
	}
	if err := a.write(); err != nil {
		a.Close()
		return nil, err
	}
	var ps []string
	for _, p := range in.Paths {
		cp, err := relItem(p)
		if err != nil {
			a.Close()
			return nil, err
		}
		ps = append(ps, cp)
	}
	if !in.Purge {
		defer a.Close()
		if !a.share.Bin.Enabled {
			return nil, conflict("this share does not keep deleted files; confirm permanent deletion")
		}
		for _, p := range ps {
			if err := a.discard(p, actor(r), p); err != nil {
				return nil, fileErr(err)
			}
		}
		return nil, nil
	}
	j, err := c.jobs.start("files", fmt.Sprintf("Permanently delete %s", summary(ps)), true, c.fileLocks(a), func(ctx context.Context, j *Job) error {
		defer a.Close()
		for _, p := range ps {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := a.RemoveAll(p); err != nil {
				return fileErr(err)
			}
			j.logf("Deleted %s", p)
		}
		return nil
	})
	if err != nil {
		a.Close()
	}
	return j, err
}

func summary(ps []string) string {
	if len(ps) == 1 {
		return path.Base(ps[0])
	}
	return fmt.Sprintf("%d items", len(ps))
}

func (c *Core) fileLocks(as ...*area) (l []string) {
	for _, a := range as {
		if a.share != nil {
			l = append(l, "share:"+a.share.ID, "backing:"+a.share.Backing)
			if p := c.st.get().pool(a.share.Backing); p != nil {
				for _, d := range p.Disks {
					l = append(l, "backing:"+d)
				}
			}
		}
	}
	return
}

func (c *Core) moveFiles(r *http.Request, in fileReq) (any, error) { return c.transfer(in, true) }
func (c *Core) copyFiles(r *http.Request, in fileReq) (any, error) { return c.transfer(in, false) }

func (c *Core) transfer(in fileReq, move bool) (any, error) {
	if len(in.Paths) == 0 {
		return nil, bad("choose something first")
	}
	src, err := c.openArea(in.Root)
	if err != nil {
		return nil, err
	}
	dst, err := c.openArea(in.To)
	if err != nil {
		src.Close()
		return nil, err
	}
	done := func() { src.Close(); dst.Close() }
	fail := func(err error) (any, error) { done(); return nil, err }
	if err := dst.write(); err != nil {
		return fail(err)
	}
	if move && src.readOnly {
		return fail(bad("the source is read-only"))
	}
	same := in.Root == in.To
	dir, err := rel(in.ToDir)
	if err != nil {
		return fail(err)
	}
	if st, err := dst.Stat(dir); err != nil || !st.IsDir() {
		return fail(bad("the destination folder does not exist"))
	}
	type pair struct{ from, to string }
	var ps []pair
	taken := map[string]bool{}
	for _, p := range in.Paths {
		from, err := relItem(p)
		if err != nil {
			return fail(err)
		}
		if same && (dir == from || strings.HasPrefix(dir+"/", from+"/")) {
			return fail(bad("a folder cannot be placed inside itself"))
		}
		to := path.Join(dir, path.Base(from))
		if _, err := dst.Lstat(to); err == nil || taken[to] {
			if move || !same {
				return fail(conflict("%s already exists in the destination", path.Base(to)))
			}
			if to, err = freeName(dst.Root, to); err != nil {
				return fail(err)
			}
		}
		taken[to] = true
		ps = append(ps, pair{from, to})
	}
	if move && same {
		defer done()
		for _, p := range ps {
			if err := src.Rename(p.from, p.to); err != nil {
				return nil, fileErr(err)
			}
		}
		return nil, nil
	}
	verb := "Copy"
	if move {
		verb = "Move"
	}
	j, err := c.jobs.start("files", verb+" "+summary(in.Paths), true, c.fileLocks(src, dst), func(ctx context.Context, j *Job) error {
		defer done()
		var total, copied int64
		for _, p := range ps {
			if err := walk(src.Root, p.from, func(_ string, st fs.FileInfo) error {
				if st.Mode().IsRegular() {
					total += st.Size()
				}
				return ctx.Err()
			}); err != nil {
				return fileErr(err)
			}
		}
		if _, _, free := fsUsage(c.st.get().backingMount(dst.share.Backing)); total > free {
			return conflict("not enough free space in the destination")
		}
		for _, p := range ps {
			skipped := 0
			err := walk(src.Root, p.from, func(f string, st fs.FileInfo) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				to := p.to + strings.TrimPrefix(f, p.from)
				switch {
				case st.IsDir():
					if err := dst.Mkdir(to, 0o770); err != nil {
						return err
					}
					return dst.own(to, true)
				case st.Mode().IsRegular():
					return copyFile(ctx, src.Root, f, dst, to, st, func(n int64) {
						if copied += n; total > 0 {
							j.setProgress(int(copied * 100 / total))
						}
					})
				}
				skipped++
				return nil
			})
			if err != nil {
				dst.RemoveAll(p.to) // only what this job created
				return fileErr(err)
			}
			if skipped > 0 {
				j.logf("%s: skipped %d links or special files", p.from, skipped)
			}
			if move {
				if skipped > 0 {
					return fmt.Errorf("copied %s but kept the original, because it contains links that were not copied", p.from)
				}
				if err := src.RemoveAll(p.from); err != nil {
					return fileErr(err)
				}
			}
			j.logf("%s %s", verb, p.from)
		}
		return nil
	})
	if err != nil {
		done()
	}
	return j, err
}

func freeName(r *os.Root, p string) (string, error) {
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	if path.Base(p) == ext { // dotfile
		stem, ext = p, ""
	}
	for i := 1; i < 1000; i++ {
		n := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := r.Lstat(n); errors.Is(err, fs.ErrNotExist) {
			return n, nil
		}
	}
	return "", conflict("too many copies with the same name")
}

func copyFile(ctx context.Context, src *os.Root, from string, dst *area, to string, st fs.FileInfo, tick func(int64)) error {
	in, err := openRegular(src, from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dst.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var n int64
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		var k int64
		k, err = io.CopyN(out, in, 16<<20)
		n += k
		tick(k)
		if err != nil {
			break
		}
	}
	if err == io.EOF {
		err = nil
	}
	if now, e := in.Stat(); err == nil && (e != nil || now.Size() != n) {
		err = fmt.Errorf("%s changed while it was being copied", from)
	}
	if e := errors.Join(err, out.Sync(), out.Close()); e != nil {
		return e
	}
	if err := dst.own(to, false); err != nil {
		return err
	}
	return dst.Chtimes(to, st.ModTime(), st.ModTime())
}

// fixPerms gives existing files in a share the owner group and modes xNas expects.
func (c *Core) fixPerms(r *http.Request) (any, error) {
	a, err := c.openArea("share:" + r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	j, err := c.jobs.start("files", "Repair permissions on "+a.share.Name, true, c.fileLocks(a), func(ctx context.Context, j *Job) error {
		defer a.Close()
		n := 0
		err := walk(a.Root, ".", func(p string, st fs.FileInfo) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !st.IsDir() && !st.Mode().IsRegular() {
				return nil
			}
			n++
			m := st.Mode().Perm()&0o770 | 0o660
			if st.IsDir() {
				m |= 0o770 | os.ModeSetgid
			}
			return errors.Join(a.Lchown(p, -1, a.gid), a.Chmod(p, m))
		})
		j.logf("%d files and folders updated", n)
		return err
	})
	if err != nil {
		a.Close()
	}
	return j, err
}
