// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"time"

	"github.com/sineferro/tyto/clock"
)

// HoldClock is a clock that reports each timer armed on it to Holds, without blocking: a run of many goes
// unread. Serve the stub on it, and its holds cannot be mistaken for the timers of the code under test on
// the same clock.
type HoldClock struct {
	clock.Clock
	Holds chan<- time.Duration
}

// NewTimer arms a timer of d on the clock and reports d.
func (c HoldClock) NewTimer(d time.Duration) clock.Timer {
	t := c.Clock.NewTimer(d)
	select {
	case c.Holds <- d:
	default:
	}
	return t
}
