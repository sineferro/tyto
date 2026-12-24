// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestHoldClock(t *testing.T) {
	for name, arm := range map[string]func(c clock.Clock, d time.Duration) clock.Timer{
		"NewTimer":    func(c clock.Clock, d time.Duration) clock.Timer { return c.NewTimer(d) },
		"NewTimerAt":  func(c clock.Clock, d time.Duration) clock.Timer { return c.NewTimerAt(c.Now().Add(d)) },
		"AfterFuncAt": func(c clock.Clock, d time.Duration) clock.Timer { return c.AfterFuncAt(c.Now().Add(d), func() {}) },
	} {
		t.Run(name+" reports how long the timer it arms has to run", func(t *testing.T) {
			base := clock.NewDriven(time.Unix(0, 0))
			holds := make(chan time.Duration, 1)
			timer := arm(stubbmc.HoldClock{Clock: base, Holds: holds}, time.Second)
			if n := base.Waiters(); n != 1 {
				t.Fatalf("%d timers armed on the clock beneath, want 1", n)
			}
			select {
			case d := <-holds:
				if d != time.Second {
					t.Errorf("reported %v, want 1s", d)
				}
			default:
				t.Error("the timer was not reported")
			}
			if !timer.Stop() {
				t.Error("the timer returned is not the one armed")
			}
		})
		t.Run(name+" does not block where the report is not read", func(t *testing.T) {
			base := clock.NewDriven(time.Unix(0, 0))
			arm(stubbmc.HoldClock{Clock: base, Holds: make(chan time.Duration)}, time.Second)
		})
	}
}
