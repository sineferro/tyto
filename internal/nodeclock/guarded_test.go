// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
)

// A guarded clock runs each function through its guard, once and when it is due, and is its base in all else.
func TestGuarded(t *testing.T) {
	base := clock.NewDriven(time.Unix(0, 0))
	guarded, ran := 0, 0
	c := Guarded(base, func(f func()) { guarded++; f() })
	c.AfterFunc(time.Minute, func() { ran++ })
	c.AfterFuncAt(time.Unix(120, 0), func() { ran++ })
	stopped := c.AfterFunc(time.Minute, func() { ran++ })
	if !stopped.Stop() {
		t.Error("a timer of the guarded clock did not stop")
	}
	for i, at := range []int64{60, 120} {
		if base.Advance(time.Minute); guarded != i+1 || ran != i+1 || !c.Now().Equal(time.Unix(at, 0)) {
			t.Errorf("at %v the guard ran %d and the functions %d, want %d each at %d", c.Now(), guarded, ran, i+1, at)
		}
	}
}
