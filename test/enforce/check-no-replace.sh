#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# No-replace guard (Testing Standard Level 3): a pushed go.mod carries no
# `replace` directive. A replace points a consumer's build at a path or fork
# that exists only on one machine, and a module that other modules require must
# resolve from its own tag alone.
#
#   check-no-replace.sh              every go.mod in the repo outside testdata/
#   check-no-replace.sh <go.mod>...  exactly those files (run-all.sh feeds the
#                                    committed negative fixture this way)
#
# Both the one-line form and the block form (`replace (`) are refused. A
# `replace` inside a // comment is not a directive and is not refused. The
# check fails closed: a file that is missing, empty or has no `module` line is
# an error, and a scan that finds no go.mod at all is an error, never a pass.
#
# Exit 0 clean, 1 a replace was found, 2 the scan itself is broken.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"

files=()
if [ "$#" -gt 0 ]; then
  files=("$@")
else
  # research-artifacts is a local untracked scratch dir that never ships.
  while IFS= read -r f; do
    files+=("$f")
  done < <(cd "$repo" && find . -name .git -prune -o -name testdata -prune -o -name research-artifacts -prune -o -type f -name go.mod -print | sed "s#^\./#$repo/#" | sort)
fi

if [ "${#files[@]}" -eq 0 ]; then
  echo "no-replace: found no go.mod to check (scan is broken)" >&2
  exit 2
fi

bad=0
for f in "${files[@]}"; do
  if [ ! -s "$f" ]; then
    echo "no-replace: $f is missing or empty" >&2
    exit 2
  fi
  if ! grep -qE '^module[[:space:]]' "$f"; then
    echo "no-replace: $f has no module line, so it is not a go.mod" >&2
    exit 2
  fi
  # Drop // comments, then look for a replace keyword opening a directive.
  hits="$(sed -E 's#//.*$##' "$f" | grep -nE '^[[:space:]]*replace([[:space:]]|\()' || true)"
  if [ -n "$hits" ]; then
    echo "FAIL: $f carries a replace directive:" >&2
    printf '%s\n' "$hits" | sed 's/^/      /' >&2
    bad=1
  fi
done

if [ "$bad" -ne 0 ]; then
  echo "      Remove it. A pushed go.mod must resolve from tags alone." >&2
  exit 1
fi
echo "no-replace: OK (${#files[@]} go.mod file(s), no replace directive)"
