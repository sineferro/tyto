#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Prints the license texts that go with a release binary: this repository's own, those of the data it embeds, and
# those of every module scripts/release-modules.txt allows it to link. Most ask that a binary come with their text.
set -euo pipefail
cd "$(dirname "$0")/.."

text() { printf '\n==== %s\n\n' "$1"; cat -- "$2"; }

echo "The licenses of this program and of what is built into it. The Go standard library has that of the golang.org/x modules."
text "$(go list -m)" LICENSE
git ls-files -- '*LICENSE-*.md' | while IFS= read -r f; do text "$f" "$f"; done
grep -v '^#' scripts/release-modules.txt | grep . | while IFS= read -r mod; do
	dir=$(go mod download -json "$mod@$(go list -m -f '{{.Version}}' "$mod")" | sed -n 's/^\t"Dir": "\(.*\)",$/\1/p')
	# Its test data is not linked, nor are the licenses of that.
	found=$(find "$dir" \( -name testdata -o -name testing \) -prune -o -type f \
		\( -name 'LICENSE*' -o -name 'LICENCE*' -o -name 'NOTICE*' -o -name 'COPYING*' \) -print | sort)
	if [ -z "$found" ]; then
		echo "$mod has no license file" >&2; exit 1
	fi
	while IFS= read -r f; do text "$mod: ${f#"$dir"/}" "$f"; done <<<"$found"
done
