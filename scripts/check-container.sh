#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# Checks that an image runs, offline and as any user: it prints a version that starts with VERSION, and serves a node of the
# test roost whose host is a virtual machine of the image's QEMU, which the node runs once before it listens.
# ENGINE=nerdctl replaces docker.
set -euo pipefail
if [ $# -ne 2 ]; then
	echo "usage: check-container.sh IMAGE VERSION" >&2
	exit 2
fi
image=$1 want=$2 engine=${ENGINE:-docker}
roost=$(cd "$(dirname "$0")/../testing/roost" && pwd -P)
got=$("$engine" run --rm --network none "$image" --version)
if [[ $got != "$want"* ]]; then
	echo "$image prints version ${got%%$'\n'*}, want $want"; exit 1
fi
"$engine" run --rm --network none --user 65534:65534 -v "$roost:/roost:ro" --entrypoint sh "$image" -euc '
	cd "$(mktemp -d)"
	umask 077
	echo admin:example-password-1:Administrator >accounts
	printf "%s\n" "qemu: /opt/qemu/bin/qemu-system-x86_64" "directory: vms" >vm.yaml
	mkfifo said
	tyto serve --roost /roost --platform boot --accounts accounts --vm vm.yaml >said 2>log &
	exec 3<said
	if ! read -r name address <&3 || [ "$name" != redfish ]; then cat log; exit 1; fi
	kill -INT $!
	wait $! || { echo "tyto serve exited $?"; cat log; exit 1; }'
