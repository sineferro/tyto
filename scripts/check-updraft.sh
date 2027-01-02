#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Runs the updraft whose source is at DIR with the tyto this script lies in, so that a change here that breaks a tyto in
# updraft's hall shows here. The test is tyto's own, TestStoryWithUpdraft: it builds both programs, serves the servers of the
# plant "gpu" of updraft's examples, and switches an outlet of their PDUs with snmpset of net-snmp, which it needs. tyto
# compiles against the updraft that its own go.mod names; the program and the example roost are those of DIR.
set -euo pipefail
if [ $# -ne 1 ]; then
	echo "usage: check-updraft.sh DIR" >&2
	exit 2
fi
tyto=$(cd "$(dirname "$0")/.." && pwd -P)
updraft=$(cd "$1" && pwd -P)
if [ "$(cd "$updraft" && GOWORK=off go list -m)" != github.com/sineferro/updraft ]; then
	echo "check-updraft.sh: $1 is not updraft's source" >&2
	exit 2
fi
[[ -z ${JSONDIR:-} ]] || { mkdir -p "$JSONDIR" && JSONDIR=$(cd "$JSONDIR" && pwd); }
cd "$tyto"
run=(-count=1 -run '^TestStoryWithUpdraft$' ./testing/clients)
if [[ -z ${JSONDIR:-} ]]; then
	TYTO_TEST_UPDRAFT=$updraft exec "${GO:-go}" test "${run[@]}"
fi
TYTO_TEST_UPDRAFT=$updraft "${GO:-go}" test -json "${run[@]}" | tee "$JSONDIR/updraft.json" | jq -j '.Output // empty'
