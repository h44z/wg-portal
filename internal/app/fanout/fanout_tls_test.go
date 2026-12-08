package fanout

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// newAuthServer starts a TLS server that counts requests carrying the auth header.
func newAuthServer(t *testing.T, seen *atomic.Int32, maxTLS uint16) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			seen.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	if maxTLS != 0 {
		srv.TLS = &tls.Config{MaxVersion: maxTLS}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func writeCertPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeForeignCAPEM writes a freshly generated self-signed CA that did not
// sign the httptest certificate (all httptest servers share one certificate).
func writeForeignCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "foreign test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "foreign-ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func doAuthGet(t *testing.T, c *http.Client, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Basic c2VjcmV0")
	resp, err := c.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	return resp, err
}

func TestCreateHTTPClientPinnedCAAccepts(t *testing.T) {
	var seen atomic.Int32
	srv := newAuthServer(t, &seen, 0)

	c, err := createHTTPClient(settings{Timeout: 5 * time.Second, TLSCACertFile: writeCertPEM(t, srv)})
	if err != nil {
		t.Fatalf("createHTTPClient: %v", err)
	}
	resp, err := doAuthGet(t, c, srv.URL)
	if err != nil {
		t.Fatalf("request to server with pinned CA failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK || seen.Load() != 1 {
		t.Fatalf("status=%d seen=%d, want 200 and 1", resp.StatusCode, seen.Load())
	}
}

func TestCreateHTTPClientRejectsUntrustedWithoutSendingAuth(t *testing.T) {
	var seen atomic.Int32
	srv := newAuthServer(t, &seen, 0)

	cases := map[string]settings{
		"system roots": {Timeout: 5 * time.Second},
		"other CA":     {Timeout: 5 * time.Second, TLSCACertFile: writeForeignCAPEM(t)},
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := createHTTPClient(s)
			if err != nil {
				t.Fatalf("createHTTPClient: %v", err)
			}
			if _, err := doAuthGet(t, c, srv.URL); err == nil {
				t.Fatal("request to untrusted server succeeded, want TLS error")
			}
		})
	}
	if seen.Load() != 0 {
		t.Fatalf("auth header reached an untrusted server %d time(s)", seen.Load())
	}
}

func TestCreateHTTPClientRejectsHostnameMismatch(t *testing.T) {
	var seen atomic.Int32
	srv := newAuthServer(t, &seen, 0)

	c, err := createHTTPClient(settings{Timeout: 5 * time.Second, TLSCACertFile: writeCertPEM(t, srv)})
	if err != nil {
		t.Fatalf("createHTTPClient: %v", err)
	}
	// The httptest certificate is valid for 127.0.0.1 and example.com only.
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig.ServerName = "attacker.invalid"
	if _, err := doAuthGet(t, c, srv.URL); err == nil {
		t.Fatal("request with mismatched hostname succeeded, want TLS error")
	}
	if seen.Load() != 0 {
		t.Fatal("auth header was sent despite hostname mismatch")
	}
}

func TestCreateHTTPClientRequiresTLS12(t *testing.T) {
	var seen atomic.Int32
	srv := newAuthServer(t, &seen, tls.VersionTLS11)

	c, err := createHTTPClient(settings{Timeout: 5 * time.Second, TLSCACertFile: writeCertPEM(t, srv)})
	if err != nil {
		t.Fatalf("createHTTPClient: %v", err)
	}
	if _, err := doAuthGet(t, c, srv.URL); err == nil {
		t.Fatal("TLS 1.1 server accepted, want handshake failure")
	}
	if seen.Load() != 0 {
		t.Fatal("auth header was sent over TLS < 1.2")
	}
}

func TestCreateHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var seen atomic.Int32
	target := newAuthServer(t, &seen, 0)
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)

	c, err := createHTTPClient(settings{Timeout: 5 * time.Second, TLSCACertFile: writeCertPEM(t, redirect)})
	if err != nil {
		t.Fatalf("createHTTPClient: %v", err)
	}
	resp, err := doAuthGet(t, c, redirect.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	if resp.StatusCode != http.StatusTemporaryRedirect || seen.Load() != 0 {
		t.Fatalf("status=%d seen=%d, want 307 returned and redirect not followed", resp.StatusCode, seen.Load())
	}
}

func TestCreateHTTPClientFailsClosed(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "not.pem")
	if err := os.WriteFile(notPEM, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]settings{
		"missing CA file":  {TLSCACertFile: filepath.Join(dir, "absent.pem")},
		"CA file not PEM":  {TLSCACertFile: notPEM},
		"client cert only": {TLSClientCertFile: notPEM},
		"client key only":  {TLSClientKeyFile: notPEM},
		"invalid key pair": {TLSClientCertFile: notPEM, TLSClientKeyFile: notPEM},
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			if c, err := createHTTPClient(s); err == nil || c != nil {
				t.Fatalf("got client=%v err=%v, want nil client and error", c, err)
			}
		})
	}
}

func TestHTTPSOnlyPeers(t *testing.T) {
	kept, dropped := httpsOnlyPeers([]string{
		"https://a.example.com:4848",
		"HTTPS://b.example.com:4848",
		"http://c.example.com:4848",
		"c.example.com:4848",
		"https://",
		"://bad",
	})
	if len(kept) != 2 || kept[0] != "https://a.example.com:4848" || kept[1] != "HTTPS://b.example.com:4848" {
		t.Fatalf("kept = %v", kept)
	}
	if len(dropped) != 4 {
		t.Fatalf("dropped = %v, want 4 entries", dropped)
	}
}
