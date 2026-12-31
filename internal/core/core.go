// Package core is the privileged part of xNas. It listens only on a local unix
// socket, authenticates every request itself and performs typed operations.
package core

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

var Version = "0.1.1"

const (
	stateDir   = "/var/lib/xnas"
	syncDir    = "/var/lib/xnas-sync"
	etcDir     = "/etc/xnas"
	disksDir   = "/srv/xnas/disks"
	poolsDir   = "/srv/xnas/pools"
	unitDir    = "/etc/systemd/system"
	SocketPath = "/run/xnas/core.sock"
	shareUser  = "xnas-share"
	binDir     = ".recycle"
	oldBinDir  = ".xnas-bin" // xNas 0.1.0
)

type Core struct {
	st     *store
	auth   *auth
	jobs   *jobs
	docker *dockerClient
	met    *metrics
	gen    *generated

	opMu sync.Mutex // serialises everything that changes disks, mounts or service config
	kick chan struct{}

	rtMu sync.RWMutex
	rt   runtimeState

	uid, gid int // xnas-share
	net      netState

	smartMu sync.Mutex
	smart   map[string]*smartInfo
}

// runtimeState is what the last reconcile observed.
type runtimeState struct {
	Disks  map[string]diskStatus
	Pools  map[string]poolStatus
	Shares map[string]bool
	Errors map[string]string // service config problems keyed by area
	At     time.Time
}

type apiErr struct {
	Status int
	Msg    string
}

func (e *apiErr) Error() string { return e.Msg }
func bad(f string, a ...any) error {
	return &apiErr{http.StatusBadRequest, fmt.Sprintf(f, a...)}
}
func conflict(f string, a ...any) error {
	return &apiErr{http.StatusConflict, fmt.Sprintf(f, a...)}
}

var errNotFound = &apiErr{http.StatusNotFound, "not found"}

func Run(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("xnas core must run as root")
	}
	syscall.Umask(0o027)
	for d, m := range map[string]os.FileMode{
		stateDir: 0o700, stateDir + "/stacks": 0o700, stateDir + "/snapraid": 0o700, stateDir + "/backups": 0o700,
		etcDir: 0o755, etcDir + "/samba": 0o755, etcDir + "/snapraid": 0o755,
		disksDir: 0o755, poolsDir: 0o755, "/etc/exports.d": 0o755,
	} {
		if err := os.MkdirAll(d, m); err != nil {
			return err
		}
		os.Chmod(d, m)
	}
	os.Chmod("/srv/xnas", 0o755)
	st, err := loadStore(stateDir + "/state.json")
	if err != nil {
		return err
	}
	c := &Core{st: st, kick: make(chan struct{}, 1), smart: map[string]*smartInfo{}, docker: newDocker(), met: newMetrics()}
	u, err := user.Lookup(shareUser)
	if err != nil {
		return fmt.Errorf("system user %s is missing; run install.sh again: %w", shareUser, err)
	}
	c.uid, _ = strconv.Atoi(u.Uid)
	c.gid, _ = strconv.Atoi(u.Gid)
	if c.uid == 0 || c.gid == 0 {
		return errors.New("the share account must not be root")
	}
	c.auth = newAuth(st)
	c.jobs = newJobs(stateDir + "/jobs.json")
	c.gen = loadGenerated(stateDir + "/generated.json")
	if len(st.get().Admins) == 0 {
		if err := ensureSetupCode(); err != nil {
			return err
		}
	}

	os.MkdirAll(filepath.Dir(SocketPath), 0o755)
	os.Remove(SocketPath)
	l, err := net.Listen("unix", SocketPath)
	if err != nil {
		return err
	}
	g, err := user.LookupGroup("xnas")
	if err != nil {
		return err
	}
	gid, _ := strconv.Atoi(g.Gid)
	if err := errors.Join(os.Chown(SocketPath, 0, gid), os.Chmod(SocketPath, 0o660)); err != nil {
		return err
	}

	go c.met.loop(ctx)
	c.resumeNetwork(ctx)
	c.reconcile()
	go func() {
		if err := c.eachShare(ctx, (*area).upgradeBin); err != nil {
			log.Printf("deleted files of an earlier version: %v", err)
		}
	}()
	go c.reconcileLoop(ctx)
	go c.watchDevices(ctx)
	go c.smartLoop(ctx)

	srv := &http.Server{
		Handler:           c.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, peerUID(conn))
		},
	}
	go func() {
		<-ctx.Done()
		c.jobs.cancelAll()
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	notifyReady()
	log.Printf("xnas core %s ready", Version)
	if err := srv.Serve(l); err != http.ErrServerClosed {
		return err
	}
	c.jobs.wait(30 * time.Second)
	return nil
}

