// SPDX-License-Identifier: BSD-3-Clause

package nodeclock

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/clocktest"
	"github.com/sineferro/roost/testing/testkit"
)

func nodeOn(t *testing.T) (*Scaled, *clock.Driven) {
	t.Helper()
	base := clock.NewDriven(clocktest.Epoch)
	return NewScaled(base), base
}

func wantNow(t *testing.T, n *Scaled, want time.Time) {
	t.Helper()
	if got := n.Now(); !got.Equal(want) {
		t.Fatalf("Now() = %v, want %v", got, want)
	}
}

func TestNode(t *testing.T) {
	t.Run("at scale 1 the node reads its base", func(t *testing.T) {
		n, base := nodeOn(t)
		if n.Scale() != 1 {
			t.Fatalf("Scale() = %v, want 1", n.Scale())
		}
		clocktest.Advance(t, base, 5*time.Second)
		wantNow(t, n, clocktest.Epoch.Add(5*time.Second))
	})
	t.Run("a scale runs node time that many times faster, from the moment it is set", func(t *testing.T) {
		n, base := nodeOn(t)
		clocktest.Advance(t, base, 2*time.Second)
		testkit.Must(t, n.SetScale(10))
		wantNow(t, n, clocktest.Epoch.Add(2*time.Second))
		clocktest.Advance(t, base, time.Second)
		wantNow(t, n, clocktest.Epoch.Add(12*time.Second))
		testkit.Must(t, n.SetScale(0.5))
		clocktest.Advance(t, base, 4*time.Second)
		wantNow(t, n, clocktest.Epoch.Add(14*time.Second))
		if n.Scale() != 0.5 {
			t.Errorf("Scale() = %v, want 0.5", n.Scale())
		}
	})
	t.Run("an advance steps node time and leaves the base alone", func(t *testing.T) {
		n, base := nodeOn(t)
		testkit.Must(t, n.Advance(90*time.Second))
		wantNow(t, n, clocktest.Epoch.Add(90*time.Second))
		if !base.Now().Equal(clocktest.Epoch) {
			t.Errorf("the base moved to %v", base.Now())
		}
		clocktest.Advance(t, base, time.Second)
		wantNow(t, n, clocktest.Epoch.Add(91*time.Second))
	})
	t.Run("a timer fires when node time reaches it, by an advance or by its scaled base", func(t *testing.T) {
		n, base := nodeOn(t)
		stepped := n.NewTimer(60 * time.Second)
		testkit.Must(t, n.Advance(59*time.Second))
		if _, ok := clocktest.Fired(stepped.C()); ok {
			t.Fatal("a 60 s timer fired at 59 s")
		}
		testkit.Must(t, n.Advance(time.Second))
		if got, ok := clocktest.Fired(stepped.C()); !ok || !got.Equal(clocktest.Epoch.Add(60*time.Second)) {
			t.Fatalf("at 60 s by advance: fired %v at %v, want true at %v", ok, got, clocktest.Epoch.Add(60*time.Second))
		}
		testkit.Must(t, n.SetScale(10))
		scaled := n.NewTimer(60 * time.Second)
		clocktest.Advance(t, base, 5999*time.Millisecond)
		if _, ok := clocktest.Fired(scaled.C()); ok {
			t.Fatal("a 60 s timer at scale 10 fired after 5.999 base seconds")
		}
		clocktest.Advance(t, base, time.Millisecond)
		if _, ok := clocktest.Fired(scaled.C()); !ok {
			t.Fatal("a 60 s timer at scale 10 did not fire after 6 base seconds")
		}
	})
	t.Run("a scale change retimes a waiting timer by the node time it still has to run", func(t *testing.T) {
		n, base := nodeOn(t)
		c := n.NewTimer(60 * time.Second)
		clocktest.Advance(t, base, 30*time.Second)
		testkit.Must(t, n.SetScale(10))
		clocktest.Advance(t, base, 2999*time.Millisecond)
		if _, ok := clocktest.Fired(c.C()); ok {
			t.Fatal("fired with 0.01 node seconds still to run")
		}
		clocktest.Advance(t, base, time.Millisecond)
		if _, ok := clocktest.Fired(c.C()); !ok {
			t.Fatal("did not fire when the remaining 30 node seconds ran at scale 10")
		}
	})
	t.Run("at scale 0 node time stands, an advance still steps it, and a timer waits for either", func(t *testing.T) {
		n, base := nodeOn(t)
		before := n.NewTimer(10 * time.Second)
		clocktest.Advance(t, base, 4*time.Second)
		testkit.Must(t, n.SetScale(0))
		during, stopped := n.NewTimer(20*time.Second), n.NewTimer(time.Second)
		clocktest.Advance(t, base, time.Hour)
		wantNow(t, n, clocktest.Epoch.Add(4*time.Second))
		if _, ok := clocktest.Fired(before.C()); ok {
			t.Fatal("a timer armed before the pause fired in it")
		}
		if !stopped.Stop() {
			t.Error("a timer armed in the pause could not be stopped")
		}
		testkit.Must(t, n.Advance(6*time.Second))
		wantNow(t, n, clocktest.Epoch.Add(10*time.Second))
		if got, ok := clocktest.Fired(before.C()); !ok || !got.Equal(clocktest.Epoch.Add(10*time.Second)) {
			t.Fatalf("an advance to the timer's due time in the pause: fired %v at %v", ok, got)
		}
		testkit.Must(t, n.SetScale(2))
		clocktest.Advance(t, base, 6999*time.Millisecond)
		if _, ok := clocktest.Fired(during.C()); ok {
			t.Fatal("a timer armed in the pause fired with 2 node milliseconds to run")
		}
		clocktest.Advance(t, base, time.Millisecond)
		if _, ok := clocktest.Fired(during.C()); !ok {
			t.Fatal("a timer armed in the pause did not fire once its time had run")
		}
		if _, ok := clocktest.Fired(stopped.C()); ok {
			t.Error("the stopped timer fired")
		}
	})
	t.Run("a negative zero scale stands the clock as 0 does and reads 0", func(t *testing.T) {
		base := &armCount{Driven: clock.NewDriven(clocktest.Epoch)}
		n := NewScaled(base)
		n.NewTimer(time.Second)
		testkit.Must(t, n.SetScale(math.Copysign(0, -1)))
		if s := n.Scale(); s != 0 || math.Signbit(s) {
			t.Errorf("Scale() = %v, want 0", s)
		}
		armed := base.armed
		base.Advance(time.Microsecond)
		if base.armed != armed {
			t.Errorf("the standing clock armed %d base timers in a base microsecond, want none", base.armed-armed)
		}
	})
	t.Run("an AfterFunc runs once, inside the advance that reaches it, unless stopped", func(t *testing.T) {
		n, _ := nodeOn(t)
		var ran, stoppedRan int
		n.AfterFunc(10*time.Second, func() { ran++ })
		stop := n.AfterFunc(10*time.Second, func() { stoppedRan++ })
		if !stop.Stop() {
			t.Fatal("Stop of a waiting AfterFunc = false")
		}
		for range 3 {
			testkit.Must(t, n.Advance(10*time.Second))
		}
		if ran != 1 || stoppedRan != 0 {
			t.Errorf("the AfterFunc ran %d times and the stopped one %d, want once and never", ran, stoppedRan)
		}
	})
	due, _ := nodeOn(t)
	clocktest.DueNow(t, due)
	clocktest.ArmsAt(t, func() (clock.Clock, func(time.Duration)) {
		n, _ := nodeOn(t)
		return n, func(d time.Duration) { testkit.Must(t, n.Advance(d)) }
	})
	t.Run("an advance of the base made as a timer is armed does not put it off", func(t *testing.T) {
		base := &steppedAsArmed{Driven: clock.NewDriven(clocktest.Epoch)}
		n := NewScaled(base)
		base.step = time.Second
		tm := n.NewTimer(3 * time.Second)
		base.Advance(2 * time.Second)
		if _, ok := clocktest.Fired(tm.C()); !ok {
			t.Error("3s of base time after a 3s timer was armed, it has not fired")
		}
	})
	t.Run("an advance of the base between its reading of the time and the arming does not put a timer off",
		func(t *testing.T) {
			base := &steppedAfterRead{Driven: clock.NewDriven(clocktest.Epoch)}
			n := NewScaled(base)
			base.next(3 * time.Second)
			tm := n.NewTimer(3 * time.Second)
			clocktest.Within(t, "the timer the base reached as it was armed", func() { <-tm.C() })
		})
	t.Run("an advance stops at each due time on its way", func(t *testing.T) {
		clocktest.Steps(t, func() (clock.Clock, func(time.Duration)) {
			n, _ := nodeOn(t)
			return n, func(d time.Duration) { testkit.Must(t, n.Advance(d)) }
		})
	})
	t.Run("a timer the base clock brings due while an advance steps fires in that advance", func(t *testing.T) {
		n, base := nodeOn(t)
		n.AfterFunc(time.Second, func() { base.Advance(4 * time.Second) })
		at := n.NewTimer(5 * time.Second)
		testkit.Must(t, n.Advance(2*time.Second))
		if v, ok := clocktest.Fired(at.C()); !ok || !v.Equal(clocktest.Epoch.Add(5*time.Second)) {
			t.Errorf("the timer due at 5s, which the base reached in the advance: fired %v carrying %v", ok,
				v.Sub(clocktest.Epoch))
		}
	})
	t.Run("timers due together fire in the order they were armed", func(t *testing.T) {
		n, _ := nodeOn(t)
		var ran, want []int
		for i := range 16 {
			want = append(want, i)
			n.AfterFunc(time.Second, func() { ran = append(ran, i) })
		}
		testkit.Must(t, n.Advance(time.Second))
		if !slices.Equal(ran, want) {
			t.Errorf("ran %v, want them in the order armed", ran)
		}
	})
	t.Run("a scale or advance that is not a forward finite step is refused and changes nothing", func(t *testing.T) {
		n, base := nodeOn(t)
		testkit.Must(t, n.SetScale(4))
		for _, s := range []float64{-1, math.NaN(), math.Inf(1), minScale * 0.9, maxScale * 1.1} {
			if err := n.SetScale(s); err == nil {
				t.Errorf("SetScale(%v) succeeded", s)
			}
		}
		for _, d := range []time.Duration{0, -time.Nanosecond, math.MinInt64} {
			if err := n.Advance(d); err == nil {
				t.Errorf("Advance(%v) succeeded", d)
			}
		}
		clocktest.Advance(t, base, time.Second)
		wantNow(t, n, clocktest.Epoch.Add(4*time.Second))
		if n.Scale() != 4 {
			t.Errorf("Scale() = %v after refusals, want 4", n.Scale())
		}
	})
	t.Run("advances that would overflow never move the clock backwards", func(t *testing.T) {
		n, _ := nodeOn(t)
		before := n.Now()
		for range 4 {
			_ = n.Advance(math.MaxInt64)
			if now := n.Now(); now.Before(before) {
				t.Fatalf("Now() went from %v to %v", before, now)
			}
			before = n.Now()
		}
	})
	t.Run("the scale's bounds are accepted", func(t *testing.T) {
		n, _ := nodeOn(t)
		for _, s := range []float64{minScale, maxScale, 1} {
			if err := n.SetScale(s); err != nil || n.Scale() != s {
				t.Errorf("SetScale(%v) = %v, Scale() %v", s, err, n.Scale())
			}
		}
	})
	t.Run("a timer far beyond what the base can wait does not fire early", func(t *testing.T) {
		n, base := nodeOn(t)
		testkit.Must(t, n.SetScale(minScale))
		long := n.NewTimer(math.MaxInt64)
		clocktest.Advance(t, base, 1000*time.Hour)
		if _, ok := clocktest.Fired(long.C()); ok {
			t.Error("a timer due in 292 years fired after 1000 base hours at the slowest scale")
		}
	})
	t.Run("After, Stop and the value a timer carries follow node time", func(t *testing.T) {
		n, base := nodeOn(t)
		testkit.Must(t, n.SetScale(3))
		after := n.After(10 * time.Second)
		stopped := n.NewTimer(10 * time.Second)
		if !stopped.Stop() || stopped.Stop() {
			t.Fatal("Stop of a waiting timer is not true once, then false")
		}
		clocktest.Advance(t, base, 3333333333*time.Nanosecond)
		if _, ok := clocktest.Fired(after); ok {
			t.Fatal("a 10 s After at scale 3 fired 1 ns early in base time")
		}
		clocktest.Advance(t, base, time.Nanosecond)
		got, ok := clocktest.Fired(after)
		if !ok || !got.Equal(clocktest.Epoch.Add(10*time.Second)) {
			t.Fatalf("After(10s) at scale 3: fired %v carrying %v, want %v", ok, got, clocktest.Epoch.Add(10*time.Second))
		}
		if _, ok := clocktest.Fired(stopped.C()); ok {
			t.Error("a stopped timer fired")
		}
	})
	t.Run("a timer armed at another scale fires on an advance at its node due time", func(t *testing.T) {
		n, _ := nodeOn(t)
		testkit.Must(t, n.SetScale(10))
		c := n.NewTimer(60 * time.Second)
		testkit.Must(t, n.Advance(59*time.Second))
		if _, ok := clocktest.Fired(c.C()); ok {
			t.Fatal("fired at 59 node seconds")
		}
		testkit.Must(t, n.Advance(2*time.Second))
		if got, ok := clocktest.Fired(c.C()); !ok || !got.Equal(clocktest.Epoch.Add(60*time.Second)) {
			t.Fatalf("after 61 node seconds: fired %v carrying %v, want its due time %v", ok, got,
				clocktest.Epoch.Add(60*time.Second))
		}
	})
	t.Run("a node clock over a shifted one has its timers fall due as the base runs", func(t *testing.T) {
		base := clock.NewDriven(clocktest.Epoch)
		node := NewScaled(clocktest.Shifted(base, 1000*time.Hour))
		timer := node.NewTimer(time.Second)
		clocktest.Advance(t, base, time.Second)
		if _, ok := clocktest.Fired(timer.C()); !ok {
			t.Error("a node timer of a second was not due a second on")
		}
	})
	t.Run("the clock is safe to read while it is driven", func(t *testing.T) {
		n, base := nodeOn(t)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 200 {
					_ = n.Now()
					_ = n.Scale()
					n.NewTimer(time.Second).Stop()
				}
			})
		}
		for i := range 200 {
			_ = n.SetScale(float64(1 + i%3))
			_ = n.Advance(time.Millisecond)
			base.Advance(time.Millisecond)
		}
		wg.Wait()
		if !n.Now().After(clocktest.Epoch) {
			t.Error("the node clock did not move")
		}
	})
}

