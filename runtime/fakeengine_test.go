// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The hermetic fake engine of the Level 2 tests (testing standard, Tier A): an
// httptest server on a unix socket that answers /_ping, so API version
// negotiation completes, and hands every other request to a per-test handler.
// The adapters under test are the real DockerRuntime and PodmanRuntime, called
// through their exported methods.

var apiVersionPrefix = regexp.MustCompile(`^/v[0-9]+(\.[0-9]+)*`)

// startFakeEngine serves handler on a unix socket and returns the socket path.
// The handler sees the request path with the API version prefix removed. The
// socket lives under a short os.MkdirTemp directory, since a unix socket path
// is limited to 108 bytes and t.TempDir can exceed that.
func startFakeEngine(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ce")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen on %s: %v", sock, err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" || apiVersionPrefix.ReplaceAllString(r.URL.Path, "") == "/_ping" {
			w.Header().Set("Api-Version", "1.44")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte("OK"))
			}
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = apiVersionPrefix.ReplaceAllString(r.URL.Path, "")
		handler(w, r2)
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return sock
}

// dropConnection closes the TCP-level connection without writing a response.
func dropConnection(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		panic("fake engine: response writer cannot hijack")
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		panic(err)
	}
	conn.Close()
}
