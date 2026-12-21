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
