// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Criterion 6, NewDockerFromEnv, against hermetic servers.

const versionBody = `{"Version":"29.10.1","ApiVersion":"1.57"}`

func clearDockerEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_API_VERSION"} {
		t.Setenv(k, "")
	}
}

// countingListener counts accepted connections.
type countingListener struct {
	net.Listener
	n atomic.Int64
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.n.Add(1)
	}
	return c, err
}

// recordingServer serves /_ping and /version over plain HTTP on a tcp address,
// recording every request path and counting accepted connections.
type recordingServer struct {
	srv   *httptest.Server
	ln    *countingListener
	mu    sync.Mutex
	paths []string
}

func newRecordingServer(t *testing.T) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rs.ln = &countingListener{Listener: l}
	rs.srv = httptest.NewUnstartedServer(http.HandlerFunc(rs.handle))
	rs.srv.Listener = rs.ln
	rs.srv.Start()
	t.Cleanup(rs.srv.Close)
	return rs
}

func (rs *recordingServer) handle(w http.ResponseWriter, r *http.Request) {
	rs.mu.Lock()
	rs.paths = append(rs.paths, r.URL.Path)
	rs.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/_ping") {
		w.Header().Set("Api-Version", "1.44")
		_, _ = w.Write([]byte("OK"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(versionBody))
}

func (rs *recordingServer) addr() string { return rs.srv.Listener.Addr().String() }

func (rs *recordingServer) seen() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]string(nil), rs.paths...)
}

func mustVersion(t *testing.T, rt *DockerRuntime) {
	t.Helper()
	v, err := rt.Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if v != (EngineVersion{Version: "29.10.1", APIVersion: "1.57"}) {
		t.Fatalf("Version = %#v", v)
	}
}

func TestNewDockerFromEnvUnixAndTCPHosts(t *testing.T) {
	t.Run("unix", func(t *testing.T) {
		clearDockerEnv(t)
		sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(versionBody))
		})
		t.Setenv("DOCKER_HOST", "unix://"+sock)
		rt, err := NewDockerFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		mustVersion(t, rt)
	})
	t.Run("tcp", func(t *testing.T) {
		clearDockerEnv(t)
		rs := newRecordingServer(t)
		t.Setenv("DOCKER_HOST", "tcp://"+rs.addr())
		rt, err := NewDockerFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		mustVersion(t, rt)
	})
}

func TestNewDockerFromEnvDefaultHost(t *testing.T) {
	clearDockerEnv(t)
	rt, err := NewDockerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	cli, err := rt.clientFor()
	if err != nil {
		t.Fatal(err)
	}
	if got := cli.DaemonHost(); got != "unix:///var/run/docker.sock" {
		t.Fatalf("DaemonHost = %q, want unix:///var/run/docker.sock", got)
	}
}

func TestNewDockerFromEnvPinnedAPIVersion(t *testing.T) {
	clearDockerEnv(t)
	rs := newRecordingServer(t)
	t.Setenv("DOCKER_HOST", "tcp://"+rs.addr())
	t.Setenv("DOCKER_API_VERSION", "1.44")
	rt, err := NewDockerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	mustVersion(t, rt)
	got := rs.seen()
	if len(got) != 1 || got[0] != "/v1.44/version" {
		t.Fatalf("requests = %v, want exactly /v1.44/version and no _ping", got)
	}
}

func TestNewDockerFromEnvConstructionErrors(t *testing.T) {
	const prefix = "runtime/docker: new client from environment:"
	empty := t.TempDir()
	cases := []struct{ name, key, val string }{
		{"malformed host", "DOCKER_HOST", "not-a-url"},
		{"unparseable api version", "DOCKER_API_VERSION", "banana"},
		{"cert path without certificates", "DOCKER_CERT_PATH", empty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clearDockerEnv(t)
			t.Setenv(c.key, c.val)
			rt, err := NewDockerFromEnv()
			if rt != nil {
				t.Fatalf("runtime = %v, want nil", rt)
			}
			if err == nil || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("error = %v, want one starting %q", err, prefix)
			}
		})
	}
}

