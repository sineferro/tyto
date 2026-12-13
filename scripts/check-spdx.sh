#!/usr/bin/env bash
# Fails if any Go file git tracks or would track lacks the SPDX license header on its first line.
set -euo pipefail
missing=0
while IFS= read -r -d '' f; do
  [[ -f "$f" ]] || continue
  if [[ "$(head -n1 "$f")" != "// SPDX-License-Identifier: BSD-3-Clause" ]]; then
    echo "missing SPDX header: $f"; missing=1
  fi
done < <(git ls-files -z --cached --others --exclude-standard -- '*.go' ':!:testing/testdata/*')
exit $missing
