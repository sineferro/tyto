// SPDX-License-Identifier: BSD-3-Clause

package life_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/view/life"
)

var epoch = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

const restart = 45 * time.Second

func dur(d time.Duration) *time.Duration { return &d }

func requests(n int, within time.Duration, state string, end *time.Duration) platform.SurfaceTrigger {
	return platform.SurfaceTrigger{When: &platform.SurfaceWhen{Requests: &n, Within: &within}, State: state, For: end}
}

func connections(n int, state string, end *time.Duration) platform.SurfaceTrigger {
	return platform.SurfaceTrigger{When: &platform.SurfaceWhen{Connections: &n}, State: state, For: end}
}

// surface is a surface with the triggers, on a driven clock at epoch; its copy is the number of copies taken so far.
// met is the state a request of the process up now meets.
func met(s *life.Surface) life.State { return s.Request(s.Status().Restarts).State }

func surface(triggers ...platform.SurfaceTrigger) (*life.Surface, *clock.Driven, *int) {
	clk := clock.NewDriven(epoch)
	taken := new(int)
	s := life.New(clk, platform.Surface{Restart: restart, Triggers: triggers}, func() any { *taken++; return *taken }, nil)
	return s, clk, taken
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// wantStatus fails unless s reads want, its restarts and losses aside: TestRestarts and TestLosses pin those.
func wantStatus(t *testing.T, s *life.Surface, want life.Status) {
	t.Helper()
	got := s.Status()
	got.Restarts, got.Lost = 0, 0
	if got != want {
		t.Errorf("status %+v, want %+v", got, want)
	}
}

func TestStatesEnd(t *testing.T) {
	t.Run("T-MODEL-422", func(t *testing.T) {
		t.Run("a surface starts up, with nothing to end it", func(t *testing.T) {
			s, _, _ := surface()
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch})
		})
		t.Run("restarting ends by itself after the restart, to the instant", func(t *testing.T) {
			s, clk, _ := surface()
			ch := s.Changed()
			if err := s.Set(life.Restarting, 0); err != nil {
				t.Fatal(err)
			}
			if !closed(ch) {
				t.Error("a set did not signal a change")
			}
			act := life.Cause{By: life.ByAct}
			wantStatus(t, s, life.Status{State: life.Restarting, Since: epoch, Until: epoch.Add(restart), Cause: act})
			ch = s.Changed()
			clk.Advance(restart - 1)
			wantStatus(t, s, life.Status{State: life.Restarting, Since: epoch, Until: epoch.Add(restart), Cause: act})
			if closed(ch) {
				t.Error("a change was signalled before the restart ended")
			}
			clk.Advance(1)
			if !closed(ch) {
				t.Error("the timer did not signal the end of the restart")
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(restart)})
			if n := clk.Waiters(); n != 0 {
				t.Errorf("%d timers pending after the chain ended", n)
			}
		})
		t.Run("a crash with no end holds until an act, however long", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Crashed, 0); err != nil {
				t.Fatal(err)
			}
			clk.Advance(1000 * time.Hour)
			wantStatus(t, s, life.Status{State: life.Crashed, Since: epoch, Cause: life.Cause{By: life.ByAct}})
			if n := clk.Waiters(); n != 0 {
				t.Errorf("%d timers pending for a state with no end", n)
			}
			if err := s.Set(life.Up, 0); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(1000 * time.Hour)})
		})
		t.Run("a crash with an end restarts, then comes up", func(t *testing.T) {
			for _, state := range []life.State{life.Stuck, life.Crashed} {
				s, clk, _ := surface()
				if err := s.Set(state, 2*time.Minute); err != nil {
					t.Fatal(err)
				}
				act := life.Cause{By: life.ByAct}
				wantStatus(t, s, life.Status{State: state, Since: epoch, Until: epoch.Add(2 * time.Minute), Cause: act})
				clk.Advance(2 * time.Minute)
				wantStatus(t, s, life.Status{State: life.Restarting, Since: epoch.Add(2 * time.Minute),
					Until: epoch.Add(2*time.Minute + restart), Cause: act})
				clk.Advance(restart)
				wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(2*time.Minute + restart)})
			}
		})
		t.Run("one advance across the end and the restart lands up, with each instant exact", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Stuck, 2*time.Minute); err != nil {
				t.Fatal(err)
			}
			ch := s.Changed()
			clk.Advance(time.Hour)
			if !closed(ch) {
				t.Error("no change signalled")
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(2*time.Minute + restart)})
		})
		t.Run("a stale surface catches up to up at its end", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Stale, time.Minute); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Minute)
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(time.Minute)})
		})
		t.Run("a reset ends any state at once and stops its timers", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Stuck, time.Minute); err != nil {
				t.Fatal(err)
			}
			clk.Advance(10 * time.Second)
			ch := s.Changed()
			s.Reset()
			if !closed(ch) {
				t.Error("a reset did not signal")
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(10 * time.Second)})
			if n := clk.Waiters(); n != 0 {
				t.Errorf("%d timers pending after a reset", n)
			}
			ch = s.Changed()
			s.Reset()
			if closed(ch) {
				t.Error("a reset of an up surface signalled a change")
			}
		})
		t.Run("up ends a state at once, with no restart", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Crashed, time.Minute); err != nil {
				t.Fatal(err)
			}
			clk.Advance(5 * time.Second)
			if err := s.Set(life.Up, 0); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(5 * time.Second)})
			clk.Advance(time.Hour)
			if s.Status().State != life.Up || clk.Waiters() != 0 {
				t.Errorf("a stopped chain went on: %+v, %d timers", s.Status(), clk.Waiters())
			}
		})
		t.Run("a state set on the same state replaces it and restarts its end", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Stuck, time.Minute); err != nil {
				t.Fatal(err)
			}
			clk.Advance(50 * time.Second)
			if err := s.Set(life.Stuck, time.Minute); err != nil {
				t.Fatal(err)
			}
			clk.Advance(20 * time.Second)
			wantStatus(t, s, life.Status{State: life.Stuck, Since: epoch.Add(50 * time.Second),
				Until: epoch.Add(110 * time.Second), Cause: life.Cause{By: life.ByAct}})
			if clk.Waiters() != 2 {
				t.Errorf("%d timers pending, want the new chain's 2", clk.Waiters())
			}
		})
		t.Run("a state set over another replaces it", func(t *testing.T) {
			s, clk, _ := surface()
			if err := s.Set(life.Stuck, 0); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if err := s.Set(life.Crashed, 0); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, s, life.Status{State: life.Crashed, Since: epoch.Add(time.Second), Cause: life.Cause{By: life.ByAct}})
		})
		t.Run("an end that ends nothing or is out of bounds is refused, and changes nothing", func(t *testing.T) {
			s, _, _ := surface()
			for _, c := range []struct {
				state life.State
				end   time.Duration
			}{{life.Up, time.Second}, {life.Restarting, time.Second}, {life.Stuck, -time.Second}, {life.Stuck, -1},
				{life.Stale, platform.MaxSurfaceFor + 1}, {"dead", 0}} {
				if err := s.Set(c.state, c.end); !errors.Is(err, life.ErrSet) {
					t.Errorf("Set(%q, %v) = %v, want ErrSet", c.state, c.end, err)
				}
			}
			wantStatus(t, s, life.Status{State: life.Up, Since: epoch})
			if err := s.Set(life.Stale, platform.MaxSurfaceFor); err != nil {
				t.Errorf("an end of a day: %v", err)
			}
		})
	})
}

