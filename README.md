# tagwright/core

Shared Go building blocks for the tagwright suite. The first piece is
`runtime`, a container-runtime abstraction over Docker and Podman. It talks to a
Docker Engine API-compatible socket and exposes the operations the suite's tools
need: list and inspect containers, watch the socket for lifecycle events, read
compose project/service labels, stop and start containers, exec into them, and a
set of normalized Container and Mount types so callers do not deal in
engine-specific shapes. A single request-and-mapping core is shared by a Docker
adapter and a Podman adapter that differ only in their default socket path and
how they read compose identity off a container's labels.

This module is a leaf: its only non-stdlib dependency is the moby Engine API
client (`github.com/moby/moby/client` and `github.com/moby/moby/api`, the
split-out replacements for the frozen `github.com/docker/docker` monolith). It
was extracted from ballast so a second consumer can share the same abstraction.

## Install

    go get github.com/tagwright/core

Import it as `github.com/tagwright/core/runtime`.

## Optional capabilities

The base `Runtime` interface is the stable contract every adapter satisfies:
list, inspect, watch, exec, stop, start, kill, restart, and close. Capabilities
added after v0.2.0 land as separate optional interfaces rather than new
`Runtime` methods, so a new capability never breaks an existing consumer's mock
or alternate `Runtime` implementation. A consumer type-asserts for the
capability it wants:

    if ni, ok := rt.(runtime.NetworkInspector); ok {
        nets, err := ni.ListNetworks(ctx)
        // ...
    }

- `NetworkInspector` (v0.3.0): `ListNetworks(ctx)` returns each network's subnet
  CIDRs, driver, internal flag, and labels, for classifying a destination as
  own-network, LAN, or internet. Both the Docker and Podman adapters satisfy it.
- `Provisioner` (v0.4.0): stand up and tear down throwaway objects to prove a
  restore in a sandbox with no path to production. `PullImage`, `CreateNetwork`
  (always internal, no external routing), `RemoveNetwork`, `CreateVolume`,
  `RemoveVolume`, `CreateContainer` (volume mounts, on a network, no published
  ports, created but started only on request), and `RemoveContainer` (with its
  anonymous volumes). Every create spec carries a `Labels` map so a caller can
  find and sweep orphans after a crash. The caller owns teardown, not core.
  Both the Docker and Podman adapters satisfy it. This is the surface
  ballast's `ballast verify` command drives.
- `StatsReader` (v0.10.0): `Stats(ctx, id)` returns one resource sample taken at
  once (CPU time, memory usage and limit, per-interface network bytes, block I/O),
  raw, with no percentages computed. Both adapters satisfy it. The request is a
  one-shot, so there is no `precpu` to diff against: a CPU percentage is your
  delta between two of your own samples. A zero `CPU.SystemUsage` means the
  engine reported none, so treat that sample as missing, and an `OnlineCPUs` of 0
  means absent (fall back to `len(PercpuUsage)`, then 1). A container that is
  not running gives a zero `Stats` and a nil error on both engines, so treat an
  all-zero sample as no sample.
- `VersionReader` (v0.10.0): `Version(ctx)` returns the engine's version and API
  version as an `EngineVersion`. A successful call is the reachability probe, so
  there is no separate ping. Both adapters satisfy it.

Both are asserted the same way as the capabilities above
(`rt.(runtime.StatsReader)`, `rt.(runtime.VersionReader)`).

Other v0.10.0 additions that are not capabilities:

- `runtime.IsNotFound(err)` is true for an engine answer that the thing does not
  exist (HTTP 404), so a caller that listed containers can skip one that went
  away before its `Inspect`, and still fail on any other error. It is false for
  an unreachable socket and for a context deadline.
- `ExecSpec.CombinedOutput`: when true, standard error is interleaved into
  `Stdout` in arrival order and the error `Wait` returns carries no stderr text.
  False, the default, behaves as before.
- `NewDockerFromEnv()` builds a Docker adapter from `DOCKER_HOST`,
  `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH` and `DOCKER_API_VERSION`, read once at
  construction, and returns a configuration error then rather than on first use.
  It is the way to reach a TCP or TLS engine. See [docs/SECURITY.md](docs/SECURITY.md)
  for what that widens.
