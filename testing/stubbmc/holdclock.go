// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"time"

	"github.com/sineferro/tyto/clock"
)

// HoldClock is a clock that reports each NewTimer, NewTimerAt and AfterFuncAt armed on it to Holds, without
// blocking: a run of many goes unread. Serve the stub on it, and its holds cannot be mistaken for the timers of the
// code under test on the same clock.
type HoldClock struct {
	clock.Clock
	Holds chan<- time.Duration
}

// NewTimer arms a timer of d on the clock and reports d.
func (c HoldClock) NewTimer(d time.Duration) clock.Timer {
	t := c.Clock.NewTimer(d)
	c.report(d)
	return t
}

// NewTimerAt arms a timer at at on the clock and reports how far ahead that is.
func (c HoldClock) NewTimerAt(at time.Time) clock.Timer {
	d := at.Sub(c.Now())
	t := c.Clock.NewTimerAt(at)
	c.report(d)
	return t
}

// AfterFuncAt arms f at at on the clock and reports how far ahead that is.
func (c HoldClock) AfterFuncAt(at time.Time, f func()) clock.Timer {
	d := at.Sub(c.Now())
	t := c.Clock.AfterFuncAt(at, f)
	c.report(d)
	return t
}

func (c HoldClock) report(d time.Duration) {
	select {
	case c.Holds <- d:
	default:
	}
}
