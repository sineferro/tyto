// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
)

func TestScheduleLevelBarrier(t *testing.T) {
	t.Run("T-MODEL-401", func(t *testing.T) {
		t.Run("a level entry waits for the requests under way, as the same act from outside does, and holds nothing "+
			"the operator needs meanwhile", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			move := scheduled(t, r.n, "1m", "level", `{"bundle":"b2"}`)
			next := scheduled(t, r.n, "90s", "clock-scale", scaleAct(5))
			s := stopping(t, "redfish", "drain", "left")
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["redfish"])
			first := advanceLater(r.n, "2m")
			s.Draining(t)
			// The move is parked at its drain, fired by the first advance. Another act takes the operator lock without
			// waiting for the move, and another advance moves the clock; the entry due within the second advance waits for
			// the move, which fires one entry at a time, and the second advance answers once that entry has been made.
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
			second, stepped := advancedLater(r.n, "1m")
			if !waiting(t, stepped, "sync.(*Cond).Wait", "node.(*schedule).drain") {
				t.Fatal("the second advance answered while the entry it brought due was pending")
			}
			// The first advance has made its first minute, to the move's instant, and the second has stepped to the
			// instant of the entry it brought due, where it waits for that entry.
			if got := r.n.clk.Now(); !got.Equal(epoch.Add(90 * time.Second)) {
				t.Errorf("the clock reads %v while the move waits, want %v", got, epoch.Add(90*time.Second))
			}
			if e := slotOf(t, r.n, move); e.State != "pending" {
				t.Errorf("the entry is %s while its move waits for a request, want pending", e.State)
			}
			if e := slotOf(t, r.n, next); e.State != "pending" || scaleOf(t, r.n) != 1 {
				t.Errorf("the entry due within the second advance is %s and the scale %v, want pending and 1", e.State,
					scaleOf(t, r.n))
			}
			adminWant(t, r.n, 409, "POST", "/admin/v1/schedule/clear", fmt.Sprintf(`{"id":%d}`, move), "not-pending")
			s.LetAll()
			if got := nodetest.Within(t, first); got != 200 {
				t.Errorf("the advance that fired the move = %d, want 200", got)
			}
			if got := nodetest.Within(t, second); got != 200 {
				t.Errorf("the advance that brought the entry due = %d, want 200", got)
			}
			if got := nodetest.Within(t, under); got != 200 {
				t.Errorf("the request under way = %d, want it answered", got)
			}
			if e := slotOf(t, r.n, move); e.State != "fired" || e.Status != 204 {
				t.Errorf("the entry is %+v, want fired, answered 204", e)
			}
			if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("after the move the image is %s, want L2", got)
			}
			if e := slotOf(t, r.n, next); e.State != "fired" || !e.At.Equal(epoch.Add(90*time.Second)) || scaleOf(t, r.n) != 5 {
				t.Errorf("the entry that waited for the move is %+v and the scale %v, want fired at its instant, and 5",
					e, scaleOf(t, r.n))
			}
			if got := r.n.clk.Now(); !got.Equal(epoch.Add(3 * time.Minute)) {
				t.Errorf("the clock reads %v once both advances answered, want %v", got, epoch.Add(3*time.Minute))
			}
		})
		t.Run("clearing every entry leaves the one being fired, and a stop waits for it", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			move := scheduled(t, r.n, "1m", "level", `{"bundle":"b2"}`)
			s := stopping(t, "redfish", "drain", "left")
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["redfish"])
			first := advanceLater(r.n, "2m")
			s.Draining(t)
			adminWant(t, r.n, 204, "POST", "/admin/v1/schedule/clear", `{"all":true}`)
			if e := slotOf(t, r.n, move); e.State != "pending" {
				t.Errorf("the entry being fired is %s after a clear of every entry, want pending", e.State)
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				r.n.sched.stop()
			}()
			if !waiting(t, stopped, "sync.(*Cond).Wait", "node.(*schedule).stop") {
				t.Error("the schedule stopped while an entry was being fired")
			}
			s.LetAll()
			nodetest.Within(t, stopped)
			nodetest.Within(t, first)
			nodetest.Within(t, under)
			if e := slotOf(t, r.n, move); e.State != "fired" || e.Status != 204 {
				t.Errorf("the entry being fired through the clear is %+v, want fired, answered 204", e)
			}
		})
		t.Run("a level is not held by a query whose client has gone", func(t *testing.T) {
			r := modelServed(t, queriesWait(t, "10m"))
			waiting := r.clk.Waiters()
			c, req := wireClient(t, r.n.RedfishAddr().String()), r.Request("GET", levelsHost+"?$select=Id", r.Extra)
			ctx, cancel := context.WithCancel(context.Background())
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				_, _, _ = c.Do(ctx, req, func(*wire.Response, io.Reader) error { return nil })
			}()
			testkit.Must(t, r.clk.BlockUntil(waiting+1, failsafe))
			cancel()
			nodetest.Within(t, gone)
			if got := nodetest.Within(t, actLater(r.n, "level", `{"bundle":"b2"}`)); got != 204 {
				t.Errorf("the level = %d, want 204", got)
			}
		})
	})
}

