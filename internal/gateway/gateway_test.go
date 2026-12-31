package gateway

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (http.Handler, *http.Request) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	seen := &http.Request{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { *seen = *r })}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	h, err := Handler(sock)
	if err != nil {
		t.Fatal(err)
	}
	return h, seen
}

func do(h http.Handler, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://nas.local"+path, nil)
	r.RemoteAddr = "192.0.2.7:1234"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestClientCannotForgeItsAddress(t *testing.T) {
	h, seen := setup(t)
	do(h, "GET", "/api/x", map[string]string{"X-Forwarded-For": "127.0.0.1"})
	if got := seen.Header.Values("X-Forwarded-For"); len(got) != 1 || got[0] != "192.0.2.7" {
		t.Errorf("address seen by the core: %v", got)
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	h, _ := setup(t)
	if c := do(h, "POST", "/api/x", map[string]string{"Sec-Fetch-Site": "cross-site"}).Code; c != 403 {
		t.Errorf("cross-site POST answered %d", c)
	}
	if c := do(h, "POST", "/api/x", map[string]string{"Origin": "https://evil.example"}).Code; c != 403 {
		t.Errorf("foreign origin answered %d", c)
	}
	if c := do(h, "POST", "/api/x", map[string]string{"Sec-Fetch-Site": "same-origin"}).Code; c != 200 {
		t.Errorf("same-origin POST answered %d", c)
	}
}

func TestOnlyTheApiReachesTheCore(t *testing.T) {
	h, seen := setup(t)
	for _, p := range []string{"/local/run/daily", "/api/../local/run/daily", "/"} {
		*seen = http.Request{}
		do(h, "GET", p, nil)
		if seen.URL != nil && !strings.HasPrefix(seen.URL.Path, "/api/") {
			t.Errorf("%s reached the core as %s", p, seen.URL.Path)
		}
	}
	w := do(h, "GET", "/disks", nil)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("interface: %d %v", w.Code, w.Header())
	}
	if do(h, "GET", "/js/none.js", nil).Code != 404 {
		t.Error("missing file does not answer 404")
	}
}
