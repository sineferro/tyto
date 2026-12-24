// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// A panic in what the node runs off any request is the crash of the life it is in, told as one inside a request is: the node
// restarts and serves, and what panicked goes on.
func TestBackgroundPanic(t *testing.T) {
	// onMove has the controller panic as it next moves an update on, once armed.
	onMove := func(t *testing.T) *atomic.Bool {
		t.Helper()
		var armed atomic.Bool
		t.Cleanup(update.OnMove(func() {
			if armed.CompareAndSwap(true, false) {
				panic("a bug in the update")
			}
			moves <- struct{}{}
		}))
		return &armed
	}
	for _, c := range []struct {
		name, unit string
		serve      func(t *testing.T) *replay
		act        func(t *testing.T, r *replay) // brings the panic about
		then       func(t *testing.T, r *replay) // what goes on, once the node serves again
	}{
		{"in the watch of its firmware", "watch", func(t *testing.T) *replay { return modelServed(t, levelsRig(t)) },
			func(t *testing.T, r *replay) {
				panicsOnce(t, 1, "swapping")
				written(t, r.n, imageL2)
			},
			func(t *testing.T, r *replay) {
				w, _, release := watched(t, "")
				defer release()
				for _, next := range []struct{ image, bundle string }{{"", "b2"}, {imageL3, "b3"}} {
					if next.image != "" {
						written(t, r.n, next.image)
					}
					for r.n.Bundle() != next.bundle {
						nodetest.Within(t, w.decided)
					}
				}
			}},
		{"in a push of an event", "bmc", func(t *testing.T) *replay { return logged(t) },
			func(t *testing.T, r *replay) {
				d := newSink(t, accepting)
				subscribe(t, r, d.URL, "")
				t.Cleanup(controller.OnPosted(d.URL, func(context.Context, bool) { panic("a bug in the push") }))
				boardOut(t, r)
			},
			func(t *testing.T, r *replay) {
				d := newSink(t, accepting)
				subscribe(t, r, d.URL, "")
				boardIn(t, r)
				if p := deliveredOf(t, nodetest.Within(t, d.got)); p.Events[0].Message != "Board reseated" {
					t.Errorf("after the restart the destination was sent %+v, want the next event", p)
				}
			}},
		{"in a push of a relayed controller's event, its crash alone", "satellite", relayLogged,
			func(t *testing.T, r *replay) {
				d := newSink(t, accepting)
				subscribeAt(t, r, boardSubs, d.URL)
				t.Cleanup(controller.OnPosted(d.URL, func(context.Context, bool) { panic("a bug in the push") }))
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"psu2"}`)
			},
			func(t *testing.T, r *replay) {
				if got := r.Fetch(t, "GET", boardMgr); got.Status != 503 || r.n.Lives() != 0 {
					t.Errorf("the controller that panicked answers %d in life %d, want 503 in the first", got.Status, r.n.Lives())
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"satellite"}`)
				r.clk.Advance(10 * time.Minute)
				if got := r.Fetch(t, "GET", boardMgr); got.Status != 200 {
					t.Errorf("the controller answers %d after its reset, want 200", got.Status)
				}
			}},
		{"in an update as the clock ends its verify", "bmc",
			func(t *testing.T) *replay { return phasedNode(t, "", "") },
			func(t *testing.T, r *replay) {
				pushImage(t, r, imageGood)
				runOf(t, r, update.RunRunning, update.PhaseVerify)
				onMove(t).Store(true)
				r.clk.Advance(verifyTime)
			}, nil},
		{"in the watch of an update's apply", "bmc",
			func(t *testing.T) *replay { return phasedNode(t, "", "") },
			func(t *testing.T, r *replay) {
				pushImage(t, r, imageGood)
				runOf(t, r, update.RunRunning, update.PhaseVerify)
				r.clk.Advance(verifyTime)
				runOf(t, r, update.RunRunning, update.PhaseApply)
				onMove(t).Store(true)
				r.clk.Advance(applyTime)
			}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := c.serve(t)
			c.act(t, r)
			for len(r.n.Validity().Failures) == 0 {
				nodetest.ServingAgain(t, r.n.RedfishAddr().String())
			}
			nodetest.ServingAgain(t, r.n.RedfishAddr().String())
			if c.then != nil {
				c.then(t, r)
			}
			if f := r.n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindPanic || f[0].Unit != c.unit {
				t.Errorf("the node lists failures %+v, want the one panic in its %s", f, c.unit)
			}
		})
	}
}