func TestNodeYearBound(t *testing.T) {
	last := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	const step = 200 * 365 * 24 * time.Hour
	n, _ := nodeOn(t)
	for n.Now().Add(step).Before(last) {
		if err := n.Advance(step); err != nil {
			t.Fatalf("Advance(%v) at %v = %v", step, n.Now(), err)
		}
	}
	if err := n.Advance(last.Sub(n.Now())); err != nil {
		t.Fatalf("Advance to %v = %v", last, err)
	}
	wantNow(t, n, last)
	if err := n.Advance(time.Nanosecond); err == nil {
		t.Errorf("Advance(1ns) took node time past 9999, to %v", n.Now())
	}
	wantNow(t, n, last)
}

type armCount struct {
	*clock.Driven
	armed int
}

func (a *armCount) AfterFunc(d time.Duration, f func()) clock.Timer {
	a.armed++
	return a.Driven.AfterFunc(d, f)
}

func (a *armCount) AfterFuncAt(at time.Time, f func()) clock.Timer {
	a.armed++
	return a.Driven.AfterFuncAt(at, f)
}

// steppedAsArmed is a driven clock advanced by step just before the next timer is armed on it.
type steppedAsArmed struct {
	*clock.Driven
	step time.Duration
}

func (c *steppedAsArmed) stepped() {
	d := c.step
	c.step = 0
	c.Advance(d)
}

func (c *steppedAsArmed) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.stepped()
	return c.Driven.AfterFunc(d, f)
}

func (c *steppedAsArmed) AfterFuncAt(at time.Time, f func()) clock.Timer {
	c.stepped()
	return c.Driven.AfterFuncAt(at, f)
}

// steppedAfterRead is a driven clock that next has advance by step at the first use of it after its time is read.
type steppedAfterRead struct {
	*clock.Driven
	step time.Duration
	read bool
}

func (c *steppedAfterRead) next(d time.Duration) { c.step, c.read = d, false }

func (c *steppedAfterRead) stepped() {
	if c.read && c.step > 0 {
		d := c.step
		c.step = 0
		c.Advance(d)
	}
}

func (c *steppedAfterRead) Now() time.Time {
	c.stepped()
	c.read = true
	return c.Driven.Now()
}

func (c *steppedAfterRead) AfterFuncAt(at time.Time, f func()) clock.Timer {
	c.stepped()
	return c.Driven.AfterFuncAt(at, f)
}