func TestChangedSignals(t *testing.T) {
	t.Run("a state set on the same state signals, since its end moved", func(t *testing.T) {
		s, _, _ := surface()
		s.Set(life.Stale, time.Minute)
		ch := s.Changed()
		s.Set(life.Stale, time.Minute)
		if !closed(ch) {
			t.Error("no signal")
		}
	})
	t.Run("the end of a stale state signals through its timer", func(t *testing.T) {
		s, clk, _ := surface()
		s.Set(life.Stale, time.Minute)
		ch := s.Changed()
		clk.Advance(time.Minute)
		if !closed(ch) {
			t.Error("no signal")
		}
	})
	t.Run("up set on an up surface changes nothing", func(t *testing.T) {
		s, clk, _ := surface()
		clk.Advance(time.Second)
		ch := s.Changed()
		s.Set(life.Up, 0)
		if closed(ch) {
			t.Error("a signal")
		}
		wantStatus(t, s, life.Status{State: life.Up, Since: epoch})
	})
}

func TestTriggerToRestarting(t *testing.T) {
	s, clk, _ := surface(connections(1, "restarting", nil))
	s.Connected(2)
	wantStatus(t, s, life.Status{State: life.Restarting, Since: epoch, Until: epoch.Add(restart),
		Cause: life.Cause{By: life.ByTrigger}})
	clk.Advance(restart)
	wantStatus(t, s, life.Status{State: life.Up, Since: epoch.Add(restart)})
}

