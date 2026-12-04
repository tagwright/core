# Testing and coverage

Coverage is documented honestly, as proven, compile-only, or untested.

## Verified SDK versions

core drives the moby split-out Engine API client, not the frozen
`github.com/docker/docker` monolith. This tag was built and verified against:

- `github.com/moby/moby/client v0.6.0`
- `github.com/moby/moby/api v1.56.0`

Both are normal-semver modules and neither pulls the daemon. The client is
pre-1.0 and has reshaped between v0.x minors, so these versions are pinned
explicitly and recorded here. Expect to re-tag core when the client moves. The
`github.com/docker/docker` dependency is gone, and with it the two
unreachable-but-flagged daemon advisories (GO-2026-4887, GO-2026-4883).

The module needs Go 1.26 (`go 1.26.0`, toolchain `go1.26.11`). `govulncheck ./...`
at `golang.org/x/vuln/cmd/govulncheck@v1.1.4` on go1.26.11 reports no
vulnerabilities, and the CI runs it on every push. (On go1.25.14 it reported 12
reachable advisories, 11 in the standard library and one in
`go.opentelemetry.io/otel/trace` v1.46.0, which is why the module moved.)

Run everything in a `golang:1.26` container with `GOTOOLCHAIN=local` and
`GOPRIVATE=github.com/tagwright/*`.

## Levels and engines

Every row is `proven`, `compile-only` or `untested`. Nothing here is `untested`.

| Level | What | Docker | Podman |
|---|---|---|---|
| 1, the pure core | mappings from engine JSON to core's types, by invariant and by real fixture | proven | proven |
| 2, wiring | the adapters against a hermetic HTTP server, and the `runtimetest` fake with a fault knob per operation | proven | proven |
| 3, invariants and guards | the enforceability layer below | proven | proven |
| Live | a real engine end to end | proven | proven |
| `StatsReader`, `VersionReader` assertions | `var _` compile asserts on both adapters | compile-only | compile-only |

The compile-only row is a type assertion in `runtime/docker.go` and
`runtime/podman.go`. Every behavior behind it is covered by the other rows.

## Level 1 and Level 2, hermetic

These need no engine and run in the offline suite (`go test -count=1 ./...`),
which the hosted CI leg runs.

Mappings are tested by invariant over the input space, and against JSON
captured from real engines in `runtime/testdata/`. `runtime/testdata/PROVENANCE.txt`
names each fixture's engine, engine and API version, rootful or rootless,
cgroup version and capture date, and `test/integration/capture.sh` re-captures
every one of them. The fixtures cover a running, stopped, created,
failed-start, auto-remove and healthchecked container (before and after its
first probe), the stats of a running and a stopped container, and each engine's
version response, on both Docker and Podman.

- Inspect fields: `TestMapInspectStartedAt`, `TestMapInspectStateError`,
  `TestMapInspectAutoRemove`, `TestMapInspectHealthLog`,
  `TestMapInspectNilPointers`, `TestInspectFieldsFixtures`,
  `TestInspectHealthBeforeFirstProbeBothEngines` and
  `TestInspectThroughAdaptersFillsFields`.
- Stats: `TestMapStatsDistinctValues`, `TestMapStatsAbsentAndEmpty`,
  `TestStatsFixturesBothEngines`, `TestStatsRequestIsOneShot`,
  `TestStatsStoppedContainerDefault`, `TestStatsMissingContainerIsNotFound`,
  `TestStatsFailsClosed` and `TestStatsClosesBodyOnEveryPath`, which checks the
  body is closed and no goroutine is left on every path.
- Version and not-found: `TestVersionFixturesBothEngines`,
  `TestVersionFailsClosed`, `TestIsNotFoundOnMissingContainer` and
  `TestIsNotFoundFalseCases`.
- `CombinedOutput`: `TestExecCombinedOutputInterleaves` and
  `TestExecWithoutCombinedOutputKeepsStderrSeparate`.
