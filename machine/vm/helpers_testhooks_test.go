// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && testhooks

package vm

import "github.com/sineferro/tyto/internal/qemu"

// underReaper says whether a program of this test binary runs under a reaper, as the package that runs it chose.
var underReaper = qemu.Reaped()
