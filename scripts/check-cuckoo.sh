#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Puts a card of the cuckoo whose source is at DIR into a slot of a virtual machine of the tyto this script lies in, so that a
# change here that breaks cuckoo shows here. The test is cuckoo's own, scripts/check-tyto.sh, and its header lists what it
# needs: curl, jq, and a QEMU, which QEMU names if it is not in the PATH.
set -euo pipefail
if [ $# -ne 1 ]; then
	echo "usage: check-cuckoo.sh DIR" >&2
	exit 2
fi
tyto=$(cd "$(dirname "$0")/.." && pwd -P)
cuckoo=$(cd "$1" && pwd -P)
if [ "$(cd "$cuckoo" && GOWORK=off go list -m)" != github.com/sineferro/cuckoo ]; then
	echo "check-cuckoo.sh: $1 is not cuckoo's source" >&2
	exit 2
fi
if [ ! -x "$cuckoo/scripts/check-tyto.sh" ]; then
	echo "check-cuckoo.sh: this cuckoo has no check of its own to run" >&2
	exit 2
fi
exec "$cuckoo/scripts/check-tyto.sh" "$tyto"