type peerKey struct{}

func peerUID(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1
	}
	uid := -1
	raw.Control(func(fd uintptr) {
		if cr, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
			uid = int(cr.Uid)
		}
	})
	return uid
}

func notifyReady() {
	if s := os.Getenv("NOTIFY_SOCKET"); s != "" {
		if s[0] == '@' {
			s = "\x00" + s[1:]
		}
		if c, err := net.Dial("unixgram", s); err == nil {
			c.Write([]byte("READY=1"))
			c.Close()
		}
	}
}

// ---- HTTP plumbing ----

type handler func(r *http.Request) (any, error)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := encode(w, v); err != nil {
		log.Printf("response: %v", err)
		panic(http.ErrAbortHandler) // never pass off a broken answer as complete
	}
}

// encode writes empty lists as [] rather than null, which the interface relies on.
func encode(w io.Writer, v any) error {
	return jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1(), jsonv2.FormatNilSliceAsNull(false))
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiErr
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, map[string]string{"error": ae.Msg})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

func (c *Core) api(h handler) http.HandlerFunc {
	return c.raw(func(w http.ResponseWriter, r *http.Request) error {
		v, err := h(r)
		if err != nil {
			return err
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		writeJSON(w, 200, v)
		return nil
	})
}

// raw wraps an authenticated handler that writes its own response.
func (c *Core) raw(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				log.Printf("panic in %s %s: %v", r.Method, r.URL.Path, p)
				writeErr(w, errors.New("internal error"))
			}
		}()
		name, ok := c.auth.check(r)
		if !ok {
			writeErr(w, &apiErr{http.StatusUnauthorized, "sign in required"})
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), userKey{}, name))
		err := h(w, r)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			audit(name, r.Header.Get("X-Forwarded-For"), r.Method+" "+r.URL.Path, err)
		}
		if err != nil {
			writeErr(w, err)
		}
	}
}

type userKey struct{}

func actor(r *http.Request) string { s, _ := r.Context().Value(userKey{}).(string); return s }

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return bad("invalid request: %v", err)
	}
	return nil
}

func in[T any](h func(*http.Request, T) (any, error)) handler {
	return func(r *http.Request) (any, error) {
		var v T
		if err := decode(r, &v); err != nil {
			return nil, err
		}
		return h(r, v)
	}
}

// ---- audit log ----

var auditMu sync.Mutex

type auditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	IP     string    `json:"ip"`
	Action string    `json:"action"`
	OK     bool      `json:"ok"`
	Detail string    `json:"detail,omitempty"`
}

func audit(user, ip, action string, err error) {
	e := auditEntry{Time: time.Now(), User: user, IP: ip, Action: action, OK: err == nil}
	if err != nil {
		e.Detail = err.Error()
	}
	b, _ := json.Marshal(e)
	auditMu.Lock()
	defer auditMu.Unlock()
	p := stateDir + "/audit.log"
	if st, err := os.Stat(p); err == nil && st.Size() > 8<<20 {
		os.Rename(p, p+".1")
	}
	f, ferr := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if ferr != nil {
		log.Printf("audit: %v", ferr)
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}
