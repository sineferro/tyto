// SPDX-License-Identifier: BSD-3-Clause

package clocktest

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
)

func TestShifted(t *testing.T) {
	const by = 1000 * time.Hour
	t.Run("Now reads the base's time, shifted", func(t *testing.T) {
		base := clock.NewDriven(Epoch)
		c := Shifted(base, by)
		Advance(t, base, time.Second)
		if got, want := c.Now(), Epoch.Add(by+time.Second); !got.Equal(want) {
			t.Errorf("Now() = %v, want %v", got, want)
		}
	})
	// Either sign: an instant passed on unshifted, or shifted the wrong way, is due too early under one and late under the other.
	for name, by := range map[string]time.Duration{"ahead": by, "behind": -by} {
		t.Run("a timer armed at an instant of the shifted reading falls due when it comes, "+name, func(t *testing.T) {
			base := clock.NewDriven(Epoch)
			c := Shifted(base, by)
			ran := false
			c.AfterFuncAt(c.Now().Add(time.Second), func() { ran = true })
			timer := c.NewTimerAt(c.Now().Add(time.Second))
			Advance(t, base, time.Second-1)
			if _, ok := Fired(timer.C()); ok || ran {
				t.Fatalf("armed a second on, fired %v and ran %v before it", ok, ran)
			}
			Advance(t, base, 1)
			if _, ok := Fired(timer.C()); !ok || !ran {
				t.Errorf("a second on, fired %v and ran %v, want both", ok, ran)
			}
		})
	}
	t.Run("a wait of a duration lasts that long on the base", func(t *testing.T) {
		base := clock.NewDriven(Epoch)
		c := Shifted(base, by)
		ran := false
		c.AfterFunc(time.Second, func() { ran = true })
		after, timer := c.After(time.Second), c.NewTimer(time.Second)
		Advance(t, base, time.Second-1)
		_, a := Fired(after)
		_, b := Fired(timer.C())
		if a || b || ran {
			t.Fatalf("armed for a second, fired %v %v and ran %v before it", a, b, ran)
		}
		Advance(t, base, 1)
		_, a = Fired(after)
		_, b = Fired(timer.C())
		if !a || !b || !ran {
			t.Errorf("a second on, fired %v %v and ran %v, want all", a, b, ran)
		}
	})
}
