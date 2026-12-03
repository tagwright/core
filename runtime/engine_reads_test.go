// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

//go:build integration

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// itestHealthLabel marks a fixture whose healthcheck the test waits on.
// test/integration/run-podman.sh runs a probe on every running container that
// carries it, once a second, because the nested Podman has no systemd to
// schedule probes and the test binary has no podman command.
const itestHealthLabel = itestLabel + ".health"

// itestProbeOutput is what the fixture's failing healthcheck prints.
const itestProbeOutput = "core-itest-probe-output"

// TestEngineReadsDockerLive drives the reads added for autogatus (the Inspect
// fields, Stats, Version, combined exec output and IsNotFound) against a live
// Docker engine, comparing each of core's values with the same value read by
// the test's own moby client. It takes its engine from liveDocker.
func TestEngineReadsDockerLive(t *testing.T) {
	runEngineReads(t, liveDocker(t))
}

// TestEngineReadsPodmanLive is the same test against a live Podman compat
// socket, taken from livePodman.
func TestEngineReadsPodmanLive(t *testing.T) {
	runEngineReads(t, livePodman(t))
}

// runEngineReads is the engine-agnostic body of the two tests. It creates its
// fixtures with the oracle client, never through core: a running container that
// writes a file and sleeps, a created container never started, a container
// whose command does not exist, a container whose one-second healthcheck always
// fails with known output, and an auto-remove sleeper. Each is named
// core-itest-reads-*, labelled com.tagwright.core.itest=1 and removed by a
// cleanup registered when it is created.
func runEngineReads(t *testing.T, e liveEngine) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	if err := e.rt.PullImage(ctx, itestImage); err != nil {
		t.Fatalf("PullImage(%s): %v", itestImage, err)
	}

	suffix := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	labels := map[string]string{itestLabel: "1"}
	sleeper := []string{"sleep", "3600"}

	running := createFixture(ctx, t, e, "core-itest-reads-running-"+suffix, &container.Config{
		Cmd: []string{"sh", "-c",
			"dd if=/dev/zero of=/tmp/core-itest-io bs=1M count=8 conv=fsync 2>/dev/null; touch /tmp/core-itest-io-done; exec sleep 3600"},
		Labels: labels,
	}, nil)
	created := createFixture(ctx, t, e, "core-itest-reads-created-"+suffix, &container.Config{
		Cmd: sleeper, Labels: labels,
	}, nil)
	failed := createFixture(ctx, t, e, "core-itest-reads-failedstart-"+suffix, &container.Config{
		Cmd: []string{"core-itest-no-such-command"}, Labels: labels,
	}, nil)
	health := createFixture(ctx, t, e, "core-itest-reads-health-"+suffix, &container.Config{
		Cmd:    sleeper,
		Labels: map[string]string{itestLabel: "1", itestHealthLabel: "1"},
		Healthcheck: &container.HealthConfig{
			Test:     []string{"CMD-SHELL", "echo " + itestProbeOutput + "; exit 1"},
			Interval: time.Second,
			Timeout:  5 * time.Second,
			Retries:  1,
		},
	}, nil)
	autoRemove := createFixture(ctx, t, e, "core-itest-reads-autoremove-"+suffix, &container.Config{
		Cmd: sleeper, Labels: labels,
	}, &container.HostConfig{AutoRemove: true})

	for _, id := range []string{running, health, autoRemove} {
		if _, err := e.raw.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
			t.Fatalf("oracle start %s: %v", id, err)
		}
	}
	_, failedStartErr := e.raw.ContainerStart(ctx, failed, client.ContainerStartOptions{})

	t.Run("version", func(t *testing.T) {
		got, err := e.rt.Version(ctx)
		noErr(t, "Version", err)
		raw := rawVersion(ctx, t, e)
		isTrue(t, "the engine reports a Version", raw.Version != "")
		isTrue(t, "the engine reports an APIVersion", raw.APIVersion != "")
		same(t, "Version.Version", got.Version, raw.Version)
		same(t, "Version.APIVersion", got.APIVersion, raw.APIVersion)
	})

	t.Run("inspect/running", func(t *testing.T) {
		c, err := e.rt.Inspect(ctx, running)
		if !noErr(t, "Inspect", err) {
			return
		}
		raw := rawInspect(ctx, t, e, running)
		started := rawStartedAt(t, raw)
		isTrue(t, "the engine reports the running container as started", !started.IsZero())
		sameTime(t, "StartedAt", c.StartedAt, started)
		same(t, "StateError", c.StateError, raw.State.Error)
		want(t, "StateError", c.StateError, "")
		same(t, "AutoRemove", c.AutoRemove, raw.HostConfig.AutoRemove)
		want(t, "AutoRemove", c.AutoRemove, false)
		isTrue(t, "the engine reports no healthcheck", raw.State.Health == nil)
		isTrue(t, "HealthLog is nil with no healthcheck", c.HealthLog == nil)
	})

	t.Run("inspect/created", func(t *testing.T) {
		c, err := e.rt.Inspect(ctx, created)
		if !noErr(t, "Inspect", err) {
			return
		}
		raw := rawInspect(ctx, t, e, created)
		started := rawStartedAt(t, raw)
		isTrue(t, "the engine reports the created container as never started", started.IsZero())
		sameTime(t, "StartedAt", c.StartedAt, started)
		isTrue(t, "StartedAt is the zero time", c.StartedAt.IsZero())
		same(t, "StateError", c.StateError, raw.State.Error)
		want(t, "StateError", c.StateError, "")
		same(t, "State", c.State, string(raw.State.Status))
		want(t, "State", c.State, "created")
	})

	t.Run("inspect/failedstart", func(t *testing.T) {
		isErr(t, "starting a container whose command does not exist", failedStartErr)
		c, err := e.rt.Inspect(ctx, failed)
		if !noErr(t, "Inspect", err) {
			return
		}
		raw := rawInspect(ctx, t, e, failed)
		isTrue(t, "the engine reports a State.Error", raw.State.Error != "")
		same(t, "StateError", c.StateError, raw.State.Error)
		isTrue(t, "StateError is set", c.StateError != "")
		same(t, "State", c.State, string(raw.State.Status))
		want(t, "State", c.State, "created")
		started := rawStartedAt(t, raw)
		sameTime(t, "StartedAt", c.StartedAt, started)
		isTrue(t, "StartedAt is the zero time", c.StartedAt.IsZero())
	})

	t.Run("inspect/health", func(t *testing.T) {
		// Three probes, so the order of the log is something to check.
		waitForProbes(ctx, t, e, health, 3, 60*time.Second)
		c, err := e.rt.Inspect(ctx, health)
		if !noErr(t, "Inspect", err) {
			return
		}
		raw := rawInspect(ctx, t, e, health)
		if !isTrue(t, "the engine reports a probe log", raw.State.Health != nil && len(raw.State.Health.Log) > 0) {
			return
		}
		same(t, "Health", c.Health, string(raw.State.Health.Status))
		want(t, "Health", c.Health, "unhealthy")
		if !isTrue(t, "HealthLog has a probe", len(c.HealthLog) > 0) {
			return
		}

		// A probe can land between core's read and the oracle's, pushing the
		// oldest entry out of the engine's capped log, so entries are matched
		// by Start. A matched entry must sit later in the engine's log than
		// the one before it, and only the oldest of core's entries may go
		// unmatched.
		matched, last, lateUnmatched := 0, -1, 0
		for i, p := range c.HealthLog {
			j := rawProbeIndex(raw.State.Health.Log, p.Start)
			if j < 0 {
				if matched > 0 {
					lateUnmatched++
				}
				continue
			}
			r := raw.State.Health.Log[j]
			matched++
			same(t, fmt.Sprintf("HealthLog[%d].ExitCode", i), p.ExitCode, r.ExitCode)
			same(t, fmt.Sprintf("HealthLog[%d].Output", i), p.Output, r.Output)
			sameTime(t, fmt.Sprintf("HealthLog[%d].End", i), p.End, r.End)
			isTrue(t, fmt.Sprintf("HealthLog[%d] is in the engine's order", i), j > last)
			last = j
		}
		isTrue(t, "at least one HealthLog entry matches an engine entry by Start", matched >= 1)
		isTrue(t, "only the oldest HealthLog entries are missing from the engine's later log", lateUnmatched == 0)

		newest := c.HealthLog[len(c.HealthLog)-1]
		want(t, "the newest probe's ExitCode", newest.ExitCode, 1)
		isTrue(t, "the newest probe's Output carries the probe's text", strings.Contains(newest.Output, itestProbeOutput))
	})

	t.Run("inspect/autoremove", func(t *testing.T) {
		c, err := e.rt.Inspect(ctx, autoRemove)
		if !noErr(t, "Inspect", err) {
			return
		}
		raw := rawInspect(ctx, t, e, autoRemove)
		isTrue(t, "the engine reports HostConfig.AutoRemove", raw.HostConfig.AutoRemove)
		same(t, "AutoRemove", c.AutoRemove, raw.HostConfig.AutoRemove)
		want(t, "AutoRemove", c.AutoRemove, true)
	})

	t.Run("stats/running", func(t *testing.T) {
		// The fixture's write finishes before the samples, so both see the same
		// block io devices.
		waitForFile(ctx, t, e, running, "/tmp/core-itest-io-done", 60*time.Second)

		begin := time.Now()
		s, err := e.rt.Stats(ctx, running)
		took := time.Since(begin)
		if !noErr(t, "Stats", err) {
			return
		}
		raw := rawStats(ctx, t, e, running)

		isTrue(t, fmt.Sprintf("Stats took under one second (%s)", took), took < time.Second)
		isTrue(t, "Read is set", !s.Read.IsZero())
		isTrue(t, "CPU.TotalUsage > 0", s.CPU.TotalUsage > 0)
		isTrue(t, "CPU.SystemUsage > 0", s.CPU.SystemUsage > 0)
		isTrue(t, "Memory.Usage > 0", s.Memory.Usage > 0)
		isTrue(t, "Memory.Limit > 0", s.Memory.Limit > 0)

		// Stable between the two samples.
		same(t, "Memory.Limit", s.Memory.Limit, raw.MemoryStats.Limit)
		same(t, "CPU.OnlineCPUs", s.CPU.OnlineCPUs, raw.CPUStats.OnlineCPUs)
		sameSet(t, "Networks interface names", mapKeys(s.Networks), mapKeys(raw.Networks))
		sameSet(t, "Memory.Stats keys", mapKeys(s.Memory.Stats), mapKeys(raw.MemoryStats.Stats))
		same(t, "CPU.PercpuUsage length", len(s.CPU.PercpuUsage), len(raw.CPUStats.CPUUsage.PercpuUsage))
		rawBlock := map[string]uint64{}
		for _, b := range raw.BlkioStats.IoServiceBytesRecursive {
			rawBlock[blockKey(b.Major, b.Minor, b.Op)] = b.Value
		}
		coreBlock := map[string]uint64{}
		for _, b := range s.BlockIO {
			coreBlock[blockKey(b.Major, b.Minor, b.Op)] = b.Value
		}
		sameSet(t, "BlockIO entries", mapKeys(coreBlock), mapKeys(rawBlock))
		if len(raw.BlkioStats.IoServiceBytesRecursive) == 0 {
			isTrue(t, "BlockIO is nil when the engine reports no entries", s.BlockIO == nil)
		}
		if e.engine == "podman" {
			isTrue(t, "Memory.Stats is nil on Podman", s.Memory.Stats == nil)
		}

		// Monotonic: core's sample was taken first, so each counter is at most
		// the oracle's.
		notAfter(t, "Read", s.Read, raw.Read)
		atMost(t, "CPU.TotalUsage", s.CPU.TotalUsage, raw.CPUStats.CPUUsage.TotalUsage)
		atMost(t, "CPU.SystemUsage", s.CPU.SystemUsage, raw.CPUStats.SystemUsage)
		for name, n := range s.Networks {
			r := raw.Networks[name]
			atMost(t, "Networks["+name+"].RxBytes", n.RxBytes, r.RxBytes)
			atMost(t, "Networks["+name+"].TxBytes", n.TxBytes, r.TxBytes)
		}
		for key, v := range coreBlock {
			if r, ok := rawBlock[key]; ok {
				atMost(t, "BlockIO["+key+"]", v, r)
			}
		}
	})

	t.Run("exec/combined", func(t *testing.T) {
		script := "printf a && sleep 0.2 && printf b >&2 && sleep 0.2 && printf c"
		ok := []string{"sh", "-c", script}
		failing := []string{"sh", "-c", script + " && exit 3"}

		out, code, err := liveExec(ctx, t, e, running, ExecSpec{Cmd: ok, CombinedOutput: true})
		want(t, "combined output", out, "abc")
		want(t, "combined exit code", code, 0)
		noErr(t, "combined Wait", err)

		out, code, err = liveExec(ctx, t, e, running, ExecSpec{Cmd: failing, CombinedOutput: true})
		want(t, "combined output on exit 3", out, "abc")
		want(t, "combined exit code on exit 3", code, 3)
		if isErr(t, "combined Wait on exit 3", err) {
			want(t, "combined Wait error on exit 3", err.Error(),
				fmt.Sprintf("runtime/%s: exec %v on %s exited 3", e.engine, failing, running))
		}

		// Without CombinedOutput the same command keeps stderr apart.
		out, code, err = liveExec(ctx, t, e, running, ExecSpec{Cmd: failing})
		want(t, "stdout alone on exit 3", out, "ac")
		want(t, "exit code on exit 3", code, 3)
		if isErr(t, "Wait on exit 3", err) {
			want(t, "Wait error on exit 3", err.Error(),
				fmt.Sprintf("runtime/%s: exec %v on %s exited 3: b", e.engine, failing, running))
		}
	})

	t.Run("notfound/removed", func(t *testing.T) {
		stop := 1
		if _, err := e.raw.ContainerStop(ctx, autoRemove, client.ContainerStopOptions{Timeout: &stop}); err != nil {
			t.Fatalf("oracle stop %s: %v", autoRemove, err)
		}
		waitForRemoval(ctx, t, e, autoRemove, 60*time.Second)

		_, err := e.rt.Inspect(ctx, autoRemove)
		if isErr(t, "Inspect on a removed container", err) {
			isTrue(t, "IsNotFound(Inspect on a removed container)", IsNotFound(err))
		}
		_, err = e.rt.Stats(ctx, autoRemove)
		if isErr(t, "Stats on a removed container", err) {
			isTrue(t, "IsNotFound(Stats on a removed container)", IsNotFound(err))
		}
		_, err = e.rt.Exec(ctx, autoRemove, ExecSpec{Cmd: []string{"true"}})
		if isErr(t, "Exec on a removed container", err) {
			isTrue(t, "IsNotFound(Exec on a removed container)", IsNotFound(err))
		}
	})

	t.Run("notfound/missing", func(t *testing.T) {
		missing := "core-itest-reads-missing-" + suffix
		_, err := e.rt.Inspect(ctx, missing)
		if isErr(t, "Inspect on a missing name", err) {
			isTrue(t, "IsNotFound(Inspect on a missing name)", IsNotFound(err))
		}
		_, err = e.rt.Stats(ctx, missing)
		if isErr(t, "Stats on a missing name", err) {
			isTrue(t, "IsNotFound(Stats on a missing name)", IsNotFound(err))
		}
		_, err = e.rt.Exec(ctx, missing, ExecSpec{Cmd: []string{"true"}})
		if isErr(t, "Exec on a missing name", err) {
			isTrue(t, "IsNotFound(Exec on a missing name)", IsNotFound(err))
		}
	})

	t.Run("notfound/other errors", func(t *testing.T) {
		// The engine refuses an exec in a container that is not running, which
		// is an error, but not a not-found.
		_, err := e.rt.Exec(ctx, created, ExecSpec{Cmd: []string{"true"}})
		if isErr(t, "Exec on a container that is not running", err) {
			isTrue(t, "IsNotFound(Exec on a container that is not running) is false", !IsNotFound(err))
		}

		expired, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancelExpired()
		_, err = e.rt.Inspect(expired, running)
		if isErr(t, "Inspect with an expired context", err) {
			isTrue(t, "IsNotFound(Inspect with an expired context) is false", !IsNotFound(err))
		}

		gone := unreachable(t, e.engine)
		_, err = gone.Inspect(ctx, running)
		if isErr(t, "Inspect on an unreachable socket", err) {
			isTrue(t, "IsNotFound(Inspect on an unreachable socket) is false", !IsNotFound(err))
		}
		v, err := gone.Version(ctx)
		isErr(t, "Version on an unreachable socket", err)
		want(t, "Version on an unreachable socket", v, EngineVersion{})
	})

	t.Run("stats/stopped", func(t *testing.T) {
		stop := 1
		if _, err := e.raw.ContainerStop(ctx, running, client.ContainerStopOptions{Timeout: &stop}); err != nil {
			t.Fatalf("oracle stop %s: %v", running, err)
		}
		s, err := e.rt.Stats(ctx, running)
		if !noErr(t, "Stats on a stopped container", err) {
			return
		}
		raw := rawStats(ctx, t, e, running)
		isTrue(t, "Stats on a stopped container is the zero Stats", reflect.DeepEqual(s, Stats{}))
		sameTime(t, "stopped Read", s.Read, raw.Read)
		same(t, "stopped CPU.TotalUsage", s.CPU.TotalUsage, raw.CPUStats.CPUUsage.TotalUsage)
		same(t, "stopped CPU.SystemUsage", s.CPU.SystemUsage, raw.CPUStats.SystemUsage)
		same(t, "stopped CPU.OnlineCPUs", s.CPU.OnlineCPUs, raw.CPUStats.OnlineCPUs)
		same(t, "stopped Memory.Usage", s.Memory.Usage, raw.MemoryStats.Usage)
		same(t, "stopped Memory.Limit", s.Memory.Limit, raw.MemoryStats.Limit)
		sameSet(t, "stopped Networks interface names", mapKeys(s.Networks), mapKeys(raw.Networks))
		sameSet(t, "stopped Memory.Stats keys", mapKeys(s.Memory.Stats), mapKeys(raw.MemoryStats.Stats))
		same(t, "stopped BlockIO length", len(s.BlockIO), len(raw.BlkioStats.IoServiceBytesRecursive))
	})
}