func TestTriggerOnRequests(t *testing.T) {
	t.Run("T-MODEL-427", func(t *testing.T) {
		t.Run("more than 200 in 10s fires on the 201st, not the 200th", func(t *testing.T) {
			s, _, _ := surface(requests(200, 10*time.Second, "stuck", nil))
			for i := range 200 {
				if got := met(s); got != life.Up {
					t.Fatalf("request %d met %q", i+1, got)
				}
			}
			ch := s.Changed()
			if got := met(s); got != life.Stuck {
				t.Fatalf("request 201 met %q, want stuck", got)
			}
			if !closed(ch) {
				t.Error("the firing did not signal")
			}
			wantStatus(t, s, life.Status{State: life.Stuck, Since: epoch, Cause: life.Cause{By: life.ByTrigger}})
		})
		t.Run("requests outside the window do not count", func(t *testing.T) {
			s, clk, _ := surface(requests(3, 10*time.Second, "stuck", nil))
			for range 3 {
				met(s)
			}
			clk.Advance(10 * time.Second)
			if got := met(s); got != life.Up {
				t.Errorf("the 4th request, the first 3 a full window old, met %q", got)
			}
		})
		t.Run("a request just inside the window counts", func(t *testing.T) {
			s, clk, _ := surface(requests(3, 10*time.Second, "stuck", nil))
			for range 3 {
				met(s)
			}
			clk.Advance(10*time.Second - 1)
			if got := met(s); got != life.Stuck {
				t.Errorf("the 4th request, the first 3 a nanosecond short of a window old, met %q", got)
			}
		})
		t.Run("the window slides: a steady rate under the limit never fires", func(t *testing.T) {
			s, clk, _ := surface(requests(3, 10*time.Second, "stuck", nil))
			for i := range 100 {
				if got := met(s); got != life.Up {
					t.Fatalf("request %d met %q", i+1, got)
				}
				clk.Advance(4 * time.Second)
			}
		})
		t.Run("a request count at its bound fires on the next", func(t *testing.T) {
			s, _, _ := surface(requests(65536, time.Hour, "crashed", nil))
			for range 65536 {
				met(s)
			}
			if s.Status().State != life.Up {
				t.Fatal("fired at the bound")
			}
			if got := met(s); got != life.Crashed {
				t.Errorf("request 65537 met %q", got)
			}
		})
		t.Run("a request that fires meets the state, which holds its end and its restart", func(t *testing.T) {
			s, clk, _ := surface(requests(1, time.Second, "stuck", dur(2*time.Minute)))
			met(s)
			met(s)
			trig := life.Cause{By: life.ByTrigger}
			wantStatus(t, s, life.Status{State: life.Stuck, Since: epoch, Until: epoch.Add(2 * time.Minute), Cause: trig})
			clk.Advance(2 * time.Minute)
			wantStatus(t, s, life.Status{State: life.Restarting, Since: epoch.Add(2 * time.Minute),
				Until: epoch.Add(2*time.Minute + restart), Cause: trig})
		})
		t.Run("requests met while not up do not count, and the count is afresh when it is up again", func(t *testing.T) {
			s, clk, _ := surface(requests(3, time.Hour, "stuck", dur(time.Minute)))
			for range 4 {
				met(s)
			}
			for range 10 {
				if got := met(s); got != life.Stuck {
					t.Fatalf("a request met %q while stuck", got)
				}
			}
			clk.Advance(time.Minute + restart)
			for i := range 3 {
				if got := met(s); got != life.Up {
					t.Fatalf("request %d after coming up met %q: the old count was kept", i+1, got)
				}
			}
			if got := met(s); got != life.Stuck {
				t.Errorf("the 4th request after coming up met %q", got)
			}
		})
		t.Run("a request of a process that died since counts toward no trigger, though the surface is up", func(t *testing.T) {
			s, _, _ := surface(requests(1, time.Hour, "stuck", nil))
			was := s.Status().Restarts
			if err := s.Set(life.Crashed, 0); err != nil {
				t.Fatal(err)
			}
			s.Reset()
			for range 3 {
				if got := s.Request(was); got.State != life.Up || got.Restarts != was+1 {
					t.Fatalf("a request of the process that died met %+v, want the surface up after one restart", got)
				}
			}
			if got := met(s); got != life.Up {
				t.Fatalf("the first request of the process up met %q: the requests of the one that died were counted", got)
			}
			if got := met(s); got != life.Stuck {
				t.Errorf("the second request of the process up met %q, want stuck", got)
			}
		})
		t.Run("a reset counts afresh", func(t *testing.T) {
			s, _, _ := surface(requests(2, time.Hour, "stuck", nil))
			met(s)
			met(s)
			s.Reset()
			if got := met(s); got != life.Up {
				t.Errorf("the first request after a reset met %q", got)
			}
		})
		t.Run("the first trigger in order that fires wins", func(t *testing.T) {
			s, _, _ := surface(requests(2, time.Hour, "stale", nil), requests(2, time.Hour, "crashed", nil),
				requests(1, time.Hour, "stuck", nil))
			met(s)
			if got := met(s); got != life.Stuck {
				t.Fatalf("the second request met %q, want the only trigger past its count", got)
			}
			s, _, _ = surface(requests(2, time.Hour, "stale", nil), requests(2, time.Hour, "crashed", nil))
			met(s)
			met(s)
			if got := met(s); got != life.Stale || s.Status().Cause != (life.Cause{By: life.ByTrigger, Trigger: 0}) {
				t.Errorf("both fired and %q won with %+v", got, s.Status().Cause)
			}
		})
		t.Run("the cause names the trigger", func(t *testing.T) {
			s, _, _ := surface(requests(9, time.Hour, "stale", nil), requests(1, time.Hour, "crashed", nil))
			met(s)
			met(s)
			if c := s.Status().Cause; c != (life.Cause{By: life.ByTrigger, Trigger: 1}) {
				t.Errorf("cause %+v, want trigger 1", c)
			}
		})
		t.Run("a surface with no request trigger never fires on requests", func(t *testing.T) {
			s, _, _ := surface(connections(1, "stuck", nil))
			for range 100 {
				if met(s) != life.Up {
					t.Fatal("fired")
				}
			}
		})
	})
}

