// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import "github.com/sineferro/libhootl/qemu/qemutest"

// A recording and its reader are libhootl's; Differ compares two.
type (
	Recording = qemutest.Recording
	Step      = qemutest.Step
)

// ReadRecording reads a recording.
var ReadRecording = qemutest.ReadRecording

// MadeUp is a small recording of a guest that runs and turns itself off.
const MadeUp = qemutest.MadeUp
