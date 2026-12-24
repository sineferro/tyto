// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && testhooks

package qemu

import "os"

// reaped says whether a program is run under a reaper. A test binary runs every program under one, as every other system
// does, where TYTO_TEST_REAPER is 1.
var reaped = os.Getenv("TYTO_TEST_REAPER") == "1"

// Reaped says whether this test binary runs every program under a reaper, for the tests of the packages that run one.
func Reaped() bool { return reaped }