// --- fixtures and the oracle ------------------------------------------------

// createFixture creates a container with the oracle client and registers its
// removal. The image is itestImage.
func createFixture(ctx context.Context, t *testing.T, e liveEngine, name string, cfg *container.Config, hc *container.HostConfig) string {
	t.Helper()
	cfg.Image = itestImage
	res, err := e.raw.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: hc})
	if err != nil {
		t.Fatalf("oracle create %s: %v", name, err)
	}
	id := res.ID
	t.Cleanup(func() {
		rctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, err := e.raw.ContainerRemove(rctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if err != nil && !cerrdefs.IsNotFound(err) {
			t.Errorf("cleanup remove %s (%s): %v", name, id, err)
		}
	})
	return id
}

// rawInspect reads a container with the oracle client.
func rawInspect(ctx context.Context, t *testing.T, e liveEngine, id string) container.InspectResponse {
	t.Helper()
	res, err := e.raw.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatalf("oracle inspect %s: %v", id, err)
	}
	if res.Container.State == nil || res.Container.HostConfig == nil {
		t.Fatalf("oracle inspect %s: no State or HostConfig", id)
	}
	return res.Container
}

// rawStats takes one stats sample with the oracle client, the request core
// makes.
func rawStats(ctx context.Context, t *testing.T, e liveEngine, id string) container.StatsResponse {
	t.Helper()
	res, err := e.raw.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		t.Fatalf("oracle stats %s: %v", id, err)
	}
	defer res.Body.Close()
	var s container.StatsResponse
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		t.Fatalf("oracle stats %s: decode: %v", id, err)
	}
	return s
}