func TestTriggerOnConnections(t *testing.T) {
	t.Run("more than N open fires, N does not", func(t *testing.T) {
		s, _, _ := surface(connections(64, "stuck", nil))
		if got := s.Connected(64); got != life.Up {
			t.Fatalf("64 open met %q", got)
		}
		if got := s.Connected(65); got != life.Stuck {
			t.Fatalf("65 open met %q", got)
		}
		wantStatus(t, s, life.Status{State: life.Stuck, Since: epoch, Cause: life.Cause{By: life.ByTrigger}})
	})
	t.Run("a surface that holds sessions counts those", func(t *testing.T) {
		n := 2
		s, _, _ := surface(platform.SurfaceTrigger{When: &platform.SurfaceWhen{Sessions: &n}, State: "stale"})
		if at, past := s.Connected(2), s.Connected(3); at != life.Up || past != life.Stale {
			t.Errorf("2 open met %q and 3 %q, want up and stale", at, past)
		}
	})
	t.Run("it fires again only after the surface is up", func(t *testing.T) {
		s, clk, _ := surface(connections(2, "crashed", dur(time.Minute)))
		s.Connected(3)
		if got := s.Connected(9); got != life.Crashed {
			t.Fatalf("met %q while crashed", got)
		}
		clk.Advance(10 * time.Second)
		s.Connected(9)
		since := s.Status().Since
		if !since.Equal(epoch) {
			t.Errorf("a connection met while crashed moved since to %v", since)
		}
		clk.Advance(time.Minute + restart - 10*time.Second)
		if got := s.Connected(2); got != life.Up {
			t.Errorf("2 open met %q", got)
		}
		if got := s.Connected(3); got != life.Crashed {
			t.Errorf("3 open met %q once up", got)
		}
	})
	t.Run("a request count and a connection count are separate triggers", func(t *testing.T) {
		s, _, _ := surface(requests(1, time.Hour, "stale", nil), connections(5, "stuck", nil))
		if got := s.Connected(6); got != life.Stuck {
			t.Errorf("met %q", got)
		}
		if c := s.Status().Cause; c.Trigger != 1 {
			t.Errorf("cause %+v, want trigger 1", c)
		}
	})
}

