// SPDX-License-Identifier: BSD-3-Clause

// Package stepclock is a driven clock that is advanced as a timer is armed on it, for tests of code that reads the time
// and then arms: the advance lands between the two, as an operator's may. The advance runs on the arming goroutine,
// under whatever locks the code holds as it arms, so a test steps only where no timer already pending falls due within
// the step whose function would take one of them: that function would wait on the arming forever.
package stepclock

import (
	"sync/atomic"
	"time"

	"github.com/sineferro/roost/clock"
)

// Clock is a Driven that Next has advance just before the next arming of a timer, by any of its methods.
type Clock struct {
	*clock.Driven
	next atomic.Int64
}

var _ clock.Clock = (*Clock)(nil)

// New is a Clock that reads at.
func New(at time.Time) *Clock { return &Clock{Driven: clock.NewDriven(at)} }

// Next has the clock advance by d as the next timer is armed.
func (c *Clock) Next(d time.Duration) { c.next.Store(int64(d)) }

// Left is the advance still to be made: zero once a timer was armed.
func (c *Clock) Left() time.Duration { return time.Duration(c.next.Load()) }

func (c *Clock) step() {
	if d := c.next.Swap(0); d > 0 {
		c.Advance(time.Duration(d))
	}
}

// After is NewTimer(d).C().
func (c *Clock) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

// NewTimer advances, then arms on the Driven.
func (c *Clock) NewTimer(d time.Duration) clock.Timer {
	c.step()
	return c.Driven.NewTimer(d)
}

// AfterFunc advances, then arms on the Driven.
func (c *Clock) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.step()
	return c.Driven.AfterFunc(d, f)
}

// NewTimerAt advances, then arms on the Driven.
func (c *Clock) NewTimerAt(at time.Time) clock.Timer {
	c.step()
	return c.Driven.NewTimerAt(at)
}

// AfterFuncAt advances, then arms on the Driven.
func (c *Clock) AfterFuncAt(at time.Time, f func()) clock.Timer {
	c.step()
	return c.Driven.AfterFuncAt(at, f)
}