// rawVersion asks the engine for its version with the oracle client.
func rawVersion(ctx context.Context, t *testing.T, e liveEngine) client.ServerVersionResult {
	t.Helper()
	v, err := e.raw.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		t.Fatalf("oracle version: %v", err)
	}
	return v
}

// rawStartedAt is the oracle's State.StartedAt, parsed as the criterion says:
// time.Parse with RFC 3339 and nanoseconds. An empty value is the zero time.
func rawStartedAt(t *testing.T, raw container.InspectResponse) time.Time {
	t.Helper()
	if raw.State.StartedAt == "" {
		return time.Time{}
	}
	started, err := time.Parse(time.RFC3339Nano, raw.State.StartedAt)
	if err != nil {
		t.Fatalf("oracle State.StartedAt %q: %v", raw.State.StartedAt, err)
	}
	return started
}

// rawProbeIndex returns the index of the engine's probe that started at start,
// or -1.
func rawProbeIndex(log []*container.HealthcheckResult, start time.Time) int {
	for j, r := range log {
		if r != nil && r.Start.Equal(start) {
			return j
		}
	}
	return -1
}

// waitForProbes waits until the oracle sees at least n probes in the
// container's health log.
func waitForProbes(ctx context.Context, t *testing.T, e liveEngine, id string, n int, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		res, err := e.raw.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatalf("oracle inspect %s: %v", id, err)
		}
		if h := res.Container.State.Health; h != nil && len(h.Log) >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("fewer than %d healthcheck probes on %s after %s (on Podman, run-podman.sh's ticker runs them)", n, id, limit)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitForRemoval waits until the oracle no longer finds the container.
