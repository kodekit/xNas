package core

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	cookieName  = "__Host-xnas"
	sessionIdle = 12 * time.Hour
	sessionMax  = 7 * 24 * time.Hour
	kdfRounds   = 600_000 // OWASP guidance for PBKDF2-HMAC-SHA256
	setupFile   = stateDir + "/setup-code"
)

type session struct {
	user          string
	created, seen time.Time
}

type auth struct {
	st       *store
	mu       sync.Mutex
	sessions map[string]*session // keyed by SHA-256 of the token
	fails    map[string]*failure
	kdf      chan struct{} // limits concurrent password hashing
	dummy    string
}

type failure struct {
	n     int
	until time.Time
}

func newAuth(st *store) *auth {
	d, _ := hashPassword(randHex(16))
	return &auth{st: st, sessions: map[string]*session{}, fails: map[string]*failure{}, kdf: make(chan struct{}, 2), dummy: d}
}

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	k, err := pbkdf2.Key(sha256.New, pw, salt, kdfRounds, 32)
	if err != nil {
		return "", err
	}
	e := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", kdfRounds, e.EncodeToString(salt), e.EncodeToString(k)), nil
}

func verifyPassword(hash, pw string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	n, err := strconv.Atoi(p[1])
	if err != nil || n < 1 || n > 10_000_000 {
		return false
	}
	salt, e1 := base64.RawStdEncoding.DecodeString(p[2])
	want, e2 := base64.RawStdEncoding.DecodeString(p[3])
	if e1 != nil || e2 != nil {
		return false
	}
	k, err := pbkdf2.Key(sha256.New, pw, salt, n, len(want))
	return err == nil && subtle.ConstantTimeCompare(k, want) == 1
}

func checkNewPassword(pw string) error {
	if utf8.RuneCountInString(pw) < 10 {
		return bad("the password needs at least 10 characters")
	}
	if len(pw) > 256 || !plainText(pw, 256) {
		return bad("the password is too long or contains control characters")
	}
	return nil
}

func (a *auth) check(r *http.Request) (string, bool) {
	ck, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	k, now := hashHex(ck.Value), time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[k]
	if s == nil {
		return "", false
	}
	if now.Sub(s.seen) > sessionIdle || now.Sub(s.created) > sessionMax {
		delete(a.sessions, k)
		return "", false
	}
	s.seen = now
	return s.user, true
}

// blocked and failed throttle guesses per client address and per account.
func (a *auth) blocked(keys ...string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	var w time.Duration
	for _, k := range keys {
		if f := a.fails[k]; f != nil {
			w = max(w, time.Until(f.until))
		}
	}
	return w
}

func (a *auth) failed(keys ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.fails) > 10_000 {
		for k, f := range a.fails {
			if time.Since(f.until) > time.Hour {
				delete(a.fails, k)
			}
		}
	}
	for _, k := range keys {
		f := a.fails[k]
		if f == nil || time.Since(f.until) > time.Hour {
			f = &failure{}
			a.fails[k] = f
		}
		f.n++
		f.until = time.Now()
		if f.n >= 5 {
			f.until = time.Now().Add(min(time.Second<<min(f.n-5, 10), 5*time.Minute))
		}
	}
}

func (a *auth) start(w http.ResponseWriter, user string) {
	tok := randHex(32)
	now := time.Now()
	a.mu.Lock()
	for k, s := range a.sessions {
		if now.Sub(s.seen) > sessionIdle {
			delete(a.sessions, k)
		}
	}
	a.sessions[hashHex(tok)] = &session{user: user, created: now, seen: now}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionMax.Seconds())})
}

func (a *auth) dropUser(user, except string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.sessions {
		if s.user == user && k != except {
			delete(a.sessions, k)
		}
	}
}

type credentials struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

func (c *Core) login(w http.ResponseWriter, r *http.Request) {
	ip := r.Header.Get("X-Forwarded-For")
	var in credentials
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	a := c.auth
	// The account key includes the address so that a stranger cannot lock the owner out.
	k1, k2 := "ip:"+ip, "acct:"+in.Name+"@"+ip
	if d := a.blocked(k1, k2); d > 0 {
		writeErr(w, &apiErr{http.StatusTooManyRequests, fmt.Sprintf("too many attempts; try again in %d seconds", int(d.Seconds())+1)})
		return
	}
	a.kdf <- struct{}{}
	defer func() { <-a.kdf }()
	hash, found := a.dummy, false
	for _, u := range c.st.get().Admins {
		if u.Name == in.Name {
			hash, found = u.Hash, true
		}
	}
	if len(in.Password) > 256 || !verifyPassword(hash, in.Password) || !found {
		a.failed(k1, k2)
		audit("-", ip, "sign-in", errors.New("wrong name or password"))
		writeErr(w, &apiErr{http.StatusUnauthorized, "wrong name or password"})
		return
	}
	a.mu.Lock()
	delete(a.fails, k1)
	delete(a.fails, k2)
	a.mu.Unlock()
	a.start(w, in.Name)
	audit(in.Name, ip, "sign-in", nil)
	writeJSON(w, 200, map[string]string{"user": in.Name})
}

