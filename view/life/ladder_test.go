// SPDX-License-Identifier: BSD-3-Clause

package life_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/view/life"
)

func chance(v float64) *float64 { return &v }

func atOnce(n int) *platform.SurfaceWhen { return &platform.SurfaceWhen{Connections: &n} }

func within(n int, d time.Duration) *platform.SurfaceWhen {
	return &platform.SurfaceWhen{Requests: &n, Within: &d}
}

// laddered is a surface that climbs of, its last state drawn from seed, on a driven clock at epoch; its recoveries count
// the restarts its draws asked for.
func laddered(of *platform.Ladder, seed string, triggers ...platform.SurfaceTrigger) (*life.Surface, *clock.Driven, *int) {
	clk := clock.NewDriven(epoch)
	asked := new(int)
	s := life.New(clk, platform.Surface{Restart: restart, Triggers: triggers}, nil,
		&life.Ladder{Of: of, Seed: []byte(seed), Recover: func() { *asked++ }})
	return s, clk, asked
}

func lastAt(conns int, recovers float64) *platform.Ladder {
	return &platform.Ladder{Last: &platform.LadderStep{When: atOnce(conns), Recovers: chance(recovers)}}
}

func TestLadderClimbs(t *testing.T) {
	t.Run("each event climbs one step, however far past its threshold the load is", func(t *testing.T) {
		s, _, _ := laddered(&platform.Ladder{Slow: &platform.LadderStep{When: atOnce(1), Delay: time.Second},
			Refusing: &platform.LadderStep{When: atOnce(1)}, Silent: &platform.LadderStep{When: atOnce(1)}}, "s")
		for _, want := range []life.State{life.Slow, life.Refusing, life.Silent, life.Silent} {
			if got := s.Connected(9); got != want {
				t.Fatalf("a connection with 9 open met %s, want %s", got, want)
			}
		}
	})
	t.Run("a step a fall lands on times its end from the fall", func(t *testing.T) {
		s, clk, _ := laddered(&platform.Ladder{
			Slow:     &platform.LadderStep{When: within(1, time.Hour), Delay: time.Second, For: dur(10 * time.Minute)},
			Refusing: &platform.LadderStep{When: within(3, time.Minute)}}, "s")
		for range 4 {
			s.Answered(true)
		}
		if st := s.Status(); st.State != life.Refusing {
			t.Fatalf("four requests: %s, want refusing", st.State)
		}
		clk.Advance(time.Minute)
		fell := epoch.Add(time.Minute)
		st := s.Status()
		if st.State != life.Slow || !st.Since.Equal(fell) || !st.Until.Equal(fell.Add(10*time.Minute)) {
			t.Fatalf("the refusing window past: %s from %v to %v, want slow from the fall for its 10m", st.State,
				st.Since.Sub(epoch), st.Until.Sub(epoch))
		}
		clk.Advance(10*time.Minute - 1)
		if st := s.Status(); st.State != life.Slow {
			t.Errorf("short of 10m from the fall: %s, want slow", st.State)
		}
		clk.Advance(1)
		if st := s.Status(); st.State != life.Up {
			t.Errorf("10m from the fall: %s, want up", st.State)
		}
	})
	t.Run("a step that ended before the one above it is passed at that one's fall", func(t *testing.T) {
		s, clk, _ := laddered(&platform.Ladder{
			Slow:     &platform.LadderStep{When: within(1, time.Hour), Delay: time.Second, For: dur(10 * time.Minute)},
			Refusing: &platform.LadderStep{When: within(1, 10*time.Second)},
			Silent:   &platform.LadderStep{When: within(1, time.Minute)}}, "s")
		for range 4 {
			s.Answered(true)
		}
		clk.Advance(time.Minute - 1)
		if st := s.Status(); st.State != life.Silent {
			t.Fatalf("the refusing window past and the silent one not: %s, want silent", st.State)
		}
		clk.Advance(1)
		fell := epoch.Add(time.Minute)
		if st := s.Status(); st.State != life.Slow || !st.Since.Equal(fell) || !st.Until.Equal(fell.Add(10*time.Minute)) {
			t.Errorf("the silent window past: %s from %v to %v, want slow from the fall for its 10m", st.State,
				st.Since.Sub(epoch), st.Until.Sub(epoch))
		}
	})
}

