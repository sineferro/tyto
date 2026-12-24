// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && !testhooks

package vm

// underReaper says whether a program of this test binary runs under a reaper: never in a release build on Linux.
const underReaper = false
