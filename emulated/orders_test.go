// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"slices"
	"strings"
	"testing"
)

// waiting are the orders that the loop has not taken.
func (c *Controller) waiting() []order {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []order
	for _, o := range c.orders {
		out = append(out, o.order)
	}
	return out
}

func TestOrdersThatWait(t *testing.T) {
	for name, c := range map[string]struct{ given, want []order }{
		"one of a kind is as good as several":   {[]order{reset, reset, again, reset, again}, []order{reset, again}},
		"a stop ends what would start or reset": {[]order{stop, seat, reset, again, stop}, []order{stop}},
		"a stop leaves the storage to be built": {[]order{stop, factory, start, stop}, []order{stop, factory}},
		"a stop of a run that is built again":   {[]order{factory, stop, stop}, []order{factory, stop}},
		"a start after a stop stands":           {[]order{stop, start, stop, start}, []order{stop, start}},
		"a start in the place of one":           {[]order{start, reset, start}, []order{reset, start}},
		"storage built again takes the resets before it": {[]order{reset, factory, again, factory, reset},
			[]order{factory, reset}},
		"another controller has nothing of the one before": {
			[]order{factory, stop, start, reset, again, renew, seat}, []order{renew, seat}},
	} {
		q := &Controller{wake: make(chan struct{}, 1)}
		for _, o := range c.given {
			q.order(o)
		}
		if got := q.waiting(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v waits after %v, want %v", name, got, c.given, c.want)
		}
	}
}

// Orders that come while the loop is held do not pile up, and what they come to is what was asked for last.
func TestOrdersInAStorm(t *testing.T) {
	storm := func(t *testing.T, orders func(*Controller)) (*rig, *Controller) {
		t.Helper()
		r, c, _, release := lostAndHeld(t, nil)
		c.Start()
		awaitWaiting(t, "launch", r.prog.Procs)
		for range 300 {
			orders(c)
		}
		if got := c.waiting(); len(got) > int(seat) {
			t.Errorf("%d orders wait", len(got))
		}
		release()
		if w := r.word(); w.Kind != Lost {
			t.Fatalf("told %+v", w.Word)
		}
		r.svc.status.Store(200) // from here on, as the run that was lost had a poll under way
		return r, c
	}
	t.Run("resets are one", func(t *testing.T) {
		r, c := storm(t, func(c *Controller) { c.Reset() })
		f := r.prog.Next()
		f.Await("system_reset")
		c.Stop()
		<-f.Gone
		n := 0
		for _, x := range f.SyncFull() {
			if strings.HasPrefix(x, "system_reset") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the firmware was reset %d times, want once", n)
		}
	})
	t.Run("the start that was ordered last is the run there is", func(t *testing.T) {
		var last uint64
		r, c := storm(t, func(c *Controller) {
			c.Factory()
			c.Reset()
			c.Stop()
			c.Renew()
			last = c.Seat()
		})
		<-r.prog.Next().Gone
		g := r.prog.Next()
		c.Reset()
		g.Await("system_reset") // by when the start is over, and the first poll armed
		r.clk.Advance(pollEvery)
		if w := r.word(); w.Kind != Ready || w.Run != last || !g.Alive() {
			t.Errorf("told %+v, want the answer of run %d", w.Word, last)
		}
		if len(r.prog.Procs) != 0 {
			t.Error("another process was launched")
		}
	})
}