func TestCopy(t *testing.T) {
	t.Run("a stale surface holds the copy taken as it went stale, once", func(t *testing.T) {
		s, _, taken := surface()
		if _, ok := s.Copy(); ok {
			t.Fatal("an up surface holds a copy")
		}
		if err := s.Set(life.Stale, 0); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if c, ok := s.Copy(); !ok || c != 1 {
				t.Fatalf("copy %v, %v; want the first taken", c, ok)
			}
		}
		if *taken != 1 {
			t.Errorf("%d copies taken", *taken)
		}
	})
	t.Run("a copy is taken at the trigger, not before", func(t *testing.T) {
		s, _, taken := surface(requests(1, time.Hour, "stale", nil))
		met(s)
		if *taken != 0 {
			t.Fatalf("%d copies taken before the trigger fired", *taken)
		}
		met(s)
		if c, ok := s.Copy(); !ok || c != 1 || *taken != 1 {
			t.Errorf("copy %v, %v after %d taken", c, ok, *taken)
		}
	})
	t.Run("no copy is taken for another state", func(t *testing.T) {
		s, _, taken := surface()
		for _, st := range []life.State{life.Stuck, life.Crashed, life.Restarting} {
			if err := s.Set(st, 0); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.Copy(); ok || *taken != 0 {
				t.Errorf("%s: a copy held (%v) or taken (%d)", st, ok, *taken)
			}
		}
	})
	t.Run("the copy goes when the state ends, and the next stale takes a new one", func(t *testing.T) {
		s, clk, _ := surface()
		if err := s.Set(life.Stale, time.Minute); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Minute)
		if _, ok := s.Copy(); ok {
			t.Error("the copy outlived the state")
		}
		if err := s.Set(life.Stale, 0); err != nil {
			t.Fatal(err)
		}
		if c, _ := s.Copy(); c != 2 {
			t.Errorf("copy %v, want a second one", c)
		}
	})
	t.Run("going to another state or a reset drops the copy", func(t *testing.T) {
		s, _, _ := surface()
		s.Set(life.Stale, 0)
		s.Set(life.Stuck, 0)
		if _, ok := s.Copy(); ok {
			t.Error("a stuck surface holds a copy")
		}
		s.Set(life.Stale, 0)
		s.Reset()
		if _, ok := s.Copy(); ok {
			t.Error("a reset left the copy")
		}
	})
	t.Run("a copy that was not kept for the next stale is not shown as it", func(t *testing.T) {
		taken := 0
		s := life.New(clock.NewDriven(epoch), platform.Surface{Restart: restart}, func() any {
			if taken++; taken == 1 {
				return "first"
			}
			return nil
		}, nil)
		s.Set(life.Stale, 0)
		s.Set(life.Up, 0)
		s.Set(life.Stale, 0)
		if c, _ := s.Copy(); c != nil {
			t.Errorf("copy %v, want the second freeze's", c)
		}
	})
	t.Run("stale set on stale keeps the copy and restarts the end", func(t *testing.T) {
		s, clk, taken := surface()
		s.Set(life.Stale, time.Minute)
		clk.Advance(30 * time.Second)
		s.Set(life.Stale, time.Minute)
		if c, ok := s.Copy(); !ok || c != 1 || *taken != 1 {
			t.Errorf("copy %v, %v after %d taken", c, ok, *taken)
		}
		clk.Advance(59 * time.Second)
		if s.Status().State != life.Stale {
			t.Error("the end was not restarted")
		}
	})
	t.Run("a surface with nothing to copy is stale with a nil copy", func(t *testing.T) {
		s := life.New(clock.NewDriven(epoch), platform.Surface{Restart: restart}, nil, nil)
		s.Set(life.Stale, 0)
		if c, ok := s.Copy(); !ok || c != nil {
			t.Errorf("copy %v, %v", c, ok)
		}
	})
}

