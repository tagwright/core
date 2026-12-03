// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

// Level 1: the inspect-field mapping, with no socket, no filesystem and no
// clock. Each field of the lifecycle and health reads (StartedAt, StateError,
// HealthLog, AutoRemove) is covered over every nil-able pointer nil and set.

func ts(s string) time.Time {
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestMapInspectStartedAt(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    time.Time
		wantErr bool
	}{
		{"empty is zero", "", time.Time{}, false},
		{"engine zero time is zero", "0001-01-01T00:00:00Z", time.Time{}, false},
		{"nanoseconds kept", "2026-12-03T21:45:54.144132458Z", ts("2026-12-03T21:45:54.144132458Z"), false},
		{"whole seconds", "2026-12-03T21:45:54Z", ts("2026-12-03T21:45:54Z"), false},
		{"offset form", "2026-12-03T16:45:54.5-05:00", ts("2026-12-03T16:45:54.5-05:00"), false},
		{"garbage fails", "yesterday", time.Time{}, true},
		{"date only fails", "2026-12-03", time.Time{}, true},
		{"whitespace fails", " ", time.Time{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mapInspectExtras(&container.State{StartedAt: c.in}, nil)
			if c.wantErr {
				if err == nil {
					t.Fatalf("StartedAt %q: want an error, got %+v", c.in, got)
				}
				if !strings.Contains(err.Error(), "State.StartedAt") {
					t.Fatalf("error %q does not name State.StartedAt", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("StartedAt %q: unexpected error %v", c.in, err)
			}
			if !got.StartedAt.Equal(c.want) || got.StartedAt.IsZero() != c.want.IsZero() {
				t.Fatalf("StartedAt %q = %v, want %v", c.in, got.StartedAt, c.want)
			}
		})
	}
}

func TestMapInspectStateError(t *testing.T) {
	for _, in := range []string{"", "failed to create task", "crun: executable file `x` not found"} {
		got, err := mapInspectExtras(&container.State{Error: in}, nil)
		if err != nil {
			t.Fatalf("unexpected error %v", err)
		}
		if got.StateError != in {
			t.Fatalf("StateError = %q, want %q (raw State.Error)", got.StateError, in)
		}
	}
}

func TestMapInspectAutoRemove(t *testing.T) {
	for _, want := range []bool{true, false} {
		got, err := mapInspectExtras(nil, &container.HostConfig{AutoRemove: want})
		if err != nil {
			t.Fatalf("unexpected error %v", err)
		}
		if got.AutoRemove != want {
			t.Fatalf("AutoRemove = %v, want %v", got.AutoRemove, want)
		}
	}
}

// Every nil-able pointer nil and set: nothing panics, and the absent pieces
// read as zero.
func TestMapInspectNilPointers(t *testing.T) {
	cases := []struct {
		name  string
		state *container.State
		hc    *container.HostConfig
	}{
		{"all nil", nil, nil},
		{"state nil, hostconfig set", nil, &container.HostConfig{AutoRemove: true}},
		{"state set, hostconfig nil", &container.State{}, nil},
		{"health nil", &container.State{Health: nil}, &container.HostConfig{}},
		{"health set, log nil", &container.State{Health: &container.Health{}}, &container.HostConfig{}},
		{"health set, log empty", &container.State{Health: &container.Health{Log: []*container.HealthcheckResult{}}}, &container.HostConfig{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mapInspectExtras(c.state, c.hc)
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if got.HealthLog != nil {
				t.Fatalf("HealthLog = %#v, want nil (no probe has run)", got.HealthLog)
			}
			if !got.StartedAt.IsZero() || got.StateError != "" {
				t.Fatalf("absent State read as %+v, want zero", got)
			}
		})
	}
}

func TestMapInspectHealthLog(t *testing.T) {
	r := func(start, end string, code int, out string) *container.HealthcheckResult {
		return &container.HealthcheckResult{Start: ts(start), End: ts(end), ExitCode: code, Output: out}
	}
	a := r("2026-12-03T21:00:00Z", "2026-12-03T21:00:01Z", 0, "ok\n")
	b := r("2026-12-03T21:00:10Z", "2026-12-03T21:00:11.5Z", 1, "  raw output, untrimmed\n\n")

	cases := []struct {
		name string
		log  []*container.HealthcheckResult
		want []HealthProbe
	}{
		{"nil log is nil", nil, nil},
		{"empty log is nil", []*container.HealthcheckResult{}, nil},
		{"one entry", []*container.HealthcheckResult{a},
			[]HealthProbe{{Start: a.Start, End: a.End, ExitCode: 0, Output: "ok\n"}}},
		{"engine order kept, oldest first", []*container.HealthcheckResult{a, b},
			[]HealthProbe{
				{Start: a.Start, End: a.End, ExitCode: 0, Output: "ok\n"},
				{Start: b.Start, End: b.End, ExitCode: 1, Output: "  raw output, untrimmed\n\n"},
			}},
		{"nil entry skipped", []*container.HealthcheckResult{a, nil, b},
			[]HealthProbe{
				{Start: a.Start, End: a.End, ExitCode: 0, Output: "ok\n"},
				{Start: b.Start, End: b.End, ExitCode: 1, Output: "  raw output, untrimmed\n\n"},
			}},
		{"only nil entries is nil", []*container.HealthcheckResult{nil, nil}, nil},
		{"leading nil entry skipped", []*container.HealthcheckResult{nil, b},
			[]HealthProbe{{Start: b.Start, End: b.End, ExitCode: 1, Output: "  raw output, untrimmed\n\n"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mapInspectExtras(&container.State{Health: &container.Health{Log: c.log}}, nil)
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if !reflect.DeepEqual(got.HealthLog, c.want) {
				t.Fatalf("HealthLog = %#v, want %#v", got.HealthLog, c.want)
			}
		})
	}
}

// Fixtures from real engines (Docker 29.10.1 and Podman 5.8.4, captured by
// test/integration/capture.sh), decoded through the moby api types as the
// client decodes them and run through the mapping.

func TestInspectFieldsFixtures(t *testing.T) {
	cases := []struct {
		file       string
		startedAt  string // "" means the zero time
		errPrefix  string // "" means empty StateError
		healthLog  int    // entries, 0 means nil
		lastOutput string
		autoRemove bool
	}{
		{file: "docker_inspect_running.json", startedAt: "2026-12-03T21:45:54.483269329Z"},
		{file: "podman_inspect_running.json", startedAt: "2026-12-03T21:46:10.904233725Z"},
		{file: "docker_inspect_created.json"},
		{file: "podman_inspect_created.json"},
		{file: "docker_inspect_stopped.json", startedAt: "2026-12-03T21:45:54.831414513Z"},
		{file: "docker_inspect_failedstart.json", errPrefix: "failed to create task for container"},
		{file: "podman_inspect_failedstart.json", errPrefix: "crun:"},
		{file: "docker_inspect_health_pending.json", startedAt: "2026-12-03T21:45:54.144132458Z"},
		{file: "podman_inspect_health_pending.json", startedAt: "2026-12-03T21:46:10.657545133Z"},
		{file: "docker_inspect_health_probed.json", startedAt: "2026-12-03T21:45:54.311655255Z", healthLog: -1, lastOutput: "core-itest-probe-output\n"},
		{file: "podman_inspect_health_probed.json", startedAt: "2026-12-03T21:46:10.783831959Z", healthLog: 1, lastOutput: "core-itest-probe-output\n"},
		{file: "docker_inspect_autoremove.json", startedAt: "2026-12-03T21:45:54.659315119Z", autoRemove: true},
		{file: "podman_inspect_autoremove.json", startedAt: "2026-12-03T21:46:11.038381403Z", autoRemove: true},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			var info container.InspectResponse
			readFixture(t, c.file, &info)
			got, err := mapInspectExtras(info.State, info.HostConfig)
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}

			// The expected values are read from the raw decode, so a fixture
			// re-capture cannot silently diverge from what is asserted.
			if c.startedAt == "" {
				if !got.StartedAt.IsZero() {
					t.Fatalf("StartedAt = %v, want the zero time", got.StartedAt)
				}
			} else if !strings.HasPrefix(got.StartedAt.UTC().Format(time.RFC3339Nano), c.startedAt) {
				t.Fatalf("StartedAt = %v, want %s", got.StartedAt, c.startedAt)
			}
			if c.errPrefix == "" && got.StateError != "" {
				t.Fatalf("StateError = %q, want empty", got.StateError)
			}
			if c.errPrefix != "" {
				if !strings.HasPrefix(got.StateError, c.errPrefix) || got.StateError != info.State.Error {
					t.Fatalf("StateError = %q, want the raw State.Error starting %q", got.StateError, c.errPrefix)
				}
			}
			if got.AutoRemove != c.autoRemove {
				t.Fatalf("AutoRemove = %v, want %v", got.AutoRemove, c.autoRemove)
			}

			switch {
			case c.healthLog == 0:
				if got.HealthLog != nil {
					t.Fatalf("HealthLog = %#v, want nil", got.HealthLog)
				}
			default:
				if len(got.HealthLog) == 0 {
					t.Fatal("HealthLog is empty, want at least one probe")
				}
				if c.healthLog > 0 && len(got.HealthLog) != c.healthLog {
					t.Fatalf("HealthLog has %d entries, want %d", len(got.HealthLog), c.healthLog)
				}
				if len(got.HealthLog) != len(info.State.Health.Log) {
					t.Fatalf("HealthLog has %d entries, engine sent %d", len(got.HealthLog), len(info.State.Health.Log))
				}
				for i, raw := range info.State.Health.Log {
					p := got.HealthLog[i]
					if !p.Start.Equal(raw.Start) || !p.End.Equal(raw.End) || p.ExitCode != raw.ExitCode || p.Output != raw.Output {
						t.Fatalf("HealthLog[%d] = %+v, engine sent %+v", i, p, *raw)
					}
				}
				if last := got.HealthLog[len(got.HealthLog)-1]; last.Output != c.lastOutput {
					t.Fatalf("last probe Output = %q, want %q (raw, untrimmed)", last.Output, c.lastOutput)
				}
			}
		})
	}
}