func TestScheduleAdvanceFails(t *testing.T) {
	t.Parallel()
	{
		t.Run("an advance past the last instant is refused whole, with an entry due before it", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			nearLast(t, r.n, 90*time.Second)
			from := r.n.clk.Now()
			id := scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			if got := nodetest.Within(t, advanceLater(r.n, "1h")); got != 400 {
				t.Fatalf("the advance past the last instant = %d, want 400", got)
			}
			if got := r.n.clk.Now(); !got.Equal(from) {
				t.Errorf("the refused advance moved the clock to %v, want %v", got, from)
			}
			if e := slotOf(t, r.n, id); e.State != "pending" || scaleOf(t, r.n) != 1 {
				t.Errorf("after the refused advance the entry is %s and the scale %v, want pending and 1", e.State,
					scaleOf(t, r.n))
			}
		})
		t.Run("an entry the base clock reaches while a refused advance waits still fires", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			nearLast(t, r.n, 90*time.Second)
			id := scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			r.n.opmu.Lock()
			code := advanceLater(r.n, "1h")
			done := make(chan struct{})
			go func() {
				defer close(done)
				for r.n.sched.advancing.Load() == 0 {
					runtime.Gosched()
				}
			}()
			nodetest.Within(t, done)
			r.clk.Advance(time.Minute)
			r.n.opmu.Unlock()
			if got := nodetest.Within(t, code); got != 400 {
				t.Fatalf("the advance past the last instant = %d, want 400", got)
			}
			if e := slotOf(t, r.n, id); e.State != "fired" || scaleOf(t, r.n) != 2 {
				t.Errorf("the entry due before the refused advance is %+v and the scale %v, want fired and 2", e,
					scaleOf(t, r.n))
			}
		})
	}
}

func TestSchedulePanics(t *testing.T) {
	{
		t.Run("a panic between entries leaves the schedule firing, and stopping", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			after := scheduled(t, r.n, "2m", "clock-scale", scaleAct(3))
			panicsOnce(t, 1, "scheduled")
			func() {
				defer func() { _ = recover() }()
				_ = r.n.backend().Clock.Advance(time.Minute)
			}()
			advancedBy(t, r.n, "1m")
			if e := slotOf(t, r.n, after); e.State != "fired" || scaleOf(t, r.n) != 3 {
				t.Errorf("the entry after the panic is %s and the scale %v, want fired and 3", e.State, scaleOf(t, r.n))
			}
		})
	}
}

// addedLater asks n's operator to add an entry for act with body, due after, and closes done once it has answered,
// with the status on code: 0 for none.
func addedLater(n *Node, after, act, body string) (code <-chan int, done <-chan struct{}) {
	got, closed := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(closed)
		c, _, _ := nodetest.AdminSent(n, "POST", "/admin/v1/schedule/add",
			fmt.Sprintf(`{"after":%q,"act":%q,"body":%s}`, after, act, body))
		got <- c
	}()
	return got, closed
}

// advancedLater asks n's operator to advance its clock by, and closes done once it has answered, with the status on
// code: 0 for none.
func advancedLater(n *Node, by string) (code <-chan int, done <-chan struct{}) {
	got, closed := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(closed)
		got <- <-advanceLater(n, by)
	}()
	return got, closed
}