// A second surface is a life of its own: nothing that happens to one reaches the other.
func TestSurfacesApart(t *testing.T) {
	t.Run("T-MODEL-421", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		cfg := platform.Surface{Restart: restart, Triggers: []platform.SurfaceTrigger{requests(2, time.Hour, "stuck", nil)}}
		a, b := life.New(clk, cfg, nil, nil), life.New(clk, cfg, nil, nil)
		if err := a.Set(life.Crashed, time.Minute); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, b, life.Status{State: life.Up, Since: epoch})
		met(b)
		met(b)
		a.Reset()
		if got := b.Status().State; got != life.Up {
			t.Errorf("a reset of one moved the other to %q", got)
		}
		if got := met(b); got != life.Stuck {
			t.Errorf("the other's own count was disturbed: met %q", got)
		}
		if got := met(a); got != life.Up {
			t.Errorf("the first, with two requests fewer, met %q", got)
		}
	})
}

// Every method is safe from any goroutine, with the clock moving.
func TestConcurrent(t *testing.T) {
	s, clk, _ := surface(requests(5, time.Second, "stale", dur(2*time.Second)), connections(3, "stuck", dur(time.Second)),
		requests(50, time.Minute, "crashed", nil))
	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 300 {
				switch (i + j) % 5 {
				case 0:
					met(s)
				case 1:
					s.Connected(j % 6)
				case 2:
					_ = s.Set([]life.State{life.Stuck, life.Stale, life.Crashed, life.Restarting, life.Up}[j%5], 0)
				case 3:
					if st := s.Status(); !st.Until.IsZero() && !st.Until.After(st.Since) {
						t.Errorf("status ends before it starts: %+v", st)
					}
					s.Copy()
				default:
					if j%50 == 0 {
						s.Reset()
					}
					_ = closed(s.Changed())
				}
			}
		}()
	}
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				clk.Advance(300 * time.Millisecond)
			}
		}
	}()
	wg.Wait()
	close(done)
	s.Reset()
	if st := s.Status().State; st != life.Up {
		t.Errorf("state %q after a reset", st)
	}
}

func TestRestarts(t *testing.T) {
	t.Run("the restarts count each state a process does not survive", func(t *testing.T) {
		for name, c := range map[string]struct {
			act  func(s *life.Surface, clk *clock.Driven)
			want int
		}{
			"none while up":  {func(*life.Surface, *clock.Driven) {}, 0},
			"stuck, then up": {func(s *life.Surface, _ *clock.Driven) { set(s, life.Stuck, 0); set(s, life.Up, 0) }, 0},
			"a crash":        {func(s *life.Surface, _ *clock.Driven) { set(s, life.Crashed, 0) }, 1},
			"a crash set again": {func(s *life.Surface, _ *clock.Driven) {
				set(s, life.Crashed, 0)
				set(s, life.Crashed, 0)
			}, 2},
			"a restart":             {func(s *life.Surface, _ *clock.Driven) { set(s, life.Restarting, 0) }, 1},
			"a crash, then a reset": {func(s *life.Surface, _ *clock.Driven) { set(s, life.Crashed, 0); s.Reset() }, 1},
			"a stuck end and its restart, crossed by one advance": {func(s *life.Surface, clk *clock.Driven) {
				set(s, life.Stuck, time.Minute)
				clk.Advance(time.Minute + restart)
			}, 1},
			"a crash for a while and its restart, crossed by one advance": {func(s *life.Surface, clk *clock.Driven) {
				set(s, life.Crashed, time.Minute)
				clk.Advance(time.Hour)
			}, 2},
			"a stale end": {func(s *life.Surface, clk *clock.Driven) {
				set(s, life.Stale, time.Minute)
				clk.Advance(time.Hour)
			}, 0},
		} {
			t.Run(name, func(t *testing.T) {
				s, clk, _ := surface()
				c.act(s, clk)
				if got := s.Status().Restarts; got != c.want {
					t.Errorf("restarts %d, want %d", got, c.want)
				}
			})
		}
	})
	t.Run("a trigger that crashes the surface counts", func(t *testing.T) {
		s, _, _ := surface(connections(1, "crashed", nil))
		s.Connected(2)
		if got := s.Status().Restarts; got != 1 {
			t.Errorf("restarts %d after a trigger crashed the surface, want 1", got)
		}
	})
}