// Podman reads "starting" with Log null before the first probe, Docker with
// Log []. Both map to a nil HealthLog and keep Health "starting".
func TestInspectHealthBeforeFirstProbeBothEngines(t *testing.T) {
	for _, f := range []string{"docker_inspect_health_pending.json", "podman_inspect_health_pending.json"} {
		var info container.InspectResponse
		readFixture(t, f, &info)
		if info.State.Health == nil || string(info.State.Health.Status) != "starting" {
			t.Fatalf("%s: fixture is not a pending healthcheck: %+v", f, info.State.Health)
		}
		got, err := mapInspectExtras(info.State, info.HostConfig)
		if err != nil || got.HealthLog != nil {
			t.Fatalf("%s: HealthLog = %#v, err %v, want nil", f, got.HealthLog, err)
		}
	}
}

// Level 2 and criterion 12(a), the inspect rows: the real adapters, called
// through Inspect against a fake engine server.

func TestInspectThroughAdaptersFillsFields(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		serve := func(t *testing.T, fixture string) Container {
			body, err := os.ReadFile(filepath.Join("testdata", engine+"_inspect_"+fixture+".json"))
			if err != nil {
				t.Fatal(err)
			}
			sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			})
			return inspectVia(t, engine, sock, "x")
		}
		t.Run(engine+"/probed", func(t *testing.T) {
			c := serve(t, "health_probed")
			if c.StartedAt.IsZero() || c.Health != "unhealthy" || len(c.HealthLog) == 0 {
				t.Fatalf("Inspect did not fill StartedAt and HealthLog: %+v", c)
			}
			if c.HealthLog[len(c.HealthLog)-1].Output != "core-itest-probe-output\n" {
				t.Fatalf("last probe Output = %q", c.HealthLog[len(c.HealthLog)-1].Output)
			}
			if c.StateError != "" || c.AutoRemove {
				t.Fatalf("StateError or AutoRemove set on a plain container: %+v", c)
			}
		})
		t.Run(engine+"/pending", func(t *testing.T) {
			c := serve(t, "health_pending")
			if c.Health != "starting" || c.HealthLog != nil {
				t.Fatalf("before the first probe: Health %q HealthLog %#v, want starting and nil", c.Health, c.HealthLog)
			}
		})
		t.Run(engine+"/failedstart", func(t *testing.T) {
			c := serve(t, "failedstart")
			if c.State != "created" || c.StateError == "" || !c.StartedAt.IsZero() {
				t.Fatalf("failed start: %+v", c)
			}
		})
		t.Run(engine+"/autoremove", func(t *testing.T) {
			if c := serve(t, "autoremove"); !c.AutoRemove {
				t.Fatalf("AutoRemove not set: %+v", c)
			}
		})
		t.Run(engine+"/created", func(t *testing.T) {
			c := serve(t, "created")
			if !c.StartedAt.IsZero() || c.StateError != "" || c.AutoRemove || c.HealthLog != nil {
				t.Fatalf("created container: %+v", c)
			}
		})
	}
}

