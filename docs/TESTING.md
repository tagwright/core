# Testing and coverage

Coverage is documented honestly, as proven, compile-only, or untested.

## Verified SDK versions

core drives the moby split-out Engine API client, not the frozen
`github.com/docker/docker` monolith. This tag was built and verified against:

- `github.com/moby/moby/client v0.6.0`
- `github.com/moby/moby/api v1.56.0`

Both are normal-semver modules and neither pulls the daemon. The client is
pre-1.0 and has reshaped between v0.x minors, so these versions are pinned
explicitly and recorded here; expect to re-tag core when the client moves. The
`github.com/docker/docker` dependency is gone, and with it the two
unreachable-but-flagged daemon advisories (GO-2026-4887, GO-2026-4883):
`govulncheck ./...` in the go1.25 toolchain reports neither.

Run everything in a golang:1.25 container with `GOTOOLCHAIN=local` and
`GOPRIVATE=github.com/tagwright/*`.

## Docker

Proven, end to end. `go build`, `go vet`, and `go test ./...` run green in
golang:1.25 against the moby client/api versions above. The runtime package's
unit tests, including the mapping tests rewritten against the strongly-typed
api types, run green.

`TestProvisionerDockerRoundTrip` runs against a live Docker socket and drives the
full Provisioner and Runtime surface on the new client: it pulls a tiny image,
creates an isolated (internal) network and a fresh volume, subscribes `Watch`,
creates and starts a container with that volume mounted on that network, asserts
the start event carries the container id, `Inspect`s the running container (state
running, image, the `/data` mount, and a valid IP on the created network),
asserts via `NetworkInspector` that the network really is internal, execs a
probe, pipes a payload through `ExecSpec.Stdin` (the 8-byte StdCopy demux over
the hijacked exec attach) and reads it back, exercises `Kill` and `Stop` on
teardown, and asserts the destroy event after `RemoveContainer`, then tears every
object down. All objects are prefixed `core-itest-` and labelled
`com.tagwright.core.itest=1`, and each is removed by a deferred cleanup
registered the moment it is created, so a mid-test failure still leaves nothing
behind and nothing outside the test's own objects is ever touched. The test skips
cleanly when no Docker socket is reachable, so `go test ./...` stays green on a
host with no daemon. Run it with the socket mounted into the golang container
(`-v /var/run/docker.sock:/var/run/docker.sock`), e.g.
`go test ./runtime -run TestProvisionerDockerRoundTrip -v`.

## Podman

Proven at the decode-and-map contract level (hermetic) and end to end against a
live Podman socket.

Hermetic. `TestPodmanFixture...` decode captured Podman compat-API JSON
(`/containers/json`, `/containers/{id}/json` including an unbound `"HostIp": ""`
case, and `/networks`) through the api/v1.56.0 types exactly as the client
decodes them on the wire, run them through core's mappings, and assert the
contract, especially the two fields the type reshape touches: the `HostIP`
zero-value mapping to `""` and the `netip.Addr`/`netip.Prefix` IP and subnet
reads. These need no Podman host and run in the offline suite, so they carry the
Podman coverage for those fields today. The fixtures live in
`runtime/testdata/podman_*.json`.

Live, proven. `TestProvisionerPodmanRoundTrip` mirrors the Docker round-trip on
`NewPodman` with the same Watch/Inspect/Kill/Stop coverage, proving
`WithAPIVersionNegotiation` negotiates a working API version against a real
Podman compat socket (including Podman's `remove`->`EventDestroy` compat-event
quirk). It skips cleanly when no Podman compat socket is reachable, so the
offline suite stays green.

Last run: PASS (10.80s) on 2026-09-26 against Podman Engine 5.8.4, via an
ephemeral rootless podman-in-a-container harness (`quay.io/podman/stable`, the
`podman system service` compat socket shared into the test container over a
docker volume). The harness was stood up for the run and torn down immediately
after with zero residue, and it ran its own nested engine in isolation from the
host runtime. To reproduce, reach a Podman compat socket into the test container
(mount it and set `CONTAINER_HOST=unix:///path`, or mount it at
`/run/podman/podman.sock`) and run
`go test ./runtime -run TestProvisionerPodmanRoundTrip -v`.

## Level 3 guards and the enforceability layer

`test/enforce/run-all.sh` runs the gates below on every CI. Each guard with a
committed negative fixture is also run on that fixture and must fail.

- `test/enforce/check-no-replace.sh`: no `replace` directive in a pushed
  `go.mod`. Proven, with the negative fixture `test/enforce/testdata/replace/go.mod`.
- `test/enforce/check-spdx.sh`: an SPDX header on every `*.go` and `*.sh`
  file outside `testdata/`. Proven, with the negative fixtures
  `test/enforce/testdata/spdx/missing.go`, `late.go` and `wrongid.go`.
- The internal codename absent from every public file: untested at Level 3. A
  committed test or fixture would have to contain the codename, which would
  publish it in this public repo, so there is no committed check for it. This is
  a tracked debt, and the mechanism is open.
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

The exported surface is unchanged across this migration. A clean-room consumer
(empty module cache, no sibling directory, a `replace` to the local core)
importing `runtime`, constructing `NewDocker`/`NewPodman`, and type-asserting
`NetworkInspector` and `Provisioner` compiles with no code change, and
`go doc -all ./runtime` matches v0.8.0 signature for signature.
