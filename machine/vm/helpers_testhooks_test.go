// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package vm

import (
	"runtime"

	"github.com/sineferro/tyto/internal/qemu"
)

// underReaper says whether a program of this test binary runs under a reaper: on Linux as the package that runs it chose, and
// always elsewhere.
var underReaper = runtime.GOOS != "linux" || qemu.Reaped()
