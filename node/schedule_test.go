// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/testkit"
)

// nearLast advances n's clock, by itself, to before the last instant a node clock reaches.
func nearLast(t *testing.T, n *Node, before time.Duration) {
	t.Helper()
	for to := clock.Last.Add(-before); n.clk.Now().Before(to); {
		testkit.Must(t, n.clk.Advance(min(to.Sub(n.clk.Now()), 100*365*24*time.Hour)))
	}
}

func TestScheduleBounds(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-396", func(t *testing.T) {
		t.Run("at most 256 entries are pending, and a cleared one makes room", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			first := 0
			for i := range 256 {
				id := scheduled(t, n, "1h", "clock-scale", scaleAct(2))
				if i == 0 {
					first = id
				}
			}
			scheduledAs(t, n, 409, "1h", "clock-scale", scaleAct(2), "schedule-full")
			if got := len(scheduleOf(t, n).Entries); got != 256 {
				t.Errorf("the schedule holds %d entries after a refused add, want 256", got)
			}
			adminWant(t, n, 204, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, first))
			scheduled(t, n, "1h", "clock-scale", scaleAct(2))
			scheduledAs(t, n, 409, "1h", "clock-scale", scaleAct(2), "schedule-full")
		})
		t.Run("at most 256 finished entries are kept, the oldest given up and counted", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			for range 256 {
				scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			}
			advancedBy(t, n, "1m")
			for range 44 {
				scheduled(t, n, "1m", "clock-scale", scaleAct(3))
			}
			advancedBy(t, n, "1m")
			got := scheduleOf(t, n)
			if len(got.Entries) != 256 || got.Dropped != 44 {
				t.Fatalf("the schedule holds %d entries and gave up %d, want 256 and 44", len(got.Entries), got.Dropped)
			}
			for i, e := range got.Entries {
				if e.State != "fired" || e.ID != 45+i {
					t.Fatalf("entry %d of the list is %+v, want the newest 256 in order from id 45", i, e)
				}
			}
		})
		t.Run("a pending entry is never given up for a finished one", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			pending := scheduled(t, n, "100h", "clock-scale", scaleAct(2))
			for range 300 {
				scheduled(t, n, "1m", "clock-scale", scaleAct(3))
				advancedBy(t, n, "1m")
			}
			got := scheduleOf(t, n)
			if slotOf(t, n, pending).State != "pending" || got.Dropped != 44 || len(got.Entries) != 257 {
				t.Errorf("after 300 finished: %d entries, %d given up, the first %s; want 257, 44 and pending",
					len(got.Entries), got.Dropped, slotOf(t, n, pending).State)
			}
		})
		t.Run("an entry due past the last instant the clock reaches is refused, and nothing is held", func(t *testing.T) {
			n := serving(t, rootCfg(t, testkit.Loopback()))
			nearLast(t, n, time.Minute)
			scheduledAs(t, n, 400, "1m1ns", "clock-scale", scaleAct(2), "too-late")
			if got := scheduleOf(t, n); len(got.Entries) != 0 {
				t.Fatalf("the schedule holds %+v after the refusal, want nothing", got.Entries)
			}
			id := scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			if e := slotOf(t, n, id); id != 1 || !e.Due.Equal(clock.Last) {
				t.Errorf("the entry due at the last instant is %d, %+v, want entry 1 due %v", id, e, clock.Last)
			}
		})
	})
}

