// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Criterion 5: IsNotFound is true for the Inspect, Stats and Exec errors on a
// container that does not exist, on both engines (the captured 404 bodies are
// served), and false for a nil error, an unrelated error, an unreachable
// socket, a context deadline and an engine 500.

func serveStatus(t *testing.T, status int, fixture string) string {
	t.Helper()
	body := []byte(`{"message":"engine failure"}`)
	if fixture != "" {
		var err error
		if body, err = os.ReadFile(filepath.Join("testdata", fixture)); err != nil {
			t.Fatal(err)
		}
	}
	return startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
}

func runtimeFor(engine, sock string) interface {
	Runtime
	StatsReader
} {
	if engine == "podman" {
		return NewPodman(sock)
	}
	return NewDocker(sock)
}

func TestIsNotFoundOnMissingContainer(t *testing.T) {
	for _, engine := range statsEngines {
		missing := map[string]string{
			"inspect": engine + "_inspect_missing.json",
			"stats":   engine + "_stats_missing.json",
			"exec":    engine + "_exec_create_missing.json",
		}
		for op, fixture := range missing {
			t.Run(engine+"/"+op, func(t *testing.T) {
				rt := runtimeFor(engine, serveStatus(t, http.StatusNotFound, fixture))
				var err error
				switch op {
				case "inspect":
					_, err = rt.Inspect(context.Background(), "gone")
				case "stats":
					_, err = rt.Stats(context.Background(), "gone")
				case "exec":
					_, err = rt.Exec(context.Background(), "gone", ExecSpec{Cmd: []string{"true"}})
				}
				if err == nil {
					t.Fatal("want an error")
				}
				if !IsNotFound(err) {
					t.Fatalf("IsNotFound(%v) = false, want true", err)
				}
				if !IsNotFound(fmt.Errorf("outer: %w", err)) {
					t.Fatalf("IsNotFound lost the not-found through a wrap of %v", err)
				}
			})
		}
	}
}

func TestIsNotFoundFalseCases(t *testing.T) {
	if IsNotFound(nil) {
		t.Fatal("IsNotFound(nil) = true")
	}
	if IsNotFound(errors.New("no such thing")) {
		t.Fatal("IsNotFound on an unrelated error = true")
	}
	if IsNotFound(context.DeadlineExceeded) {
		t.Fatal("IsNotFound(context.DeadlineExceeded) = true")
	}
	_, err := NewDocker("/nonexistent/core-test.sock").Inspect(context.Background(), "x")
	if err == nil || IsNotFound(err) {
		t.Fatalf("unreachable socket: err %v, IsNotFound = %v, want an error and false", err, IsNotFound(err))
	}

	for _, engine := range statsEngines {
		// An engine 500 is a failure, not a missing container, for every call.
		rt := runtimeFor(engine, serveStatus(t, http.StatusInternalServerError, ""))
		_, ierr := rt.Inspect(context.Background(), "x")
		_, serr := rt.Stats(context.Background(), "x")
		_, eerr := rt.Exec(context.Background(), "x", ExecSpec{Cmd: []string{"true"}})
		for name, err := range map[string]error{"inspect": ierr, "stats": serr, "exec": eerr} {
			if err == nil || IsNotFound(err) {
				t.Fatalf("%s %s on a 500: err %v, IsNotFound = %v, want an error and false", engine, name, err, IsNotFound(err))
			}
		}

		// A deadline that expired before the call reads as the deadline, not as
		// a missing container.
		ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancel()
		time.Sleep(2 * time.Millisecond)
		_, derr := runtimeFor(engine, serveStatus(t, http.StatusNotFound, "")).Inspect(ctx, "x")
		if derr == nil || !strings.Contains(derr.Error(), "deadline") || IsNotFound(derr) {
			t.Fatalf("%s expired deadline: err %v, IsNotFound = %v, want a deadline error and false", engine, derr, IsNotFound(derr))
		}
	}
}
