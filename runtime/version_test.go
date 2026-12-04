// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// Level 2 and criterion 12(a), the version rows: the real adapters through
// Version, against the hermetic fake engine.

func versionVia(engine, sock string) (EngineVersion, error) {
	var r VersionReader
	if engine == "podman" {
		r = NewPodman(sock)
	} else {
		r = NewDocker(sock)
	}
	return r.Version(context.Background())
}

// The engine's Version and ApiVersion come through unchanged, from the
// captured /version bodies of both engines, and the request is GET /version.
func TestVersionFixturesBothEngines(t *testing.T) {
	want := map[string]EngineVersion{
		"docker": {Version: "29.10.1", APIVersion: "1.57"},
		"podman": {Version: "5.8.4", APIVersion: "1.44"},
	}
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			var mu sync.Mutex
			var method, path string
			body, err := os.ReadFile(filepath.Join("testdata", engine+"_version.json"))
			if err != nil {
				t.Fatal(err)
			}
			sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				method, path = r.Method, r.URL.Path
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			})
			got, err := versionVia(engine, sock)
			if err != nil {
				t.Fatal(err)
			}
			if got != want[engine] {
				t.Fatalf("Version = %#v, want %#v", got, want[engine])
			}
			mu.Lock()
			defer mu.Unlock()
			if method != http.MethodGet || path != "/version" {
				t.Fatalf("request = %s %s, want GET /version", method, path)
			}
		})
	}
}

// Criterion 12(a): a malformed body, a wrong type, an empty body, a 500, a 404 and a
// dropped connection each fail closed, with a non-nil error and the zero
// EngineVersion.
func TestVersionFailsClosed(t *testing.T) {
	malformed, err := os.ReadFile(filepath.Join("testdata", "version_malformed.json"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request)
	}{
		{"malformed body", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(malformed)
		}},
		{"wrong type", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"Version":["29.10.1"]}`))
		}},
		{"empty body", func(w http.ResponseWriter, r *http.Request) {}},
		{"500", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		}},
		{"404", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"page not found"}`, http.StatusNotFound)
		}},
		{"dropped connection", func(w http.ResponseWriter, r *http.Request) { dropConnection(w) }},
	}
	for _, c := range cases {
		for _, engine := range statsEngines {
			t.Run(engine+"/"+c.name, func(t *testing.T) {
				sock := startFakeEngine(t, c.handler)
				v, err := versionVia(engine, sock)
				if err == nil {
					t.Fatalf("want an error, got EngineVersion %#v and nil", v)
				}
				if !reflect.DeepEqual(v, EngineVersion{}) {
					t.Fatalf("EngineVersion %#v returned beside an error, want the zero value", v)
				}
			})
		}
	}
}

// An unreachable socket is an error, never an empty EngineVersion with a nil
// error.
func TestVersionUnreachableSocket(t *testing.T) {
	for _, engine := range statsEngines {
		v, err := versionVia(engine, "/nonexistent/core-test.sock")
		if err == nil || !reflect.DeepEqual(v, EngineVersion{}) {
			t.Fatalf("%s: EngineVersion %#v, err %v, want the zero value and an error", engine, v, err)
		}
	}
}