func TestScheduleAtOnceJoins(t *testing.T) {
	t.Run("T-MODEL-446", func(t *testing.T) {
		// held parks a level entry at its drain, fired by an advance, with a request under way.
		held := func(t *testing.T) (*replay, nodetest.Stops, <-chan int, <-chan int) {
			r := modelServed(t, levelsRig(t))
			scheduled(t, r.n, "1m", "level", `{"bundle":"b2"}`)
			s := stopping(t, "redfish", "drain", "left")
			under := r.Later(t, "GET", levelsImage)
			nodetest.Within(t, s.At["redfish"])
			first := advanceLater(r.n, "2m")
			s.Draining(t)
			return r, s, under, first
		}
		t.Run("an add due at once while another entry is being made answers once its own has been made", func(t *testing.T) {
			r, s, under, first := held(t)
			code, done := addedLater(r.n, "0s", "clock-scale", scaleAct(3))
			if !waiting(t, done, "sync.(*Cond).Wait", "node.(*schedule).join") {
				t.Fatal("the add answered while the entry before it was being made")
			}
			s.LetAll()
			if got := nodetest.Within(t, code); got != 200 {
				t.Errorf("the add = %d, want 200", got)
			}
			if got := scaleOf(t, r.n); got != 3 {
				t.Errorf("the scale as the add answered is %v, want 3: its entry made", got)
			}
			nodetest.Within(t, first)
			nodetest.Within(t, under)
		})
		t.Run("an add due at once answers once its own entry has been made, not the entries made after it", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			// The firing is held after each of the first two entries it makes: the one due within the advance, then the add's.
			var hits atomic.Int32
			at, gate := [2]chan struct{}{make(chan struct{}), make(chan struct{})}, [2]chan struct{}{make(chan struct{}),
				make(chan struct{})}
			faulting(t, func(node int, u string) {
				if node == 1 && u == "scheduled" {
					if i := hits.Add(1) - 1; i < 2 {
						close(at[i])
						<-gate[i]
					}
				}
			})
			t.Cleanup(func() {
				for _, g := range gate {
					select {
					case <-g:
					default:
						close(g)
					}
				}
			})
			first := advanceLater(r.n, "2m")
			nodetest.Within(t, at[0])
			code, done := addedLater(r.n, "0s", "clock-scale", scaleAct(3))
			if !waiting(t, done, "sync.(*Cond).Wait", "node.(*schedule).join") {
				t.Fatal("the add answered while the entry before it was being made")
			}
			close(gate[0])
			nodetest.Within(t, at[1])
			if got := nodetest.Within(t, code); got != 200 {
				t.Errorf("the add = %d, want 200", got)
			}
			if got := r.n.clk.Scale(); got != 3 {
				t.Errorf("the scale as the add answered is %v, want 3: its entry made", got)
			}
			close(gate[1])
			nodetest.Within(t, first)
		})
		t.Run("a stop lets an add that waits for its entry answer, the entry never made", func(t *testing.T) {
			r, s, under, first := held(t)
			code, done := addedLater(r.n, "0s", "clock-scale", scaleAct(3))
			if !waiting(t, done, "sync.(*Cond).Wait", "node.(*schedule).join") {
				t.Fatal("the add answered while the entry before it was being made")
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				r.n.sched.stop()
			}()
			if !waiting(t, stopped, "sync.(*Cond).Wait", "node.(*schedule).stop") {
				t.Fatal("the schedule stopped while an entry was being made")
			}
			s.LetAll()
			nodetest.Within(t, stopped)
			if got := nodetest.Within(t, code); got != 200 {
				t.Errorf("the add = %d, want 200", got)
			}
			if got := r.n.clk.Scale(); got != 1 {
				t.Errorf("the scale after the stop is %v, want 1: the entry never made", got)
			}
			nodetest.Within(t, first)
			nodetest.Within(t, under)
		})
		t.Run("a level due at once waits for the requests under way, as the act does, and holds the operator nowhere",
			func(t *testing.T) {
				r := modelServed(t, levelsRig(t))
				s := stopping(t, "redfish", "drain", "left")
				under := r.Later(t, "GET", levelsImage)
				nodetest.Within(t, s.At["redfish"])
				code, done := addedLater(r.n, "0s", "level", `{"bundle":"b2"}`)
				s.Draining(t)
				select {
				case <-done:
					t.Error("the add answered before its level was made")
				default:
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
				advancedBy(t, r.n, "1m")
				s.LetAll()
				if got := nodetest.Within(t, code); got != 200 {
					t.Errorf("the add = %d, want 200", got)
				}
				if got := nodetest.Within(t, under); got != 200 {
					t.Errorf("the request under way = %d, want it answered", got)
				}
				if e := scheduleOf(t, r.n).Entries; len(e) != 1 || e[0].State != nodeapi.Fired || e[0].Status != 204 {
					t.Errorf("the schedule is %+v, want the level fired, answered 204", e)
				}
				if got := imageOf(t, r); got != "IMG-ALPHA-STD-L2.bin" {
					t.Errorf("after the move the image is %s, want L2", got)
				}
			})
	})
}