- `runtimetest.Runtime` satisfies `StatsReader` and `VersionReader`, with
  `ContainerStats` and `EngineVersion` for sample data, a `Faults` knob per
  operation (`List`, `Inspect`, `Stats`, `Version`, `Exec` and the rest), and
  `ExecResult.Block` to hold an exec open.

## Normalized types

- `Container`: id, name, state, labels, mounts, compose project and service,
  image, log driver, env, health, and `Networks`. Inspect also fills `HealthLog`
  (the engine's probe log, oldest first, as `HealthProbe` entries of start, end,
  exit code and raw output), `StartedAt` (the zero `time.Time` for a container
  that never ran), `StateError` (the raw `State.Error`) and `AutoRemove`.
- `Stats`: one sample, as `Read` time, `CPU` (`CPUStats`: total and system usage,
  online CPUs, per-CPU usage), `Memory` (`MemoryStats`: usage, limit and the
  engine's stats map), `Networks` (`NetworkIO` per interface) and `BlockIO`
  (`BlockIOEntry` values). A field the engine did not report is zero, or nil for
  a map or slice.
- `EngineVersion`: the engine's `Version` and `APIVersion`.
- `ContainerNetwork`: one network a container is attached to, and the IP
  addresses it holds on that network.
- `Network`: a network's name, id, driver, internal flag, subnet CIDRs, and
  labels.
- `Mount`: a normalized bind, tmpfs, or named-volume mount.

## Versions

- v0.10.0: lifecycle, health and stats reads, and a minimum Go of 1.26. Every
  addition is additive: `Runtime`, `NetworkInspector`, `Provisioner`, every v0.9.0
  type, field and function signature, and `NewDocker`/`NewPodman` are unchanged,
  and `go doc -all` against v0.9.0 shows only additions plus doc-comment edits.
  - Added: `Container.HealthLog`, `StartedAt`, `StateError` and `AutoRemove`, the
    `HealthProbe` type, the `StatsReader` and `VersionReader` capabilities with
    the `Stats`, `CPUStats`, `MemoryStats`, `NetworkIO`, `BlockIOEntry` and
    `EngineVersion` types, `ExecSpec.CombinedOutput`, `IsNotFound`,
    `NewDockerFromEnv`, and the matching `runtimetest` fakes and fault knobs.
  - Go 1.26 is the minimum for consumers (`go 1.26.0`, toolchain `go1.26.11`).
    Go 1.25 is out of support, and `govulncheck` on go1.25.14 reported 12
    reachable advisories, 11 in the standard library and one in
    `go.opentelemetry.io/otel/trace` v1.46.0. The OpenTelemetry fix that clears
    the last one needs 1.26 too, so the otel modules moved to v1.47.0. On go1.26.11
    `govulncheck ./...` reports none.
  - `NewDockerFromEnv` with `DOCKER_TLS_VERIFY` set and `DOCKER_CERT_PATH` unset
    or empty reads the certificates from `<home>/.docker`, as the docker CLI and
    docker-py do. The moby client alone would configure no TLS there and connect
    over plain HTTP. If the home directory is unknown or `ca.pem`, `cert.pem` or
    `key.pem` is missing, construction fails and names the path. It never falls
    back to plain HTTP. `DOCKER_CERT_PATH` without `DOCKER_TLS_VERIFY` still
    presents the client certificate without verifying the server.
  - Stopped containers: `Stats` on a container that is not running returns a zero
    `Stats` and a nil error on both engines. Docker answers with a zeroed sample
    and Podman with an error body on a 200, and core makes them the same, so an
    all-zero sample means no sample. A container that does not exist is an error
    for which `IsNotFound` is true.
  - Engine differences a consumer needs to know:
    - Health before the first probe: a container with a healthcheck reads
      `Health` `starting` with a nil `HealthLog` on both engines (Docker sends
      `Log: []`, Podman `Log: null`). `starting` with no log is not the absence
      of a healthcheck.
    - `Memory.Limit` for a container with no limit is the host's memory on Docker
      and is capped at the host's MemTotal on Podman. It is never 0.
    - `Memory.Stats` is nil on Podman, so a working-set figure built from usage
      minus page cache is not available there.
    - `BlockIO` is nil when the engine reports no entries. Podman reported none
      in the test harness, even after a write.
    - `CPU.SystemUsage` scales differently per engine, and in a nested Podman it
      was about 1.5e9 against about 2e16 on the Docker engine around it, so a CPU
      percentage from Podman's deltas may not reflect the host's share.
    - `Container.ExitCode` is 0 when the engine omits it, so pair it with
      `State` `exited` and `StartedAt`.
    - With `CombinedOutput`, read `Stdout` to completion before `Wait`. `Wait`
      does not return on context cancellation, so bound a check with your own
      timer.
- v0.9.0: moby client migration. The Engine API client moves off the frozen
  `github.com/docker/docker v28.5.2+incompatible` monolith onto the split-out
  `github.com/moby/moby/client v0.6.0` and `github.com/moby/moby/api v1.56.0`
  modules, which removes the two unreachable-but-flagged docker/docker daemon
  advisories (GO-2026-4887, GO-2026-4883) from the dependency graph. The public
  API is unchanged: `Runtime`, `NetworkInspector`, `Provisioner`, every exported
  type, and the `NewDocker`/`NewPodman` signatures are byte-identical, so a
  consumer bumps to this tag with no code change. Four observable behavior
  changes come with the reshaped api types and are why this is a minor, not a
  patch:
  - `Port.HostIP` for an unbound binding is now the empty string `""`, mapped
    from the zero `netip.Addr`, where before it could carry the daemon's raw
    value. A reachability consumer reads `""`/`0.0.0.0`/`::` as all-interfaces
    and a loopback address as host-only, unchanged.
  - A single malformed subnet or port key from the daemon now fails the whole
    `ListNetworks` / `Inspect` call (the strongly-typed `netip.Prefix` /
    `network.Port` decode rejects it inside the client) rather than silently
    dropping the one bad entry. A well-formed daemon response never triggers
    this, and empty values still decode to the zero value and are skipped.
  - `PullImage` now surfaces an in-stream pull error (a `200` followed by an
    `{"error": ...}` message) via the client's `Wait`, where the old
    drain-and-discard swallowed it and a failed pull returned nil.
  - The client enforces a `MinAPIVersion` of `1.40`, so Podman 1.x/2.x and
    Docker older than 19.03 now error on the first call instead of being
    clamped. Supported Podman (API 1.40 at v3.4/v4.0 and up) and current Docker
    are unaffected.
- v0.4.0: provisioning. The `Provisioner` optional capability
  (`PullImage`, `CreateNetwork`, `RemoveNetwork`, `CreateVolume`,
  `RemoveVolume`, `CreateContainer`, `RemoveContainer`) with its `NetworkSpec`,
  `VolumeSpec`, `ContainerSpec`, and `VolumeMount` spec types, for standing up
  a throwaway restore sandbox on an isolated network. Adds an optional
  `ExecSpec.Stdin` field so `Exec` can pipe a dump into a restoring process
  (nil keeps the prior behavior). Both changes are additive: the `Runtime`
  interface is unchanged.
- v0.3.0: network introspection. `NetworkInspector.ListNetworks`, `Network`,
  `ContainerNetwork`, and `Container.Networks`, for egress classification.
- v0.2.0: `Kill` and `Restart`, and `Container` gains image, log driver, env,
  and health.
- v0.1.0: initial extraction from ballast. The `Runtime` abstraction over Docker
  and Podman with normalized `Container` and `Mount` types.

## Testing

Coverage is documented honestly in [docs/TESTING.md](docs/TESTING.md), broken
down by level and by engine: what is proven, what is compile-only, and what is
untested. Both engines' live tests run in CI against throwaway engines, and
[test/integration/run-docker.sh](test/integration/run-docker.sh) and
[test/integration/run-podman.sh](test/integration/run-podman.sh) reproduce them
locally.

The security posture, and what a consumer is granting when it hands core a
runtime socket, is written up in [docs/SECURITY.md](docs/SECURITY.md).

Licensed under GPL-3.0-or-later. See LICENSE.