func inspectVia(t *testing.T, engine, sock, id string) Container {
	t.Helper()
	c, err := inspectViaErr(engine, sock, id)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	return c
}

func inspectViaErr(engine, sock, id string) (Container, error) {
	if engine == "podman" {
		return NewPodman(sock).Inspect(context.Background(), id)
	}
	return NewDocker(sock).Inspect(context.Background(), id)
}

// The inspect rows of criterion 12(a): a malformed body, a 500, a 404 and a
// dropped connection each fail Inspect with an error and the zero Container.
func TestInspectFailsClosed(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cases := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request)
		wantSub string
	}{
		{"malformed body", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(read("inspect_malformed.json"))
		}, ""},
		{"unparseable StartedAt", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(read("inspect_malformed_startedat.json"))
		}, "State.StartedAt"},
		{"500", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		}, ""},
		{"404", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write(read("docker_inspect_missing.json"))
		}, ""},
		{"dropped connection", func(w http.ResponseWriter, r *http.Request) { dropConnection(w) }, ""},
	}
	for _, engine := range []string{"docker", "podman"} {
		for _, c := range cases {
			t.Run(engine+"/"+c.name, func(t *testing.T) {
				sock := startFakeEngine(t, c.handler)
				got, err := inspectViaErr(engine, sock, "x")
				if err == nil {
					t.Fatalf("Inspect returned no error, container %+v", got)
				}
				if c.wantSub != "" && !strings.Contains(err.Error(), c.wantSub) {
					t.Fatalf("error %q does not contain %q", err, c.wantSub)
				}
				if !reflect.DeepEqual(got, Container{}) {
					t.Fatalf("Inspect returned a non-zero Container on failure: %+v", got)
				}
			})
		}
	}
}