func TestScheduleAdvanceWaitsForFiring(t *testing.T) {
	// held serves a node with an entry due in a minute, and holds the goroutine that makes an add's entry of no wait after
	// it, still firing, so that an advance cannot fire the entry itself; let releases it.
	held := func(t *testing.T) (r *replay, b int, let func()) {
		r = modelServed(t, levelsRig(t))
		b = scheduled(t, r.n, "1m", "clock-scale", scaleAct(3))
		at, gate := make(chan struct{}), make(chan struct{})
		var hits atomic.Int32
		faulting(t, func(node int, u string) {
			if node == 1 && u == "scheduled" && hits.Add(1) == 1 {
				close(at)
				<-gate
			}
		})
		var once sync.Once
		let = func() { once.Do(func() { close(gate) }) }
		t.Cleanup(let)
		if got, _ := addedLater(r.n, "0s", "clock-scale", scaleAct(2)); nodetest.Within(t, got) != 200 {
			t.Fatal("the add of no wait was refused")
		}
		nodetest.Within(t, at)
		return r, b, let
	}
	t.Run("an advance answers once an entry it brought due has been made, though another goroutine fired", func(t *testing.T) {
		r, b, let := held(t)
		code, done := advancedLater(r.n, "2m")
		if !waiting(t, done, "sync.(*Cond).Wait", "node.(*schedule).drain") {
			t.Fatal("the advance answered while the entry it brought due was pending")
		}
		let()
		if got := nodetest.Within(t, code); got != 200 {
			t.Errorf("the advance = %d, want 200", got)
		}
		if e := slotOf(t, r.n, b); e.State != "fired" || !e.At.Equal(epoch.Add(time.Minute)) || scaleOf(t, r.n) != 3 {
			t.Errorf("after the advance the entry it brought due is %+v and the scale %v, want fired at its instant, and 3",
				e, scaleOf(t, r.n))
		}
	})
	t.Run("a stop lets an advance that waits for an entry answer, the entry never made", func(t *testing.T) {
		r, b, let := held(t)
		_, done := advancedLater(r.n, "2m")
		if !waiting(t, done, "sync.(*Cond).Wait", "node.(*schedule).drain") {
			t.Fatal("the advance answered while the entry it brought due was pending")
		}
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			r.n.sched.stop()
		}()
		if !waiting(t, stopped, "sync.(*Cond).Wait", "node.(*schedule).stop") {
			t.Fatal("the schedule stopped while an entry was being made")
		}
		let()
		nodetest.Within(t, stopped)
		nodetest.Within(t, done)
		if e := slotOf(t, r.n, b); e.State != "pending" || scaleOf(t, r.n) != 2 {
			t.Errorf("after the stop the entry is %s and the scale %v, want pending and 2", e.State, scaleOf(t, r.n))
		}
	})
}

// queriesWait is the levels machine whose queries are each answered after a wait on the node's clock.
func queriesWait(t *testing.T, after string) rig {
	return levelRig(t, "levels", machines.Replace("families/levels.yaml", "defaults:\n",
		"defaults:\n  queries:\n    all: {value: {status: 400, form: empty}, from: manual}\n"+
			"    allAfter: {value: "+after+", from: manual}\n"))
}

// queryWaiting sends a query that waits on the node's clock, and gives its status once answered, 0 for none.
func queryWaiting(t *testing.T, r *replay) <-chan int {
	t.Helper()
	waiting := r.clk.Waiters()
	query := r.Later(t, "GET", levelsHost+"?$select=Id")
	testkit.Must(t, r.clk.BlockUntil(waiting+1, failsafe))
	return query
}

