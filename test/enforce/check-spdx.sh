#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# SPDX guard (Testing Standard Level 3): every *.go and *.sh source file
# carries `SPDX-License-Identifier: GPL-3.0-or-later` in its first five lines
# (line one for a .go file, line two after a shebang for a .sh file, with room
# for a build tag above it). core is GPL-3.0-or-later, so the identifier is an
# exact match and any other one is refused.
#
#   check-spdx.sh            every *.go and *.sh in the repo outside testdata/
#   check-spdx.sh <path>...  those files, or every *.go and *.sh under a
#                            directory given. Nothing is skipped under an
#                            explicit path, so run-all.sh can feed it the
#                            committed negative fixtures in testdata/spdx.
#
# This guard covers the header only. The other half of the invariant, that the
# internal codename is absent from every public file, is not a committed test
# (a test or fixture that names the codename would publish it), and
# docs/TESTING.md labels it untested.
#
# Fails closed: a scan that sees no file at all is an error, never a pass.
#
# Exit 0 clean, 1 a file lacks the header, 2 the scan is broken.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
want='SPDX-License-Identifier: GPL-3.0-or-later'

files=()
if [ "$#" -gt 0 ]; then
  for p in "$@"; do
    if [ -d "$p" ]; then
      while IFS= read -r f; do files+=("$f"); done < <(find "$p" -name .git -prune -o -type f \( -name '*.go' -o -name '*.sh' \) -print | sort)
    elif [ -f "$p" ]; then
      files+=("$p")
    else
      echo "spdx: $p does not exist" >&2
      exit 2
    fi
  done
else
  # testdata/ is pruned relative to the repo root, so a fixture dir is only
  # skipped in the default scan. research-artifacts is a local untracked
  # scratch dir that never ships.
  while IFS= read -r f; do
    files+=("$f")
  done < <(cd "$repo" && find . -name .git -prune -o -name testdata -prune -o -name research-artifacts -prune -o -type f \( -name '*.go' -o -name '*.sh' \) -print | sed "s#^\./#$repo/#" | sort)
fi

if [ "${#files[@]}" -eq 0 ]; then
  echo "spdx: found no *.go or *.sh file to check (scan is broken)" >&2
  exit 2
fi

missing=""
for f in "${files[@]}"; do
  if ! head -n 5 "$f" | grep -qF "$want"; then
    missing="${missing}  ${f#"$repo"/}"$'\n'
  fi
done

if [ -n "$missing" ]; then
  echo "FAIL: no '$want' in the first five lines of:" >&2
  printf '%s' "$missing" >&2
  exit 1
fi
echo "spdx: OK (${#files[@]} file(s) carry the header)"
