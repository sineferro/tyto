#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
#
# Refuses a live run while the host is saturated: an emulated controller's firmware keeps its own short timeouts, which
# a starved guest misses however the test waits, so a run on a busy host fails for the host's sake, not tyto's.
# TYTO_TEST_ANY_LOAD=1 runs anyway.
[ "${TYTO_TEST_ANY_LOAD:-}" = 1 ] && exit 0
cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null) || cpus=
if [ -r /proc/loadavg ]; then
	load=$(cut -d' ' -f1 /proc/loadavg)
else
	load=$(sysctl -n vm.loadavg 2>/dev/null | tr -d '{}' | awk '{print $1}')
fi
[ -n "$cpus" ] && [ -n "$load" ] || { echo "$1: the host's load cannot be read; TYTO_TEST_ANY_LOAD=1 runs anyway"; exit 2; }
if awk -v l="$load" -v c="$cpus" 'BEGIN { exit !(l > c) }'; then
	echo "$1: the host is saturated (load $load on $cpus CPUs); run again when it is quieter, or with TYTO_TEST_ANY_LOAD=1"
	exit 2
fi