// A process that ends cleanly saves what it held in memory; one that crashes, or that is killed as it hangs, loses it.
func TestLosses(t *testing.T) {
	type act func(s *life.Surface, clk *clock.Driven)
	sets := func(states ...life.State) act {
		return func(s *life.Surface, _ *clock.Driven) {
			for _, st := range states {
				set(s, st, 0)
			}
		}
	}
	crossed := func(state life.State) act {
		return func(s *life.Surface, clk *clock.Driven) {
			set(s, state, time.Minute)
			clk.Advance(time.Minute + restart)
		}
	}
	for name, c := range map[string]struct {
		act  act
		want int
	}{
		"a clean restart": {func(s *life.Surface, clk *clock.Driven) {
			set(s, life.Restarting, 0)
			clk.Advance(restart)
		}, 0},
		"a clean restart set again":    {sets(life.Restarting, life.Restarting), 0},
		"a restart of a stale surface": {sets(life.Stale, life.Restarting), 0},
		"a stale end":                  {crossed(life.Stale), 0},
		"stuck, then up":               {sets(life.Stuck, life.Up), 0},
		"stuck, then a restart":        {sets(life.Stuck, life.Restarting), 1},
		"a stuck end":                  {crossed(life.Stuck), 1},
		"a crash":                      {sets(life.Crashed), 1},
		"a crash for a while":          {crossed(life.Crashed), 1},
		"a reboot of an up one":        {func(s *life.Surface, _ *clock.Driven) { s.Rebooted(platform.ClearController) }, 0},
		"a reboot of a stuck one": {func(s *life.Surface, _ *clock.Driven) {
			set(s, life.Stuck, 0)
			s.Rebooted(platform.ClearController)
		}, 1},
		"a reboot past the end of a hang, its timer late": {func(s *life.Surface, clk *clock.Driven) {
			set(s, life.Stuck, time.Minute)
			s.Stop()
			clk.Advance(time.Hour)
			s.Rebooted(platform.ClearController)
		}, 1},
		"a restore over a stuck one": {func(s *life.Surface, _ *clock.Driven) { set(s, life.Stuck, 0); s.Reset() }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, clk, _ := surface()
			c.act(s, clk)
			if got := s.Status().Lost; got != c.want {
				t.Errorf("lost %d times, want %d", got, c.want)
			}
		})
	}
	for state, want := range map[string]int{"crashed": 1, "restarting": 0} {
		t.Run("a trigger to "+state, func(t *testing.T) {
			s, _, _ := surface(connections(1, state, nil))
			s.Connected(2)
			if got := s.Status().Lost; got != want {
				t.Errorf("lost %d times, want %d", got, want)
			}
		})
	}
	for name, c := range map[string]struct {
		act  func(s *life.Surface)
		want int
	}{
		"a load that the controller recovers from": {func(s *life.Surface) { s.Connected(2) }, 1},
		"a restart under a load":                   {func(s *life.Surface) { s.Connected(1); set(s, life.Restarting, 0) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := laddered(lastAt(1, 1), "s")
			c.act(s)
			if got := s.Status().Lost; got != c.want {
				t.Errorf("lost %d times, want %d", got, c.want)
			}
		})
	}
	t.Run("a reboot that leaves the surface stuck by its load", func(t *testing.T) {
		of := lastAt(0, 0)
		of.Scope, of.Clears = platform.ScopeController, []string{platform.ClearAC}
		s, _, _ := laddered(of, "s")
		if st := s.Connected(1); st != life.Stuck {
			t.Fatalf("the load reached %s, want stuck", st)
		}
		s.Rebooted(platform.ClearController)
		if st := s.Status(); st.State != life.Stuck || st.Lost != 1 {
			t.Errorf("status %+v, want it stuck and one loss", st)
		}
	})
}

