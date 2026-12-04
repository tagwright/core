# Enforceability layer

These are the CI-enforceable checks the tagwright Testing Standard calls its
enforceability layer. They turn the standard's rules from prose into gates that
re-run on every CI, so a rule fails the build the moment it stops being true
rather than living in someone's memory.

All of them run on the **hosted** CI leg (`.github/workflows/ci.yml`), beside
`go build`, `go vet` and `go test`. None needs a Docker socket. The live tests
need one, and they run on the self-hosted leg
(`.github/workflows/ci-selfhosted.yml`) through `test/integration/run-docker.sh`
and `run-podman.sh`.

Run them all locally the way CI does, in a `golang:1.26` container (there is no
host Go):

    docker run --rm -v "$PWD":/w -v core-gomodcache:/go/pkg/mod -w /w \
      -e GOTOOLCHAIN=local -e GOFLAGS=-buildvcs=false golang:1.26 \
      sh -c 'test/enforce/run-all.sh'

`run-all.sh` runs every check below on the tree, which must pass, and runs each
guard that ships a negative fixture on that fixture, which must go red. It runs
all of them even when one fails, so one run surfaces every problem.

## core is a library

core is a Go **library** module (`github.com/tagwright/core`, no `main`
package: `runtime` and `runtime/runtimetest`). Two checks are adapted for that.

- **Dead-code rooting.** `check-deadcode.sh` asks `go list` whether a `main`
  package exists and roots accordingly, never by a per-repo flag. A library
  roots at its own test binaries, `deadcode -test ./...`, because a library's
  only attestable entrypoint is its test suite. It runs twice, once untagged and
  once with `-tags integration`, so a helper used only by a tagged test is not
  reported dead, and a helper that serves no test in either partition is. Every
  finding is actionable: an unexported hit is a dead helper (delete or wire), an
  exported hit is untested API surface owed a test, and a `_test.go` hit is dead
  scaffolding, or a helper that serves only a tagged test and belongs behind
  that tag. There is no allowlist. The one blind spot is the Standard's own: a
  helper reached only by its own unit test and never by an exported path is
  invisible to the test root.
- **Coverage floor.** With no daemon wiring to scope to, the floor covers the
  library's own packages, `runtime` and `runtime/runtimetest`, at measured
  coverage. See `coverage-floor.txt`.

## The checks

### `check-skip-budget.sh`, the skip budget

A `t.Skip` is how a test goes green without proving anything, so the standard
caps them. Skips split by build tag:

- **Always-run leg** (no `//go:build integration` tag): banned, budget **0**.
- **Integration leg** (`//go:build integration` files): the allowed
  resource-absent skips, capped at `skip-budget.txt`, a ratchet. The budget is
  **2**, the two engine helpers in `runtime/live_helpers_test.go`. With
  `CORE_ITEST_REQUIRE=1`, which both run scripts and the self-hosted leg set,
  those helpers fail instead of skipping.

### `check-wiring-coverage.sh`, the coverage floor

A per-package statement-coverage floor from `coverage-floor.txt`, measured with
`go test -count=1 -cover`, untagged. It may only rise.

### `check-deadcode.sh`, the built-but-not-wired analyzer

See above. Pinned to `golang.org/x/tools/cmd/deadcode@v0.38.0`.

### `check-testing-doc.sh`, the docs/TESTING.md citation check

Asserts every test name and path `docs/TESTING.md` cites exists in the tree. A
citation is a backtick span. A path is a span ending in `.go`, `.sh` or
`.itest.yml`, or a `.md` containing a slash. A test is `Test<Name>`, and a
trailing `*` makes it a prefix glob. Existence is an exact-or-suffix match
against the tree. A span containing `github.com/` is informational. A bare path
that does not exist is drift and fails the gate.

### `check-last-run.sh`, the live-harness attestation

Asserts `test/integration/LAST-RUN` exists and is well-formed, and that any
operator-run scenario it names carries a real attestation sha. core's
`operator_run` is `none`: both engines' live tests are CI-gated, so the run lines
in `LAST-RUN` are informational. With `--release <sha>` it also requires an
operator-run attestation to match the tagged sha exactly.

### `check-no-replace.sh`, no `replace` in a pushed go.mod

Refuses a `replace` directive (one-line or block form) in any `go.mod` outside
`testdata/`. Negative fixture: `testdata/replace/go.mod`.

### `check-spdx.sh`, the SPDX header

Requires `SPDX-License-Identifier: GPL-3.0-or-later` in the first five lines of
every `*.go` and `*.sh` file outside `testdata/`. Negative fixtures, each a `.go`
file the go tool ignores: `testdata/spdx/missing.go` (no header),
`testdata/spdx/late.go` (the header past line five) and `testdata/spdx/wrongid.go`
(another license). The other half of the invariant, that the internal codename
is absent from every public file, is not a committed test here, because a test or
fixture naming the codename would publish it. It is gated by the pre-push hook
in the maintainers' private leak-guard tooling, which has its own committed
negative-fixture test. `docs/TESTING.md` says so. Its limits: the blocklist
exists only in the maintainers' private tooling, a clone without the hook or a
push with `--no-verify` is not scanned, and a remote on a local path counts as
private and is not scanned.

## The committed data files

- `skip-budget.txt`: the integration-leg skip ceiling.
- `coverage-floor.txt`: per-package floors, `<package> <percent>`.

Lowering a floor, or raising the skip budget without naming the skip it admits,
is the move the standard's "never weaken a gate to make code pass" rule forbids.
