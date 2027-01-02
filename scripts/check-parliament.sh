#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Runs the tests with real nodes of the parliament whose source is at DIR on the tyto this script lies in and its test roost,
# so that a change here that breaks parliament shows here. parliament starts tyto as a program, and reads its API and what it
# prints. The packages of tyto and of roost that it compiles against are those of the releases that its own go.mod names, so
# this holds the program at hand to the client of a release, by all that nodeapi/nodetest of that release says of a node. Most of
# these tests need Linux.
set -euo pipefail
shopt -s inherit_errexit
if [ $# -ne 1 ]; then
	echo "usage: check-parliament.sh DIR" >&2
	exit 2
fi
tyto=$(cd "$(dirname "$0")/.." && pwd -P)
[[ -z ${JSONDIR:-} ]] || { mkdir -p "$JSONDIR" && JSONDIR=$(cd "$JSONDIR" && pwd); }
# Where JSONDIR is set, the events of the tests go there too, as go test -json, for their times.
tests() {
  if [[ -z ${JSONDIR:-} ]]; then "${GO:-go}" test "$@"; return; fi
  "${GO:-go}" test -json "$@" | tee "$JSONDIR/parliament.json" | jq -j '.Output // empty'
}
cd "$1"
if [ "$(go list -m)" != github.com/sineferro/parliament ]; then
	echo "check-parliament.sh: $1 is not parliament's source" >&2
	exit 2
fi
packages=$(go list -f '{{.ImportPath}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
	awk '/ github\.com\/sineferro\/parliament\/internal\/realnode( |$)/ { print $1 }')
[ -n "$packages" ] || { echo "check-parliament.sh: no package of this parliament has tests with real nodes" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(cd "$tyto" && go build -o "$work/tyto" .)
export PARLIAMENT_TYTO=$work/tyto PARLIAMENT_ROOST=$tyto/testing/roost
# One package at a time, as its nodes have deadlines to meet.
# shellcheck disable=SC2086 # one word for each package
tests -count=1 -p 1 -timeout 10m -v $packages 2>&1 | tee "$work/said"
# What a test says that found no tyto to run.
if grep -F 'name no node to run' "$work/said"; then
	echo "check-parliament.sh: tests with real nodes were skipped" >&2
	exit 1
fi
