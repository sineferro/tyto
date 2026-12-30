#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Checks a release binary, of any target, before it ships: it holds no test hook, links only the modules
# scripts/release-modules.txt allows, and will report the right version. With STAMP it must hold that stamp;
# without, its build information must name the clean HEAD of the work tree it runs in, so that its version
# is that commit's hash rather than unknown or -dirty. A cross-built binary cannot run here, and -trimpath
# leaves -ldflags out of the build information, so the stamp is found by its bytes; a binary built for this
# host is also run, and must print exactly that version and mark an output it makes with the version of its roost.
set -euo pipefail
if [ $# -lt 1 ] || [ $# -gt 2 ]; then
	echo "usage: check-release-binary.sh BINARY [STAMP]" >&2
	exit 2
fi
bin=$1 stamp=${2:-}

info=$(go version -m "$bin")
setting() { awk -v k="$1=" '$1 == "build" && index($2, k) == 1 { print substr($2, length(k) + 1) }' <<<"$info"; }
if [ -z "$(setting GOOS)" ]; then
	echo "no build settings in $bin, so no check for test hooks"; exit 1
fi
# Every hook is behind a build tag, and a release is built with none.
if [ -n "$(setting -tags)" ]; then
	echo "$bin was built with the tags $(setting -tags), so it may hold test hooks"; exit 1
fi
# A module out of a workspace has no version, and nothing says what was in it.
if grep -qE '^[[:space:]]*dep[[:space:]].*\(devel\)' <<<"$info"; then
	echo "$bin links a module from a workspace, not from a release"; exit 1
fi
linked=$(awk '$1 == "dep" || $1 == "=>" { print $1, $2 }' <<<"$info")
if [ -z "$linked" ]; then
	echo "no module lines in the build information of $bin"; exit 1
fi
off=$(awk '$1 == "=>" { print "replaced:", $2; next } { print $2 }' <<<"$linked" |
	grep -vxF -f <(grep -v '^#' scripts/release-modules.txt | grep .) || true)
if [ -n "$off" ]; then
	echo "modules off scripts/release-modules.txt in $bin:"; echo "$off"; exit 1
fi
unused=$(grep -v '^#' scripts/release-modules.txt | grep . | grep -vxF -f <(awk '{ print $2 }' <<<"$linked") || true)
if [ -n "$unused" ]; then
	echo "scripts/release-modules.txt has modules that $bin does not link:"; echo "$unused"; exit 1
fi

if [ -n "$stamp" ]; then
	want=$stamp
	if ! grep -aqF -- "$stamp" "$bin"; then
		echo "$bin does not hold the stamp $stamp"; exit 1
	fi
else
	rev=$(setting vcs.revision)
	if [ "$rev" != "$(git rev-parse HEAD)" ] || [ "$(setting vcs.modified)" != false ]; then
		echo "$bin was not built from the clean HEAD, so it would report another version or unknown"; exit 1
	fi
	want=${rev:0:7}
fi
# What the capture tools write names the roost that this is built with, not tyto.
code=$(awk '$1 == "dep" && $2 == "github.com/sineferro/roost" { print $3 }' <<<"$info")
if [ -z "$code" ] || [ "$code" = "(devel)" ]; then
	echo "$bin does not say which roost it is built with"; exit 1
fi
if [ "$(setting GOOS)/$(setting GOARCH)" = "$(go env GOHOSTOS)/$(go env GOHOSTARCH)" ]; then
	got=$("$bin" --version)
	got=${got%%$'\n'*} # what it is built with follows on lines of its own
	if [ "$got" != "$want" ]; then
		echo "$bin prints version $got, want $want"; exit 1
	fi
	# An identity map is a marked output that takes no BMC and no capture to make.
	made=$(mktemp -d)
	trap 'rm -rf "$made"' EXIT
	echo 'up 1' >"$made/metrics"
	if ! said=$("$bin" record sanitize --metrics "$made/metrics" --metrics-out "$made/out" --emit-map "$made/map" 2>&1); then
		echo "$bin made no marked output: $said"; exit 1
	fi
	if ! grep -qF -- "\"tool\":\"roost sanitize $code\"" "$made/map/UNSANITIZED"; then
		echo "$bin marks its output $(cat "$made/map/UNSANITIZED"), want version $code"; exit 1
	fi
fi