// What a surface lost is told with the surface free, and before anyone reads a state past the loss.
func TestLossTold(t *testing.T) {
	t.Run("once, as the crash begins, though one advance crosses the restart too", func(t *testing.T) {
		s, clk, _ := surface()
		told := map[int]time.Duration{}
		s.OnLoss(func(n int) {
			if _, again := told[n]; again {
				t.Errorf("loss %d told again", n)
			}
			told[n] = clk.Now().Sub(epoch)
		})
		set(s, life.Stuck, time.Minute)
		if len(told) != 0 {
			t.Fatalf("told %v of a stuck surface, want nothing yet", told)
		}
		clk.Advance(time.Hour)
		s.Status()
		if at, ok := told[1]; !ok || len(told) != 1 || at != time.Minute {
			t.Errorf("told %v, want the one loss as the hang ended", told)
		}
	})
	t.Run("by whoever reads first, where no timer has run", func(t *testing.T) {
		for name, read := range map[string]func(*life.Surface){
			"Status":    func(s *life.Surface) { s.Status() },
			"Request":   func(s *life.Surface) { s.Request(1) },
			"Connected": func(s *life.Surface) { s.Connected(1) },
			"Closed":    func(s *life.Surface) { s.Closed(0) },
			"Answered":  func(s *life.Surface) { s.Answered(true) },
			"Copy":      func(s *life.Surface) { s.Copy() },
		} {
			s, clk, _ := laddered(lastAt(8, 0), "s")
			told := 0
			s.OnLoss(func(n int) { told = n })
			set(s, life.Stuck, time.Minute)
			s.Stop()
			clk.Advance(time.Hour)
			if read(s); told != 1 {
				t.Errorf("%s returned with %d losses told, want one", name, told)
			}
		}
	})
	t.Run("again by a reader that comes while the first is still telling", func(t *testing.T) {
		s, _, _ := surface()
		entered, leave := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		told := 0
		s.OnLoss(func(int) {
			mu.Lock()
			told++
			first := told == 1
			mu.Unlock()
			if first {
				close(entered)
				<-leave
			}
		})
		done := make(chan struct{})
		go func() { defer close(done); set(s, life.Crashed, 0) }()
		select {
		case <-entered:
		case <-done:
			t.Fatal("the crash was told to no one")
		}
		if st := s.Status().State; st != life.Crashed || told != 2 {
			t.Errorf("read %s with the loss told %d times, want crashed and told by the reader too", st, told)
		}
		close(leave)
		<-done
	})
}

func TestStop(t *testing.T) {
	s, clk, _ := surface()
	set(s, life.Stuck, time.Minute)
	changed := s.Changed()
	s.Stop()
	clk.Advance(time.Minute)
	if closed(changed) {
		t.Error("a stopped surface's timer woke its waiters")
	}
	if st := s.Status(); st.State != life.Restarting {
		t.Errorf("a stopped surface reads %s once its end passed, want restarting by the clock", st.State)
	}
}

func set(s *life.Surface, st life.State, end time.Duration) {
	if err := s.Set(st, end); err != nil {
		panic(err)
	}
}

// ran is a clock that tells of each function of a timer of its own once it has run.
type ran struct {
	*clocktest.Stepping
	done chan struct{}
}

func (c ran) tells(f func()) func() {
	return func() {
		f()
		c.done <- struct{}{}
	}
}

func (c ran) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Stepping.AfterFunc(d, c.tells(f))
}

func (c ran) AfterFuncAt(at time.Time, f func()) clock.Timer {
	return c.Stepping.AfterFuncAt(at, c.tells(f))
}

// A surface's waiters are woken at the instant its state ends, or its ladder falls, whatever the clock is advanced by while
// the timer of that instant is armed: all of the wait, or some.
func TestWakeArmedAsTheClockMoves(t *testing.T) {
	const wait = 10 * time.Minute
	n, window := 1, time.Hour
	for name, build := range map[string]func(c clock.Clock) (arm func()){
		"the end of a state": func(c clock.Clock) func() {
			s := life.New(c, platform.Surface{Restart: wait}, nil, nil)
			return func() { set(s, life.Restarting, 0) }
		},
		"a fall of the ladder": func(c clock.Clock) func() {
			slow := &platform.LadderStep{When: within(n, window), Delay: time.Second, For: dur(wait)}
			s := life.New(c, platform.Surface{Restart: restart}, nil,
				&life.Ladder{Of: &platform.Ladder{Slow: slow}, Recover: func() {}})
			s.Answered(true)
			return func() { s.Answered(true) }
		},
	} {
		for _, during := range []time.Duration{wait, time.Minute} {
			c := ran{clocktest.NewStepping(epoch), make(chan struct{}, 4)}
			arm := build(c)
			c.Next(during)
			arm()
			if left := c.Left(); left != 0 {
				t.Fatalf("%s: no timer was armed to advance %v in", name, during)
			}
			c.Advance(wait - during)
			select {
			case <-c.done:
			case <-time.After(30 * time.Second):
				t.Errorf("%s: advanced by %v as it was armed, and to %v, nothing was woken", name, during, wait)
			}
		}
	}
}
