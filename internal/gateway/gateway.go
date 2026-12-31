// Package gateway is the unprivileged, network-facing part of xNas. It terminates
// TLS, serves the interface and forwards /api/ to the core socket. It holds no
// credentials: the core checks the session of every request itself.
package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io/fs"
	"log"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed ui
var ui embed.FS

const (
	userTLS  = "/etc/xnas/tls" // optional cert.pem and key.pem supplied by the administrator
	stateDir = "/var/lib/xnas-web"
	uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
)

func Run(ctx context.Context, listen, socket string) error {
	h, err := Handler(socket)
	if err != nil {
		return err
	}
	certs := &certStore{}
	if _, err := certs.get(nil); err != nil {
		return err
	}
	srv := &http.Server{
		Addr: listen, Handler: h,
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.get},
		ErrorLog:  log.New(quiet{}, "", 0),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Printf("xnas web listening on https://%s", listen)
	if err := srv.ListenAndServeTLS("", ""); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// quiet drops the handshake noise that self-signed certificates and port scans cause.
type quiet struct{}

func (quiet) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), "TLS handshake error") {
		log.Print(strings.TrimSpace(string(p)))
	}
	return len(p), nil
}

// Handler builds the public HTTP handler.
func Handler(socket string) (http.Handler, error) {
	target := &url.URL{Scheme: "http", Host: "core"}
	proxy := &httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
			},
			MaxIdleConns: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: time.Minute, DisableCompression: true,
		},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			ip, _, _ := net.SplitHostPort(r.In.RemoteAddr)
			r.Out.Header.Set("X-Forwarded-For", ip) // client-supplied values were already dropped
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			log.Printf("core: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`{"error":"the xNas core service is not responding"}`))
		},
	}
	static, err := staticFiles()
	if err != nil {
		return nil, err
	}
	csrf := http.NewCrossOriginProtection()
	api := csrf.Handler(proxy)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
			api.ServeHTTP(w, r)
			return
		}
		h.Set("Content-Security-Policy", uiPolicy)
		static.ServeHTTP(w, r)
	}), nil
}

type file struct {
	body  []byte
	ctype string
	etag  string
}

func staticFiles() (http.Handler, error) {
	files := map[string]file{}
	err := fs.WalkDir(ui, "ui", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := ui.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		t := map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml"}[path.Ext(p)]
		if t == "" {
			t = mime.TypeByExtension(path.Ext(p))
		}
		files["/"+strings.TrimPrefix(p, "ui/")] = file{b, t, `"` + hex.EncodeToString(sum[:12]) + `"`}
		return nil
	})
	if err != nil {
		return nil, err
	}
	index, ok := files["/index.html"]
	if !ok {
		return nil, errors.New("interface files are missing")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		f, ok := files[r.URL.Path]
		if !ok {
			if path.Ext(r.URL.Path) != "" {
				http.NotFound(w, r)
				return
			}
			f = index
		}
		w.Header().Set("Content-Type", f.ctype)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", f.etag)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(f.body)))
	}), nil
}

// ---- certificates ----

type certStore struct {
	mu      sync.Mutex
	cert    *tls.Certificate
	checked time.Time
}

func (s *certStore) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cert != nil && time.Since(s.checked) < time.Minute {
		return s.cert, nil
	}
	c, err := loadCert()
	if err != nil {
		if s.cert != nil { // keep serving the previous one
			log.Printf("certificate: %v", err)
			s.checked = time.Now()
			return s.cert, nil
		}
		return nil, err
	}
	s.cert, s.checked = c, time.Now()
	return c, nil
}

func loadCert() (*tls.Certificate, error) {
	if _, err := os.Stat(userTLS + "/cert.pem"); err == nil {
		c, err := tls.LoadX509KeyPair(userTLS+"/cert.pem", userTLS+"/key.pem")
		if err == nil {
			return &c, nil
		}
		log.Printf("ignoring %s: %v", userTLS, err)
	}
	cf, kf := filepath.Join(stateDir, "cert.pem"), filepath.Join(stateDir, "key.pem")
	if c, err := tls.LoadX509KeyPair(cf, kf); err == nil && c.Leaf != nil && time.Until(c.Leaf.NotAfter) > 30*24*time.Hour {
		return &c, nil
	}
	cert, key, err := selfSigned()
	if err != nil {
		return nil, err
	}
	if err := errors.Join(os.WriteFile(kf, key, 0o600), os.WriteFile(cf, cert, 0o644)); err != nil {
		return nil, err
	}
	c, err := tls.X509KeyPair(cert, key)
	return &c, err
}

func selfSigned() (cert, key []byte, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, nil, err
	}
	host, _ := os.Hostname()
	t := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: host, Organization: []string{"xNas self-signed"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(800 * 24 * time.Hour), // macOS rejects more than 825 days
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: []string{host, host + ".local", "localhost"},
	}
	if as, err := net.InterfaceAddrs(); err == nil {
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && !n.IP.IsLinkLocalUnicast() {
				t.IPAddresses = append(t.IPAddresses, n.IP)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}