func waitForRemoval(ctx context.Context, t *testing.T, e liveEngine, id string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		_, err := e.raw.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the engine still has the auto-remove container %s %s after it stopped (last inspect error: %v)", id, limit, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitForFile waits until path exists in the running container, checked with
// test -e through core's Exec.
func waitForFile(ctx context.Context, t *testing.T, e liveEngine, id, path string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		_, code, err := liveExec(ctx, t, e, id, ExecSpec{Cmd: []string{"test", "-e", path}})
		if err == nil && code == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear in %s after %s (last: exit %d, %v)", path, id, limit, code, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// liveExec runs spec in the container through core's Exec, reads its output to
// the end and waits for it.
func liveExec(ctx context.Context, t *testing.T, e liveEngine, id string, spec ExecSpec) (string, int, error) {
	t.Helper()
	h, err := e.rt.Exec(ctx, id, spec)
	if err != nil {
		t.Fatalf("Exec %v: %v", spec.Cmd, err)
	}
	out, err := io.ReadAll(h.Stdout)
	if err != nil {
		t.Fatalf("Exec %v: read output: %v", spec.Cmd, err)
	}
	code, werr := h.Wait()
	return string(out), code, werr
}

// unreachable returns a runtime of the engine's kind on a socket path that
// does not exist.
func unreachable(t *testing.T, engine string) liveRuntime {
	t.Helper()
	dir, err := os.MkdirTemp("", "core-itest")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "absent.sock")
	var rt liveRuntime
	if engine == "podman" {
		rt = NewPodman(socket)
	} else {
		rt = NewDocker(socket)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func blockKey(major, minor uint64, op string) string {
	return fmt.Sprintf("%d:%d:%s", major, minor, op)
}

// mapKeys returns a map's keys, sorted.
func mapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- assertions --------------------------------------------------------------
//
// Each reports through t.Errorf, so one run shows every assertion that fails,
// and returns whether the assertion held, so a caller can stop reading a value
// that is not there. The first group compares core's value with the engine's
// value read by the oracle. The second holds core's value against a value the
// test states.

// same holds core's value equal to the engine's.
func same[T comparable](t *testing.T, what string, core, engine T) bool {
	t.Helper()
	if core != engine {
		t.Errorf("%s: core %#v, engine %#v", what, core, engine)
		return false
	}
	return true
}

// sameTime holds core's time equal to the engine's.
func sameTime(t *testing.T, what string, core, engine time.Time) bool {
	t.Helper()
	if !core.Equal(engine) {
		t.Errorf("%s: core %s, engine %s", what, core.Format(time.RFC3339Nano), engine.Format(time.RFC3339Nano))
		return false
	}
	return true
}

// sameSet holds core's set of names equal to the engine's. Both are sorted.
func sameSet(t *testing.T, what string, core, engine []string) bool {
	t.Helper()
	if !reflect.DeepEqual(core, engine) {
		t.Errorf("%s: core %q, engine %q", what, core, engine)
		return false
	}
	return true
}

// atMost holds a counter from core's sample at most the same counter from the
// engine's later sample.
func atMost(t *testing.T, what string, core, engine uint64) bool {
	t.Helper()
	if core > engine {
		t.Errorf("%s: core %d, above the engine's later %d", what, core, engine)
		return false
	}
	return true
}

// notAfter holds the time of core's sample no later than the engine's later
// sample.
func notAfter(t *testing.T, what string, core, engine time.Time) bool {
	t.Helper()
	if core.After(engine) {
		t.Errorf("%s: core %s, after the engine's later %s", what, core.Format(time.RFC3339Nano), engine.Format(time.RFC3339Nano))
		return false
	}
	return true
}

// want holds a value equal to the one the test states.
func want[T comparable](t *testing.T, what string, got, expected T) bool {
	t.Helper()
	if got != expected {
		t.Errorf("%s = %#v, want %#v", what, got, expected)
		return false
	}
	return true
}

// isTrue holds a condition the test states.
func isTrue(t *testing.T, what string, cond bool) bool {
	t.Helper()
	if !cond {
		t.Errorf("%s: false", what)
		return false
	}
	return true
}

// noErr holds an error nil.
func noErr(t *testing.T, what string, err error) bool {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return false
	}
	return true
}

// isErr holds an error non-nil.
func isErr(t *testing.T, what string, err error) bool {
	t.Helper()
	if err == nil {
		t.Errorf("%s: nil error, want an error", what)
		return false
	}
	return true
}