// Construction touches no network. The environment is read once, and the
// client built at construction serves every later call, including calls after
// Close, whatever the environment has become.
func TestNewDockerFromEnvLazyNetworkAndClose(t *testing.T) {
	clearDockerEnv(t)
	rs := newRecordingServer(t)
	other := newRecordingServer(t)
	t.Setenv("DOCKER_HOST", "tcp://"+rs.addr())
	rt, err := NewDockerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if n := rs.ln.n.Load(); n != 0 {
		t.Fatalf("%d connections accepted by construction, want 0", n)
	}
	mustVersion(t, rt)
	if n := rs.ln.n.Load(); n < 1 {
		t.Fatalf("%d connections after the first Version, want at least 1", n)
	}

	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "tcp://"+other.addr())
	before := len(rs.seen())
	mustVersion(t, rt)
	if len(rs.seen()) <= before {
		t.Fatalf("Version after Close did not reach the original server")
	}
	if got := other.seen(); len(got) != 0 {
		t.Fatalf("Version after Close reached the host the environment changed to: %v", got)
	}
	// Close and use again: still the same client, still the same host.
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	mustVersion(t, rt)
	if got := other.seen(); len(got) != 0 {
		t.Fatalf("second use after Close reached %v", got)
	}
}

// pki builds certificates in the test: a CA, a client certificate signed by
// it, and server certificates for 127.0.0.1.
type pki struct {
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPEM  []byte
}

