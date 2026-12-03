// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

//go:build integration

// The live tests reach an engine only through the two helpers in this file,
// liveDocker and livePodman. They are the only places in the integration leg
// that skip, and they skip only when no engine is there. With
// CORE_ITEST_REQUIRE=1 they fail instead, which is how the run scripts and the
// self-hosted CI leg make an absent engine a red run rather than a quiet one.

package runtime

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// itestImage is a tiny image used to stand up a throwaway container. It is
// pulled on demand by the test (skipped if already present) so the test is
// self-contained on a fresh host with network access from the daemon. It
// carries the shell the combined-output exec needs.
const itestImage = "alpine:3.20"

// itestLabel is stamped on every object the integration test creates so a
// human (or a cleanup sweep) can find and remove anything a killed run
// orphaned: `docker ... --filter label=com.tagwright.core.itest=1`.
const itestLabel = "com.tagwright.core.itest"

// itestRequireEnv names the variable that turns an absent engine from a skip
// into a failure.
const itestRequireEnv = "CORE_ITEST_REQUIRE"

// itestRequired reports whether CORE_ITEST_REQUIRE asks for a live engine. Unset
// or empty means no and "1" means yes. Any other value fails the test, so a
// misspelt requirement can never turn into a skip.
func itestRequired(t *testing.T) bool {
	t.Helper()
	switch v := os.Getenv(itestRequireEnv); v {
	case "":
		return false
	case "1":
		return true
	default:
		t.Fatalf("%s=%q: want 1 or unset", itestRequireEnv, v)
		return true
	}
}

// liveRuntime is every capability the live tests drive. DockerRuntime and
// PodmanRuntime both satisfy it.
type liveRuntime interface {
	Runtime
	Provisioner
	NetworkInspector
	StatsReader
	VersionReader
}

// liveEngine is what a live test drives: core's runtime for the engine, and a
// moby client of its own on the same engine. The client is the test's oracle.
// It is built here, separately from the runtime, so a value the test reads
// with it never passes through core.
type liveEngine struct {
	rt  liveRuntime
	raw *client.Client
	// engine is "docker" or "podman", and target says how it was reached.
	engine string
	target string
}

// liveDocker returns a live Docker engine for the test. With DOCKER_HOST set,
// whatever its scheme, the runtime is NewDockerFromEnv() and the oracle client
// reads the same environment. Otherwise the runtime is NewDocker on the first
// conventional socket that exists. The engine must answer a List before the
// test starts. When there is no engine, the test skips, or fails under
// CORE_ITEST_REQUIRE=1.
func liveDocker(t *testing.T) liveEngine {
	t.Helper()
	required := itestRequired(t)

	var (
		rt     *DockerRuntime
		raw    *client.Client
		target string
		absent string
	)
	if host := os.Getenv("DOCKER_HOST"); host != "" {
		var err error
		rt, err = NewDockerFromEnv()
		if err != nil {
			// A malformed environment is a broken setup, not an absent engine.
			t.Fatalf("NewDockerFromEnv with DOCKER_HOST=%q: %v", host, err)
		}
		raw, err = client.New(client.FromEnv)
		if err != nil {
			t.Fatalf("oracle client from the environment: %v", err)
		}
		target = "DOCKER_HOST " + host
	} else if socket := dockerSocketForTest(); socket != "" {
		rt = NewDocker(socket)
		var err error
		raw, err = client.New(client.WithHost("unix://" + socket))
		if err != nil {
			t.Fatalf("oracle client on %s: %v", socket, err)
		}
		target = "socket " + socket
	} else {
		absent = "no Docker engine: DOCKER_HOST is unset and neither /var/run/docker.sock nor /run/docker.sock exists"
	}

	if absent == "" {
		absent = liveness(t, rt, raw, "docker", target)
	}
	if absent != "" {
		if required {
			t.Fatalf("%s=1 and %s", itestRequireEnv, absent)
		}
		t.Skip(absent + "; skipping the live Docker test")
	}
	return liveEngine{rt: rt, raw: raw, engine: "docker", target: target}
}

// livePodman returns a live Podman engine for the test: NewPodman on the socket
// podmanSocketForTest finds, with an oracle client on the same socket. The
// engine must answer a List before the test starts. When there is no engine,
// the test skips, or fails under CORE_ITEST_REQUIRE=1.
func livePodman(t *testing.T) liveEngine {
	t.Helper()
	required := itestRequired(t)

	var (
		rt     *PodmanRuntime
		raw    *client.Client
		target string
		absent string
	)
	if socket := podmanSocketForTest(); socket != "" {
		rt = NewPodman(socket)
		var err error
		raw, err = client.New(client.WithHost("unix://" + socket))
		if err != nil {
			t.Fatalf("oracle client on %s: %v", socket, err)
		}
		target = "socket " + socket
	} else {
		absent = "no Podman compat socket: CONTAINER_HOST and DOCKER_HOST name no unix socket that exists, and none of the conventional paths exists"
	}

	if absent == "" {
		absent = liveness(t, rt, raw, "podman", target)
	}
	if absent != "" {
		if required {
			t.Fatalf("%s=1 and %s", itestRequireEnv, absent)
		}
		t.Skip(absent + "; skipping the live Podman test")
	}
	return liveEngine{rt: rt, raw: raw, engine: "podman", target: target}
}

// liveness registers the cleanup of rt and raw and asks the engine for a List.
// It returns "" when the engine answered, logging how it was reached, and the
// reason when it did not.
func liveness(t *testing.T, rt Runtime, raw *client.Client, engine, target string) string {
	t.Helper()
	t.Cleanup(func() {
		_ = rt.Close()
		_ = raw.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := rt.List(ctx); err != nil {
		return fmt.Sprintf("the %s engine at %s is not answering (%v)", engine, target, err)
	}
	t.Logf("live %s engine at %s", engine, target)
	return ""
}

// dockerSocketForTest returns the first conventional Docker API socket that
// exists, or "". It never dials: existence is enough to decide whether to
// try, and the liveness check then asks the engine itself.
func dockerSocketForTest() string {
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// podmanSocketForTest returns a Podman compat API socket path that exists, or ""
// if none is reachable. It honours CONTAINER_HOST and DOCKER_HOST (unix:// only)
// and otherwise tries the conventional rootful and rootless locations. It never
// dials: existence is enough to decide whether to try, and the liveness check
// then asks the engine itself.
func podmanSocketForTest() string {
	for _, env := range []string{"CONTAINER_HOST", "DOCKER_HOST"} {
		if h := os.Getenv(env); strings.HasPrefix(h, "unix://") {
			p := strings.TrimPrefix(h, "unix://")
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}

	candidates := []string{"/run/podman/podman.sock", "/var/run/podman/podman.sock"}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		candidates = append(candidates, dir+"/podman/podman.sock")
	}
	candidates = append(candidates, fmt.Sprintf("/run/user/%d/podman/podman.sock", os.Getuid()))

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
