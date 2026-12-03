// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtimetest_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/tagwright/core/runtime"
	"github.com/tagwright/core/runtime/runtimetest"
)

// TestClockSetPinsTheClock proves Set discards the accumulated auto-step and
// the next Now returns exactly the pinned time.
func TestClockSetPinsTheClock(t *testing.T) {
	c := runtimetest.NewClock(time.Unix(0, 0).UTC(), time.Minute)
	c.Now()
	c.Now()
	pin := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	c.Set(pin)
	if got := c.Now(); !got.Equal(pin) {
		t.Fatalf("Now after Set: want %v, got %v", pin, got)
	}
	if got := c.Now(); !got.Equal(pin.Add(time.Minute)) {
		t.Fatalf("Now after Set keeps the step: want %v, got %v", pin.Add(time.Minute), got)
	}
}

// TestClockSetStepChangesTheStep proves SetStep changes the per-call advance,
// and a zero step freezes the clock.
func TestClockSetStepChangesTheStep(t *testing.T) {
	c := runtimetest.NewClock(time.Unix(0, 0).UTC(), time.Minute)
	t0 := c.Now()
	c.SetStep(time.Hour)
	t1 := c.Now() // still t0 + 1m, the step applies after the read
	t2 := c.Now()
	if d := t1.Sub(t0); d != time.Minute {
		t.Fatalf("first read after SetStep: want 1m from t0, got %v", d)
	}
	if d := t2.Sub(t1); d != time.Hour {
		t.Fatalf("step after SetStep(1h): want 1h, got %v", d)
	}
	c.SetStep(0)
	a, b := c.Now(), c.Now()
	if !a.Equal(b) {
		t.Fatalf("zero step must freeze the clock: %v then %v", a, b)
	}
}

// TestExecCommandsRecordsLastArgInOrder proves ExecCommands returns the last
// argument of every Exec call in call order, and that the slice it returns is
// a copy.
func TestExecCommandsRecordsLastArgInOrder(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()
	if got := rt.ExecCommands(); len(got) != 0 {
		t.Fatalf("fresh runtime: want no commands, got %v", got)
	}
	for _, cmd := range [][]string{{"sh", "-c", "first"}, {"only"}, {"sh", "-c", "third"}} {
		if _, err := rt.Exec(ctx, "c", runtime.ExecSpec{Cmd: cmd}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"first", "only", "third"}
	got := rt.ExecCommands()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExecCommands: want %v, got %v", want, got)
	}
	got[0] = "mutated"
	if again := rt.ExecCommands(); again[0] != "first" {
		t.Fatalf("ExecCommands must return a copy, saw %v after a caller write", again)
	}
}

// TestPulledRecordsReferencesInOrder proves Pulled returns every PullImage
// reference in call order, omits a pull the fault knob failed, and returns a
// copy.
func TestPulledRecordsReferencesInOrder(t *testing.T) {
	ctx := context.Background()
	rt := runtimetest.New()
	if got := rt.Pulled(); len(got) != 0 {
		t.Fatalf("fresh runtime: want no pulls, got %v", got)
	}
	for _, ref := range []string{"alpine:3.20", "busybox:1"} {
		if err := rt.PullImage(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	rt.Faults.PullImage = context.Canceled
	if err := rt.PullImage(ctx, "failed:1"); err == nil {
		t.Fatal("PullImage with the fault set: want an error")
	}
	want := []string{"alpine:3.20", "busybox:1"}
	got := rt.Pulled()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Pulled: want %v, got %v", want, got)
	}
	got[0] = "mutated"
	if again := rt.Pulled(); again[0] != "alpine:3.20" {
		t.Fatalf("Pulled must return a copy, saw %v after a caller write", again)
	}
}