func (c *Core) logout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(cookieName); err == nil {
		c.auth.mu.Lock()
		delete(c.auth.sessions, hashHex(ck.Value))
		c.auth.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Core) session(w http.ResponseWriter, r *http.Request) {
	name, _ := c.auth.check(r)
	host, _ := os.Hostname()
	writeJSON(w, 200, map[string]any{"user": name, "setup": len(c.st.get().Admins) == 0, "hostname": host, "version": Version})
}

func ensureSetupCode() error {
	if _, err := os.Stat(setupFile); err == nil {
		return nil
	}
	h := strings.ToUpper(randHex(8))
	return writeAtomic(setupFile, []byte(h[:4]+"-"+h[4:8]+"-"+h[8:12]+"-"+h[12:]+"\n"), 0o600)
}

// setup creates the first administrator. It needs the code that only root on the
// server can read, so nobody else on the network can claim a fresh install.
func (c *Core) setup(w http.ResponseWriter, r *http.Request) {
	ip := r.Header.Get("X-Forwarded-For")
	var in credentials
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if d := c.auth.blocked("setup"); d > 0 {
		writeErr(w, &apiErr{http.StatusTooManyRequests, "too many attempts; wait a moment"})
		return
	}
	code, err := os.ReadFile(setupFile)
	if err != nil || len(c.st.get().Admins) > 0 {
		writeErr(w, conflict("setup is already complete"))
		return
	}
	norm := func(s string) string { return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", "")) }
	if subtle.ConstantTimeCompare([]byte(norm(string(code))), []byte(norm(in.Code))) != 1 {
		c.auth.failed("setup")
		writeErr(w, bad("the setup code is not correct"))
		return
	}
	if !reUser.MatchString(in.Name) {
		writeErr(w, bad("use 1 to 31 lowercase letters, digits, - or _ for the name"))
		return
	}
	if err := checkNewPassword(in.Password); err != nil {
		writeErr(w, err)
		return
	}
	h, err := hashPassword(in.Password)
	if err == nil {
		err = c.st.update(func(s *State) error {
			if len(s.Admins) > 0 {
				return conflict("setup is already complete")
			}
			s.Admins = []Admin{{in.Name, h}}
			return nil
		})
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	os.Remove(setupFile)
	audit(in.Name, ip, "first setup", nil)
	c.auth.start(w, in.Name)
	writeJSON(w, 200, map[string]string{"user": in.Name})
}

func (c *Core) changePassword(r *http.Request, in struct {
	Current string `json:"current"`
	New     string `json:"new"`
}) (any, error) {
	name := actor(r)
	key := "pw:" + name
	if c.auth.blocked(key) > 0 {
		return nil, &apiErr{http.StatusTooManyRequests, "too many attempts; wait a moment"}
	}
	c.auth.kdf <- struct{}{}
	defer func() { <-c.auth.kdf }()
	ok := false
	for _, a := range c.st.get().Admins {
		ok = ok || a.Name == name && len(in.Current) <= 256 && verifyPassword(a.Hash, in.Current)
	}
	if !ok {
		c.auth.failed(key)
		return nil, bad("the current password is not correct")
	}
	if err := checkNewPassword(in.New); err != nil {
		return nil, err
	}
	h, err := hashPassword(in.New)
	if err != nil {
		return nil, err
	}
	err = c.st.update(func(s *State) error {
		for i := range s.Admins {
			if s.Admins[i].Name == name {
				s.Admins[i].Hash = h
			}
		}
		return nil
	})
	if err == nil {
		ck, _ := r.Cookie(cookieName)
		c.auth.dropUser(name, hashHex(ck.Value))
	}
	return nil, err
}

// setAdminPassword backs "xnas reset-password", available only to local root.
func (c *Core) setAdminPassword(name, pw string) error {
	if !reUser.MatchString(name) {
		return bad("invalid name")
	}
	if err := checkNewPassword(pw); err != nil {
		return err
	}
	h, err := hashPassword(pw)
	if err != nil {
		return err
	}
	err = c.st.update(func(s *State) error {
		for i := range s.Admins {
			if s.Admins[i].Name == name {
				s.Admins[i].Hash = h
				return nil
			}
		}
		return bad("there is no administrator called %s", name)
	})
	if err == nil {
		c.auth.dropUser(name, "")
	}
	return err
}