func newPKI(t *testing.T, name string) *pki {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &pki{caCert: cert, caKey: key, caPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// leaf returns a certificate and key as PEM, signed by the CA.
func (p *pki) leaf(t *testing.T, name string, usage x509.ExtKeyUsage) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// tlsServer serves /_ping and /version over TLS with a server certificate from
// serverCA, requiring a client certificate that clientCA signed.
func tlsServer(t *testing.T, serverCA, clientCA *pki) string {
	t.Helper()
	certPEM, keyPEM := serverCA.leaf(t, "server", x509.ExtKeyUsageServerAuth)
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(clientCA.caCert)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("Api-Version", "1.44")
			_, _ = w.Write([]byte("OK"))
			return
		}
		_, _ = w.Write([]byte(versionBody))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestNewDockerFromEnvTLS(t *testing.T) {
	good := newPKI(t, "good ca")
	other := newPKI(t, "other ca")
	certDir := t.TempDir()
	clientCert, clientKey := good.leaf(t, "client", x509.ExtKeyUsageClientAuth)
	for name, data := range map[string][]byte{"ca.pem": good.caPEM, "cert.pem": clientCert, "key.pem": clientKey} {
		if err := os.WriteFile(filepath.Join(certDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	goodAddr := tlsServer(t, good, good)
	otherAddr := tlsServer(t, other, good)

	versionAt := func(t *testing.T, addr string) error {
		t.Helper()
		t.Setenv("DOCKER_HOST", "tcp://"+addr)
		rt, err := NewDockerFromEnv()
		if err != nil {
			t.Fatalf("construct: %v", err)
		}
		_, err = rt.Version(context.Background())
		return err
	}

	t.Run("verify on, server from the trusted CA", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("DOCKER_CERT_PATH", certDir)
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		if err := versionAt(t, goodAddr); err != nil {
			t.Fatalf("handshake to the trusted server: %v", err)
		}
	})
	t.Run("verify on, server from another CA fails", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("DOCKER_CERT_PATH", certDir)
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		err := versionAt(t, otherAddr)
		if err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Fatalf("handshake to the other-CA server: err %v, want a certificate error", err)
		}
	})
	t.Run("cert path without verify presents the certificate and trusts the server", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("DOCKER_CERT_PATH", certDir)
		if err := versionAt(t, otherAddr); err != nil {
			t.Fatalf("handshake to the other-CA server with verification off: %v", err)
		}
	})
	// With DOCKER_TLS_VERIFY set and no DOCKER_CERT_PATH, the certificates come
	// from <home>/.docker, as the docker CLI and docker-py do.
	home := func(t *testing.T, files map[string][]byte) string {
		t.Helper()
		h := t.TempDir()
		dir := filepath.Join(h, ".docker")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return h
	}
	allFiles := map[string][]byte{"ca.pem": good.caPEM, "cert.pem": clientCert, "key.pem": clientKey}
	t.Run("verify without cert path falls back to home .docker", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("HOME", home(t, allFiles))
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		if err := versionAt(t, goodAddr); err != nil {
			t.Fatalf("handshake to the trusted server through the home fallback: %v", err)
		}
	})
	t.Run("fallback verifies the server", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("HOME", home(t, allFiles))
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		err := versionAt(t, otherAddr)
		if err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Fatalf("handshake to the other-CA server through the fallback: err %v, want a certificate error", err)
		}
	})
	t.Run("fallback with a missing file is a construction error naming the path", func(t *testing.T) {
		for _, missing := range []string{"ca.pem", "cert.pem", "key.pem"} {
			files := map[string][]byte{}
			for k, v := range allFiles {
				if k != missing {
					files[k] = v
				}
			}
			clearDockerEnv(t)
			h := home(t, files)
			t.Setenv("HOME", h)
			t.Setenv("DOCKER_TLS_VERIFY", "1")
			// A plain-HTTP server proves construction does not fall through to it.
			t.Setenv("DOCKER_HOST", "tcp://"+newRecordingServer(t).addr())
			rt, err := NewDockerFromEnv()
			want := filepath.Join(h, ".docker")
			// The exact text, which docs/SECURITY.md states.
			wantText := "runtime/docker: new client from environment: DOCKER_TLS_VERIFY is set but DOCKER_CERT_PATH is not, and the default certificate path " +
				want + " is unusable (set DOCKER_CERT_PATH): stat " + filepath.Join(want, missing) + ": no such file or directory"
			if rt != nil || err == nil || err.Error() != wantText {
				t.Fatalf("missing %s: runtime %v, err %v; want nil and exactly %q", missing, rt, err, wantText)
			}
		}
	})
	t.Run("fallback with no home directory is a construction error", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("HOME", "")
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		t.Setenv("DOCKER_HOST", "tcp://"+newRecordingServer(t).addr())
		rt, err := NewDockerFromEnv()
		// The exact text, which docs/SECURITY.md states. The cause is the
		// standard library's own, so it is checked as present, not spelled.
		const wantPrefix = "runtime/docker: new client from environment: DOCKER_TLS_VERIFY is set but DOCKER_CERT_PATH is not, and the home directory for the default certificate path is unknown (set DOCKER_CERT_PATH): "
		if rt != nil || err == nil || !strings.HasPrefix(err.Error(), wantPrefix) || len(err.Error()) == len(wantPrefix) || errors.Unwrap(err) == nil {
			t.Fatalf("runtime %v, err %v; want nil and an error that starts exactly %q and carries a cause", rt, err, wantPrefix)
		}
	})
	t.Run("an explicit cert path wins over the home fallback", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("HOME", home(t, nil)) // empty .docker: used, it would fail
		t.Setenv("DOCKER_CERT_PATH", certDir)
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		if err := versionAt(t, goodAddr); err != nil {
			t.Fatalf("handshake with DOCKER_CERT_PATH set: %v", err)
		}
	})
	t.Run("home is not consulted without verify", func(t *testing.T) {
		clearDockerEnv(t)
		t.Setenv("HOME", home(t, nil))
		rs := newRecordingServer(t)
		if err := versionAt(t, rs.addr()); err != nil {
			t.Fatalf("plain HTTP server with no TLS variables: %v", err)
		}
	})
}
