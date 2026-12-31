// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package qemu

import "os"

// reaped says whether a program runs under a reaper on Linux too, as on every other system: where TYTO_TEST_REAPER is 1.
var reaped = os.Getenv("TYTO_TEST_REAPER") == "1"

// Reaped says whether this test binary runs every program under a reaper on Linux too, for the tests of the packages that run
// one.
func Reaped() bool { return reaped }
