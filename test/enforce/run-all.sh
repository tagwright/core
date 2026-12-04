#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# Runs every enforceability-layer check (Testing Standard) and reports a single
# pass/fail. Runs all of them even if an earlier one fails, so one CI run
# surfaces every problem at once. The Go-dependent checks (coverage, deadcode)
# need the toolchain; the text checks do not, but running them all together in
# golang:1.26 is simplest.
#
# Two kinds of step:
#
#   - Each check runs on the tree and must pass.
#   - Each guard that ships a committed negative fixture (the no-replace and
#     SPDX guards, in testdata/) also runs on that fixture and must go RED:
#     exit status exactly 1 (not 2, which means the scan itself broke) and the
#     fixture named in the output. A guard that passes its own known violation
#     fails this script, so the proof the guard can fail re-runs on every CI.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
fail=0

expect_red() {
  local guard="$1" fixture="$2"
  local out rc
  out="$("$here/$guard" "$here/testdata/$fixture" 2>&1)"; rc=$?
  if [ "$rc" -ne 1 ]; then
    echo "FAIL: $guard on the negative fixture testdata/$fixture exited $rc, want 1:" >&2
    printf '%s\n' "$out" >&2
    fail=1
    return
  fi
  if ! printf '%s' "$out" | grep -qF "$(basename "$fixture")"; then
    echo "FAIL: $guard went red on testdata/$fixture without naming it:" >&2
    printf '%s\n' "$out" >&2
    fail=1
    return
  fi
  echo "negative fixture testdata/$fixture: red as required ($guard)"
}

for check in check-skip-budget.sh check-wiring-coverage.sh check-deadcode.sh check-testing-doc.sh check-last-run.sh check-no-replace.sh check-spdx.sh; do
  echo "=== ${check} ==="
  if ! "$here/$check"; then
    fail=1
  fi
  echo
done

echo "=== negative fixtures ==="
expect_red check-no-replace.sh replace/go.mod
for f in missing.go late.go wrongid.go; do
  expect_red check-spdx.sh "spdx/$f"
done
echo

if [ "$fail" -ne 0 ]; then
  echo "enforce: FAIL (see above)"
  exit 1
fi
echo "enforce: all checks passed"