func TestLadderDraws(t *testing.T) {
	// outcomes are the first draws of a surface whose last state is reached by each second connection and ended by the
	// reboot it asks for, or by a controller's reset where it is stuck.
	outcomes := func(seed string) []life.State {
		s, _, _ := laddered(lastAt(1, 0.5), seed)
		var out []life.State
		for range 16 {
			s.Connected(1)
			out = append(out, s.Connected(2))
			s.Rebooted(life.Recovered)
		}
		return out
	}
	first := outcomes("s")
	again := outcomes("s")
	seen := map[life.State]bool{}
	for i, st := range first {
		seen[st] = true
		if again[i] != st {
			t.Fatalf("draw %d of one seed was %s, then %s", i, st, again[i])
		}
	}
	if len(seen) != 2 || !seen[life.Stuck] || !seen[life.Restarting] {
		t.Errorf("16 draws of one seed met %v, want both stuck and restarting", seen)
	}
}

func TestLadderRecovers(t *testing.T) {
	t.Run("a recovering draw restarts the surface at once, asks one reboot, and counts nothing until it", func(t *testing.T) {
		s, clk, asked := laddered(lastAt(1, 1), "s")
		before := s.Status().Restarts
		if got := s.Connected(2); got != life.Restarting {
			t.Fatalf("the last state's draw met %s, want restarting", got)
		}
		st := s.Status()
		if st.Cause.By != life.ByLoad || !st.Until.IsZero() || st.Restarts != before+1 || *asked != 1 {
			t.Fatalf("status %+v after %d restarts with %d reboots asked, want restarting by load with no end, its "+
				"process counted gone, and one reboot asked", st, before, *asked)
		}
		for i := range 5 {
			s.Connected(3 + i)
			s.Answered(true)
		}
		clk.Advance(24 * time.Hour)
		if st := s.Status(); st.State != life.Restarting || *asked != 1 {
			t.Fatalf("events and a day after the draw: %s with %d reboots asked, want restarting and one", st.State, *asked)
		}
		s.Rebooted(life.Recovered)
		if got := s.Connected(1); got != life.Up || *asked != 1 {
			t.Errorf("the first connection after the reboot met %s with %d reboots asked, want up and one", got, *asked)
		}
	})
	t.Run("any reboot ends a restart a draw began, the reboot it asked for still to come", func(t *testing.T) {
		for _, act := range platform.LoadClears {
			s, _, _ := laddered(&platform.Ladder{Last: &platform.LadderStep{When: atOnce(1), Recovers: chance(1)},
				Clears: []string{platform.ClearAC}}, "s")
			if got := s.Connected(2); got != life.Restarting {
				t.Fatalf("the draw met %s, want restarting", got)
			}
			s.Rebooted(act)
			if st := s.Status(); st.State != life.Up {
				t.Errorf("a %s with a recovery to come: %s, want up", act, st.State)
			}
		}
	})
}

func TestLadderBesideTriggers(t *testing.T) {
	t.Run("a connection that fires a trigger meets the trigger's state, and draws nothing", func(t *testing.T) {
		for _, recovers := range []float64{0, 1} {
			s, _, asked := laddered(lastAt(1, recovers), "s", connections(1, "crashed", dur(restart)))
			if got := s.Connected(2); got != life.Crashed {
				t.Errorf("recovers %v: met %s, want crashed", recovers, got)
			}
			if st := s.Status(); st.State != life.Crashed || st.Cause.By != life.ByTrigger || *asked != 0 {
				t.Errorf("recovers %v: %s by %+v with %d reboots asked, want crashed by the trigger and none", recovers,
					st.State, st.Cause, *asked)
			}
		}
	})
	t.Run("a connection that fires a trigger climbs no step behind the trigger's state", func(t *testing.T) {
		s, clk, _ := laddered(&platform.Ladder{Slow: &platform.LadderStep{When: atOnce(1), Delay: time.Second}}, "s",
			connections(1, "stale", dur(restart)))
		if got := s.Connected(2); got != life.Stale {
			t.Errorf("met %s, want stale", got)
		}
		clk.Advance(restart)
		if st := s.Status(); st.State != life.Up {
			t.Errorf("the trigger's state over: %s, want up", st.State)
		}
	})
	t.Run("a restart forgets the connections of the process it ended", func(t *testing.T) {
		s, clk, _ := laddered(&platform.Ladder{Slow: &platform.LadderStep{When: atOnce(1), Delay: restart}}, "s")
		s.Connected(2)
		if err := s.Set(life.Crashed, time.Second); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Second + restart)
		s.Answered(true)
		if st := s.Status(); st.State != life.Up {
			t.Errorf("the first request of the process up again, none of its connections counted: %s, want up", st.State)
		}
	})
}