// actLater has n's operator do an act, and gives the status it answered, 0 for none.
func actLater(n *Node, path, body string) <-chan int {
	got := make(chan int, 1)
	go func() {
		code, _, _ := nodetest.AdminSent(n, "POST", "/admin/v1/"+path, body)
		got <- code
	}()
	return got
}

// Nobody but the advance that made it due moves the clock while a scheduled move is made, so a request that waits on the clock
// would hold both for good.
func TestScheduledMoveEndsClockWaits(t *testing.T) {
	ends := func(t *testing.T, r *replay, query, advance <-chan int, move int) {
		t.Helper()
		if got := nodetest.Within(t, advance); got != 200 {
			t.Errorf("the advance = %d, want 200", got)
		}
		if got := nodetest.Within(t, query); got != 0 {
			t.Errorf("the query that waited on the clock = %d, want its connection closed", got)
		}
		if e := slotOf(t, r.n, move); e.State != "fired" || e.Status != 204 {
			t.Errorf("the entry is %+v, want fired, answered 204", e)
		}
	}
	t.Run("a level that an advance brings due", func(t *testing.T) {
		r := modelServed(t, queriesWait(t, "10m"))
		move := scheduled(t, r.n, "1m", "level", `{"bundle":"b2"}`)
		query := queryWaiting(t, r)
		ends(t, r, query, advanceLater(r.n, "2m"), move)
		if at := r.n.Bundle(); at != "b2" {
			t.Errorf("the node is at %s, want b2", at)
		}
	})
	t.Run("one that waits for a restore, which waits for the query, and after which another waits as before", func(t *testing.T) {
		r := modelServed(t, queriesWait(t, "10m"))
		_, snap, _ := nodetest.AdminSent(r.n, "GET", "/admin/v1/snapshot", "")
		move := scheduled(t, r.n, "1m", "level", `{"bundle":"b1"}`)
		s := stopping(t, "drain")
		query := queryWaiting(t, r)
		restored := actLater(r.n, "restore", string(snap))
		nodetest.Within(t, s.At["drain"])
		s.LetAll()
		ends(t, r, query, advanceLater(r.n, "2m"), move)
		if got := nodetest.Within(t, restored); got != 200 && got != 204 {
			t.Errorf("the restore = %d, want it made", got)
		}
		again := queryWaiting(t, r)
		advancedBy(t, r.n, "10m")
		if got := nodetest.Within(t, again); got != 400 {
			t.Errorf("a query after the restore = %d, want its 400 after the wait", got)
		}
	})
	t.Run("one that waits for a move of the operator's, which waits for the query", func(t *testing.T) {
		r := modelServed(t, queriesWait(t, "10m"))
		move := scheduled(t, r.n, "1m", "level", `{"bundle":"b1"}`)
		s := stopping(t, "drain")
		query := queryWaiting(t, r)
		first := actLater(r.n, "level", `{"bundle":"b2"}`)
		nodetest.Within(t, s.At["drain"])
		s.LetAll()
		ends(t, r, query, advanceLater(r.n, "2m"), move)
		if got := nodetest.Within(t, first); got != 204 {
			t.Errorf("the operator's move = %d, want 204", got)
		}
	})
	t.Run("a query that comes to its wait only as the move waits for it", func(t *testing.T) {
		r := modelServed(t, queriesWait(t, "10m"))
		move := scheduled(t, r.n, "1m", "level", `{"bundle":"b2"}`)
		s := stopping(t, "redfish", "drain")
		query := r.Later(t, "GET", levelsHost+"?$select=Id")
		nodetest.Within(t, s.At["redfish"])
		advance := advanceLater(r.n, "2m")
		nodetest.Within(t, s.At["drain"])
		s.LetAll()
		ends(t, r, query, advance, move)
	})
	t.Run("a wait outside a move is let be by a scheduled act of another kind", func(t *testing.T) {
		r := modelServed(t, queriesWait(t, "10m"))
		scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
		query := queryWaiting(t, r)
		advancedBy(t, r.n, "10m")
		if got := nodetest.Within(t, query); got != 400 {
			t.Errorf("the query = %d, want its 400 after the wait", got)
		}
	})
}