- `NewDockerFromEnv`: `TestNewDockerFromEnvUnixAndTCPHosts`,
  `TestNewDockerFromEnvDefaultHost`, `TestNewDockerFromEnvPinnedAPIVersion`,
  `TestNewDockerFromEnvConstructionErrors`,
  `TestNewDockerFromEnvLazyNetworkAndClose` (the client built at construction
  still serves calls after `Close`) and `TestNewDockerFromEnvTLS`, which covers
  the `<home>/.docker` fallback, the missing-file errors and the rule that
  construction never falls through to plain HTTP.
- The Podman decode contract, as before: `TestPodmanFixtureContainerList`,
  `TestPodmanFixtureContainerInspect` and `TestPodmanFixtureNetworksList` decode
  captured compat-API JSON through the api/v1.56.0 types exactly as the client
  decodes them on the wire and assert the contract, especially the `HostIP`
  zero-value mapping to `""` and the `netip.Addr` and `netip.Prefix` reads.
- The fake: `TestFaultKnobsSurface`, `TestFaultKnobsSurfaceTable`,
  `TestExecBlockHoldsReadsAndWait`, `TestStatsReturnsConfiguredSample` and
  `TestVersionReturnsConfigured` prove each knob of `runtimetest.Runtime`
  surfaces through the operation it names.

Podman reports a stopped container's stats as an error body on a 200, where
Docker sends a zeroed sample, and core makes both a zero `Stats` and a nil
error. The hermetic row for that is `TestStatsStoppedContainerDefault`, and
the live rows below confirm it against both engines.

Two engine differences the tests pin and a consumer should know. A
CPU percentage computed from Podman's deltas in a nested Podman may not reflect
the host's share, since its `system_cpu_usage` read about 1.5e9 where the Docker
engine around it read about 2e16. And `Memory.Limit` with no limit set is the
host's memory on Docker and is capped at the host's MemTotal on Podman.

## Live, Docker

Proven, end to end. `TestProvisionerDockerRoundTrip` runs against a live Docker
socket and drives the full Provisioner and Runtime surface: it pulls a tiny
image, creates an isolated (internal) network and a fresh volume, subscribes
`Watch`, creates and starts a container with that volume mounted on that
network, asserts the start event carries the container id, `Inspect`s the
running container (state running, image, the `/data` mount, and a valid IP on
the created network), asserts via `NetworkInspector` that the network really is
internal, execs a probe, pipes a payload through `ExecSpec.Stdin` and reads it
back, exercises `Kill` and `Stop` on teardown, and asserts the destroy event
after `RemoveContainer`, then tears every object down.

`TestEngineReadsDockerLive` covers the v0.10.0 reads against the same engine:
`Version`, the inspect fields on a running, a never-started, a failed-start and
an auto-remove container, a healthchecked container with its probe log, one
`Stats` sample of a running and of a stopped container, a `CombinedOutput` exec,
and `IsNotFound` on a removed, a missing and an otherwise failing request. Each
value is compared with the same value read by the test's own moby client, and
against a value the test set up.

All objects are prefixed `core-itest-` and labelled
`com.tagwright.core.itest=1`, and each is removed by a deferred cleanup
registered the moment it is created, so a mid-test failure still leaves nothing
behind.

## Live, Podman

Proven, end to end, with `TestProvisionerPodmanRoundTrip` (the same Watch,
Inspect, Kill and Stop coverage on `NewPodman`, which proves
`WithAPIVersionNegotiation` negotiates a working API version against a real
Podman compat socket, including Podman's `remove` to `EventDestroy` compat-event
quirk) and `TestEngineReadsPodmanLive`, the same reads as the Docker one.

## Reproducing the live rows

Both live tests are behind the `integration` build tag, so a plain `go test`
runs none of them. A `go test -tags integration` run needs an engine, and
without one each live test skips. With `CORE_ITEST_REQUIRE=1` it fails
instead, which is how an absent engine becomes a red run and not a quiet one.
The two scripts below set it.

- `test/integration/run-docker.sh` stands up a pinned `docker:<version>-dind`
  (privileged, plain socket on a named volume), builds the test binary with
  `test/integration/Dockerfile.itest`, runs the Docker live tests against it
  and fails unless the saved log holds a `--- PASS:` line for each.