func TestScheduleAt(t *testing.T) {
	t.Parallel()
	at := func(when time.Time) string {
		return fmt.Sprintf(`{"at":%q,"act":"clock-scale","body":%s}`, when.Format(time.RFC3339Nano), scaleAct(2))
	}
	t.Run("an entry for an instant fires at it, among those that wait", func(t *testing.T) {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		due := n.clk.Now().Add(90 * time.Second)
		scheduled(t, n, "2m", "clock-scale", scaleAct(3))
		adminWant(t, n, 200, "POST", "/admin/v1/schedule/add", at(due))
		advancedBy(t, n, "89s")
		if e := slotOf(t, n, 2); e.State != "pending" || !e.Due.Equal(due) {
			t.Fatalf("a second before its instant the entry is %+v, want it pending, due %v", e, due)
		}
		advancedBy(t, n, "1s")
		if e := slotOf(t, n, 2); e.State != "fired" || slotOf(t, n, 1).State != "pending" {
			t.Errorf("at its instant the entry is %+v, want it fired and the later one pending", e)
		}
	})
	t.Run("an entry for an instant gone by is made at once and says that it was due now", func(t *testing.T) {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		now := n.clk.Now()
		for i, when := range []time.Time{now, now.Add(-time.Hour), {}} {
			adminWant(t, n, 200, "POST", "/admin/v1/schedule/add", at(when))
			if e := slotOf(t, n, i+1); e.State != "fired" || !e.Due.Equal(now) {
				t.Errorf("as the add for %v answers, the entry is %+v, want it fired, due %v", when, e, now)
			}
		}
	})
	t.Run("an instant further ahead than an entry may wait is refused, and nothing is held", func(t *testing.T) {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		last := n.clk.Now().Add(operator.MaxAfter)
		for _, when := range []time.Time{last.Add(time.Nanosecond), clock.Last} {
			adminWant(t, n, 400, "POST", "/admin/v1/schedule/add", at(when), "too-late")
		}
		if got := scheduleOf(t, n); len(got.Entries) != 0 {
			t.Fatalf("the schedule holds %+v after the refusals, want nothing", got.Entries)
		}
		adminWant(t, n, 200, "POST", "/admin/v1/schedule/add", at(last))
	})
	t.Run("an entry past the last instant the clock reaches is refused", func(t *testing.T) {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		nearLast(t, n, time.Minute)
		adminWant(t, n, 400, "POST", "/admin/v1/schedule/add", at(clock.Last.Add(time.Nanosecond)), "too-late")
	})
}

func TestScheduleStops(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-403", func(t *testing.T) {
		t.Run("an entry never fires once the node has stopped serving", func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			n, err := rootCfg(t, testkit.Loopback()).New(t, clk)
			testkit.Must(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- n.Serve(ctx) }()
			id := scheduled(t, n, "1m", "clock-scale", scaleAct(2))
			cancel()
			testkit.Must(t, nodetest.Within(t, done))
			clk.Advance(time.Minute)
			n.sched.fire()
			var got operator.Entry
			for _, e := range n.sched.List().Entries {
				if e.ID == id {
					got = e
				}
			}
			if got.State != "pending" || n.clk.Scale() != 1 {
				t.Errorf("the entry after the node stopped is %+v and the scale %v, want pending and 1", got, n.clk.Scale())
			}
			_, _, err = n.sched.Add(time.Minute, "clock-scale", []byte(scaleAct(2)))
			if !errors.Is(err, operator.ErrUnavailable) || len(n.sched.List().Entries) != 1 {
				t.Errorf("an add once the node stopped = %v, holding %d entries; want it refused, holding the one", err,
					len(n.sched.List().Entries))
			}
		})
	})
}

// An entry is made at its due time, whatever the clock is advanced by between the time the schedule reads to set it and the
// arming of its timer: all of the wait, or some.
func TestScheduleArmedAsTheClockMoves(t *testing.T) {
	t.Parallel()
	for _, during := range []time.Duration{time.Minute, 20 * time.Second} {
		n := serving(t, rootCfg(t, testkit.Loopback()))
		id, _, err := n.sched.add(func(time.Time) time.Duration {
			testkit.Must(t, n.clk.Advance(during))
			return time.Minute
		}, "clock-scale", []byte(scaleAct(2)))
		testkit.Must(t, err)
		if during < time.Minute {
			testkit.Must(t, n.clk.Advance(time.Minute-during))
		}
		made := make(chan struct{})
		go func() {
			defer close(made)
			n.sched.mu.Lock()
			e := n.sched.rows[id-1]
			n.sched.mu.Unlock()
			n.sched.join(e)
		}()
		select {
		case <-made:
		case <-time.After(30 * time.Second):
			t.Fatalf("advanced by %v as it was armed, and to 1m, the entry is not made", during)
		}
	}
}
