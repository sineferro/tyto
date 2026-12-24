// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

func TestScheduleSurvivesRestart(t *testing.T) {
	{
		t.Run("a restart after a crash leaves the schedule, and the snapshot kept, as they are", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			addr := r.n.RedfishAddr().String()
			id := scheduled(t, r.n, "5m", "clock-scale", scaleAct(6))
			adminWant(t, r.n, 204, "POST", "/admin/v1/snapshot/take", takeAct)
			kept := adminWant(t, r.n, 200, "GET", takenAt, "")
			panicsOnce(t, 1, "redfish")
			tried(t, addr, systemsAt)
			servingAgain(t, addr)
			if f := r.n.Validity().Failures; len(f) != 1 {
				t.Fatalf("the failures are %+v, want the one panic", f)
			}
			if e := slotOf(t, r.n, id); e.State != "pending" {
				t.Fatalf("the entry after a restart is %s, want pending", e.State)
			}
			if got := adminWant(t, r.n, 200, "GET", takenAt, ""); got != kept {
				t.Errorf("the snapshot kept after a restart is\n%s\nwant\n%s", got, kept)
			}
			advancedBy(t, r.n, "5m")
			if e := slotOf(t, r.n, id); e.State != "fired" || scaleOf(t, r.n) != 6 {
				t.Errorf("the entry after a restart is %s and the scale %v, want fired and 6", e.State, scaleOf(t, r.n))
			}
		})
	}
}

func TestScheduleBaseClock(t *testing.T) {
	{
		t.Run("an entry falls due when the base clock reaches it, with no advance of the operator's", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			fired := make(chan struct{}, 4)
			faulting(t, func(_ int, unit string) {
				if unit == "scheduled" {
					fired <- struct{}{}
				}
			})
			id := scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			r.clk.Advance(59 * time.Second)
			if e := slotOf(t, r.n, id); e.State != "pending" {
				t.Fatalf("the entry a second before its time is %s, want pending", e.State)
			}
			r.clk.Advance(time.Second)
			nodetest.Within(t, fired)
			if e := slotOf(t, r.n, id); e.State != "fired" || e.Status != 200 || scaleOf(t, r.n) != 2 {
				t.Errorf("the entry at its time is %+v and the scale %v, want fired, answered 200, and 2", e, scaleOf(t, r.n))
			}
		})
	}
}

func TestScheduleBaseOrder(t *testing.T) {
	{
		t.Run("entries that fall due together by the base clock fire in due order", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			fired := make(chan struct{}, 4)
			faulting(t, func(_ int, unit string) {
				if unit == "scheduled" {
					fired <- struct{}{}
				}
			})
			scheduled(t, r.n, "5m", "clock-scale", scaleAct(2))
			scheduled(t, r.n, "2m", "clock-scale", scaleAct(3))
			r.clk.Advance(10 * time.Minute)
			nodetest.Within(t, fired)
			nodetest.Within(t, fired)
			if got := scaleOf(t, r.n); got != 2 {
				t.Errorf("the scale is %v, want 2: the entry due last fired last", got)
			}
		})
	}
}

func TestScheduleActPanics(t *testing.T) {
	{
		t.Run("an act that panics is the node's crash and a failed entry, and later ones still fire", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			addr := r.n.RedfishAddr().String()
			bad := scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			after := scheduled(t, r.n, "2m", "clock-scale", scaleAct(3))
			// The advance is the second call into the operator listener since the hook, and the first entry's act the third.
			panicsAfter(t, 1, "admin", 1)
			advancedBy(t, r.n, "3m")
			servingAgain(t, addr)
			if e := slotOf(t, r.n, bad); e.State != "failed" || e.Status != 500 {
				t.Errorf("the entry whose act panicked is %+v, want failed with 500", e)
			}
			if e := slotOf(t, r.n, after); e.State != "fired" || scaleOf(t, r.n) != 3 {
				t.Errorf("the entry after it is %s and the scale %v, want fired and 3", e.State, scaleOf(t, r.n))
			}
			if f := r.n.Validity().Failures; len(f) != 1 || f[0].Kind != operator.KindPanic || f[0].Unit != "admin" {
				t.Errorf("the failures are %+v, want the one panic of the admin unit", f)
			}
		})
	}
}