- `test/integration/run-podman.sh` does the same with a pinned, rootful
  `quay.io/podman/stable`, started through `CORE_ITEST_PODMAN_START` in
  `test/integration/lib.sh` (without it a stats call there is a 500, because the
  image turns container cgroups off). Podman schedules healthcheck probes with
  systemd timers and the nested Podman has no systemd, so the script runs a
  probe ticker inside the engine that calls `podman healthcheck run` once a
  second on the containers labelled for it. The wait for the Podman service to
  come up is bounded at 180 seconds.
- `test/integration/capture.sh` re-captures the fixtures from the same two
  engines.

Every object the scripts create is named `core-itest-*`, every volume carries
`org.techgaud.reap=ttl`, and cleanup runs on exit. The scripts never talk to any
other engine. The self-hosted CI leg, `.github/workflows/ci-selfhosted.yml`,
runs the Docker tests against the runner's isolated dind and then runs
`test/integration/run-podman.sh`, on a push to main and on a manual dispatch,
never on a pull request.

`test/integration/LAST-RUN` records the last local run of both scripts. Both
engines are CI-gated, so it carries `operator_run: none` and its run lines are
informational.

## Level 3 guards and the enforceability layer

`test/enforce/run-all.sh` runs the gates below on every CI. Each guard with a
committed negative fixture is also run on that fixture and must fail. The hosted
leg also runs `govulncheck ./...` at the pin above, which must report no
vulnerabilities.

- `test/enforce/check-no-replace.sh`: no `replace` directive in a pushed
  `go.mod`. Proven, with the negative fixture `test/enforce/testdata/replace/go.mod`.
- `test/enforce/check-spdx.sh`: an SPDX header on every `*.go` and `*.sh`
  file outside `testdata/`. Proven, with the negative fixtures
  `test/enforce/testdata/spdx/missing.go`, `late.go` and `wrongid.go`.
- The internal codename absent from every public file: proven, but not in this
  repo. A committed test or fixture here would have to contain the codename,
  which would publish it, so the gate is the pre-push hook in the maintainers'
  private leak-guard tooling. Its committed negative-fixture test drives the
  real hook and asserts it refuses a push to an external remote that carries the
  name in a file or in a commit message, and lets a push to an on-server remote
  through. That proof lives in the maintainers' private tooling and is not run
  by this repo's CI. Its limits: the blocklist exists only in the maintainers'
  private tooling, a clone without the hook or a push with `--no-verify` is not
  scanned, and a remote on a local path counts as private and is not scanned.
- `test/enforce/check-skip-budget.sh`: no skip in the always-run leg, and at
  most the two engine-absent skips in `runtime/live_helpers_test.go` in the
  integration leg.
- `test/enforce/check-wiring-coverage.sh`: a coverage floor on `runtime` and
  `runtime/runtimetest` that may only rise.
- `test/enforce/check-deadcode.sh`: `deadcode -test`, untagged and with
  `-tags integration`, no allowlist.
- `test/enforce/check-testing-doc.sh`: every test and path this document cites
  exists in the tree.
- `test/enforce/check-last-run.sh`: `test/integration/LAST-RUN` is well formed.
  Both engines' live tests are CI-gated, so it records `operator_run: none`.

## Public API stability

The exported surface of v0.10.0 is additive. `go doc -all ./runtime` and
`go doc -all ./runtime/runtimetest` at the tag, diffed against v0.9.0, show
additions and doc-comment changes only: every v0.9.0 type, field, function and
method signature is byte-identical. The proof is clean-room. A first consumer
written against v0.9.0 (empty module cache, no `replace`) imports `runtime`,
constructs `NewDocker` and `NewPodman`, and type-asserts `NetworkInspector` and
`Provisioner`, and it compiles against the new tag with no edit. A second
consumer type-asserts `StatsReader` and `VersionReader`, calls
`NewDockerFromEnv` and reads every new field, and it compiles too. Both resolve
core through the real `go get` path at the tag, not a `replace`.
