// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

// A panic in what the base clock wakes of the node's own is the crash of the life it is in, as one in a request is.
func TestWokenPanic(t *testing.T) {
	// wantCrash waits for the crash, and fails unless it is the one in unit.
	wantCrash := func(t *testing.T, n *Node, ended <-chan struct{}, unit string) {
		t.Helper()
		nodetest.Within(t, ended)
		servingAgain(t, n.RedfishAddr().String())
		if f := n.Validity().Failures; len(f) != 1 || f[0].Unit != unit {
			t.Errorf("the node lists failures %+v, want the one panic in its %s", f, unit)
		}
	}
	t.Run("a surface", func(t *testing.T) {
		ended := make(chan struct{}, 1)
		faulting(t, func(_ int, unit string) {
			if unit == "ended" {
				ended <- struct{}{}
			}
		})
		clk := clock.NewDriven(epoch)
		n, err := levelRig(t, "relay", machines.Replace("platforms/relay/controllers/satellite/L1.yaml", "capabilities:\n",
			"capabilities:\n  load: {last: {when: {requests: 1, within: 1h}, recovers: 0}}\n")).New(t, clk)
		testkit.Must(t, err)
		load := n.life.relays["satellite"].load
		var once atomic.Bool
		load.OnLoss(func(int) {
			if once.CompareAndSwap(false, true) {
				panic("a bug in the loss")
			}
		})
		testkit.Must(t, load.Set(surf.Stuck, time.Minute))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		defer func() { cancel(); testkit.Must(t, nodetest.Within(t, done)) }()
		clk.Advance(time.Minute)
		wantCrash(t, n, ended, "surface")
	})
	t.Run("the schedule, which goes on firing", func(t *testing.T) {
		r := modelServed(t, levelsRig(t))
		scheduled(t, r.n, "1m", "clock-scale", scaleAct(1))
		after := scheduled(t, r.n, "2m", "clock-scale", scaleAct(3))
		ended := make(chan struct{}, 1)
		var once atomic.Bool
		faulting(t, func(_ int, unit string) {
			switch {
			case unit == "scheduled" && once.CompareAndSwap(false, true):
				panic("a bug in the schedule")
			case unit == "ended":
				ended <- struct{}{}
			}
		})
		r.clk.Advance(time.Minute)
		wantCrash(t, r.n, ended, "schedule")
		advancedBy(t, r.n, "1m")
		if e := slotOf(t, r.n, after); e.State != "fired" {
			t.Errorf("the entry after the panic is %s, want fired", e.State)
		}
	})
}
