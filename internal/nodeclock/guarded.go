// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"time"

	"github.com/sineferro/roost/clock"
)

// Guarded is base with guard running each function a timer runs. guard is given a function to run once, and may take a
// panic in it, which would else end the process.
func Guarded(base clock.Clock, guard func(f func())) clock.Clock { return guarded{base, guard} }

type guarded struct {
	clock.Clock
	guard func(f func())
}

func (g guarded) AfterFunc(d time.Duration, f func()) clock.Timer {
	return g.Clock.AfterFunc(d, func() { g.guard(f) })
}

func (g guarded) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return g.Clock.AfterFuncAt(at, func() { g.guard(f) })
}
