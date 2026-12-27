#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Runs the owlet whose source is at DIR in a virtual machine of the tyto this script lies in, so that a change here that breaks
# owlet shows here. owlet reads the state port in the guest. The test is owlet's own, scripts/check-tyto.sh, and its header lists
# what it needs: curl, jq, and a QEMU, a kernel and a busybox, which QEMU, KERNEL and BUSYBOX name.
set -euo pipefail
if [ $# -ne 1 ]; then
	echo "usage: check-owlet.sh DIR" >&2
	exit 2
fi
tyto=$(cd "$(dirname "$0")/.." && pwd -P)
owlet=$(cd "$1" && pwd -P)
if [ "$(cd "$owlet" && GOWORK=off go list -m)" != github.com/sineferro/owlet ]; then
	echo "check-owlet.sh: $1 is not owlet's source" >&2
	exit 2
fi
if [ ! -x "$owlet/scripts/check-tyto.sh" ]; then
	echo "check-owlet.sh: this owlet has no check of its own to run" >&2
	exit 2
fi
exec "$owlet/scripts/check-tyto.sh" "$tyto"
