// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package vm

import "runtime"

// underReaper says whether a program of this test binary runs under a reaper: in a release build, on every system but
// Linux.
const underReaper = runtime.GOOS != "linux"
