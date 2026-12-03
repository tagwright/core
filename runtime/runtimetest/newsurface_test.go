// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtimetest_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tagwright/core/runtime"
	"github.com/tagwright/core/runtime/runtimetest"
)

// The fake satisfies the two capabilities added after v0.9.0.
var (
	_ runtime.StatsReader   = (*runtimetest.Runtime)(nil)
	_ runtime.VersionReader = (*runtimetest.Runtime)(nil)
)

func TestStatsReturnsConfiguredSample(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()
	rt.Containers = []runtime.Container{{ID: "id1", Name: "one"}, {ID: "id2", Name: "two"}}
	rt.ContainerStats = map[string]runtime.Stats{
		"id1": {CPU: runtime.CPUStats{TotalUsage: 7}},
		"id2": {CPU: runtime.CPUStats{TotalUsage: 9}},
	}

	for id, want := range map[string]uint64{"id1": 7, "id2": 9} {
		got, err := rt.Stats(ctx, id)
		if err != nil {
			t.Fatalf("Stats(%s): %v", id, err)
		}
		if got.CPU.TotalUsage != want {
			t.Fatalf("Stats(%s): want TotalUsage %d, got %d", id, want, got.CPU.TotalUsage)
		}
	}
}

// A container that exists but has no configured sample is a stopped container:
// a zero Stats and a nil error, as on the real adapters.
func TestStatsKnownContainerWithoutSampleIsZero(t *testing.T) {
	rt := runtimetest.New()
	rt.Containers = []runtime.Container{{ID: "id1", Name: "one"}}

	got, err := rt.Stats(context.Background(), "id1")
	if err != nil {
		t.Fatalf("Stats: want nil error, got %v", err)
	}
	if !reflect.DeepEqual(got, runtime.Stats{}) {
		t.Fatalf("Stats: want zero value, got %+v", got)
	}
}

func TestUnknownIDIsNotFound(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()

	_, ierr := rt.Inspect(ctx, "nope")
	_, serr := rt.Stats(ctx, "nope")
	for name, err := range map[string]error{"Inspect": ierr, "Stats": serr} {
		if err == nil {
			t.Fatalf("%s: want an error", name)
		}
		if !runtime.IsNotFound(err) {
			t.Fatalf("%s: want IsNotFound true, got %v", name, err)
		}
		if !strings.HasPrefix(err.Error(), "runtimetest: no such container") {
			t.Fatalf("%s: text lost its prefix: %q", name, err.Error())
		}
	}
}

// An injected fault is not a not-found, so a consumer can tell them apart.
func TestInjectedFaultIsNotNotFound(t *testing.T) {
	rt := runtimetest.New()
	rt.Faults.Stats = errors.New("boom")
	if _, err := rt.Stats(context.Background(), "x"); runtime.IsNotFound(err) {
		t.Fatalf("injected fault read as not found: %v", err)
	}
}

func TestVersionReturnsConfigured(t *testing.T) {
	rt := runtimetest.New()
	rt.EngineVersion = runtime.EngineVersion{Version: "29.1.0", APIVersion: "1.52"}
	got, err := rt.Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if got != rt.EngineVersion {
		t.Fatalf("Version: want %+v, got %+v", rt.EngineVersion, got)
	}
}

func TestExecCombinedOutputAppendsStderr(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()
	rt.ExecResults = []runtimetest.ExecResult{{Match: "cmd", Stdout: "out;", Stderr: "err;"}}

	read := func(combined bool) string {
		h, err := rt.Exec(ctx, "c", runtime.ExecSpec{Cmd: []string{"cmd"}, CombinedOutput: combined})
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		b, _ := io.ReadAll(h.Stdout)
		if _, err := h.Wait(); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		return string(b)
	}
	if got := read(true); got != "out;err;" {
		t.Fatalf("combined: want %q, got %q", "out;err;", got)
	}
	if got := read(false); got != "out;" {
		t.Fatalf("separate: Stderr must be ignored, got %q", got)
	}
}

// Block holds the exec's reads and Wait until the channel is closed. A reader
// bounded by its own timer returns while the exec is still held.
func TestExecBlockHoldsReadsAndWait(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()
	block := make(chan struct{})
	rt.ExecResults = []runtimetest.ExecResult{{Match: "hang", Stdout: "late", Block: block}}

	h, err := rt.Exec(ctx, "c", runtime.ExecSpec{Cmd: []string{"hang"}})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	readDone := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(h.Stdout)
		readDone <- string(b)
	}()
	waitDone := make(chan struct{})
	go func() { _, _ = h.Wait(); close(waitDone) }()

	// The caller's own bound fires while the exec is still held.
	select {
	case <-readDone:
		t.Fatal("read returned while Block was open")
	case <-waitDone:
		t.Fatal("Wait returned while Block was open")
	case <-time.After(100 * time.Millisecond):
	}

	close(block)
	select {
	case got := <-readDone:
		if got != "late" {
			t.Fatalf("read after release: want %q, got %q", "late", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read did not return after Block closed")
	}
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after Block closed")
	}
}
