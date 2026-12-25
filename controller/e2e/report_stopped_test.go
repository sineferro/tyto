// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"maps"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
)

// A controller whose report refresh stopped serves its entries as they stood, values and Timestamps alike, with nothing
// to mark them stale, while the machine moves on; a resume takes the first refresh due after it, never one it missed.
func TestReportsStopped(t *testing.T) {
	t.Run("a stop holds the refreshes taken before it, read or not, and a resume on a refresh's tick misses it",
		func(t *testing.T) {
			f := newFeed()
			sim, r := rebooting(t, f)
			for n := 1; n <= 8; n++ {
				f.tick(n)
			}
			testkit.Must(t, sim.StopReports(true))
			held := map[string]reading{"rpt.temp": {f.seen[6][temp], tickAt(6)}, "rpt.out": {f.seen[4][out], tickAt(4)},
				"rpt.rating": {f.seen[7][rating], tickAt(7)}}
			for n := 9; n <= 14; n++ {
				f.tick(n)
			}
			if got := readAll(t, r); !maps.Equal(got, held) {
				t.Errorf("stopped at tick 8, the entries read %+v, want the refreshes due by then, %+v", got, held)
			}
			testkit.Must(t, sim.StopReports(false))
			if got := readAll(t, r); !maps.Equal(got, held) {
				t.Errorf("resumed at tick 14, the entries read %+v, want the %+v they held: tick 14's refresh is missed", got,
					held)
			}
			for n := 15; n <= 19; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.out"); v != f.seen[19][out] || !at.Equal(tickAt(19)) {
				t.Errorf("after the resume the output entry reads %+v at %v, want tick 19's %+v", v, at, f.seen[19][out])
			}
		})
	for name, end := range map[string]func(*testing.T, *controller.Sim, controller.Durable){
		"a reset's boot": func(_ *testing.T, sim *controller.Sim, _ controller.Durable) { sim.Reset() },
		"a restore":      func(t *testing.T, sim *controller.Sim, d controller.Durable) { testkit.Must(t, sim.Restore(d)) },
	} {
		t.Run(name+" ends a stop", func(t *testing.T) {
			f := newFeed()
			sim, r := rebooting(t, f)
			f.tick(1)
			saved := sim.Save()
			testkit.Must(t, sim.StopReports(true))
			end(t, sim, saved)
			for n := 2; n <= 36; n++ {
				f.tick(n)
			}
			if _, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(36)) {
				t.Errorf("after %s the temperature entry stands at %v, want it refreshed at tick 36", name, at)
			}
		})
	}
	t.Run("a controller that holds no entry has no refresh to stop", func(t *testing.T) {
		f := newFeed()
		empty, err := controller.NewReports(f.m, f.clk, nil)
		testkit.Must(t, err)
		for what, opts := range map[string][]controller.Option{"no reports": nil,
			"reports of no entry": {controller.WithReports(empty)}} {
			sim, err := controller.New(writeTree(), direct, f.m, f.clk, opts...)
			testkit.Must(t, err)
			for _, stop := range []bool{true, false} {
				if err := sim.StopReports(stop); !errors.Is(err, controller.ErrNoReports) {
					t.Errorf("a controller of %s answered a stop %v with %v, want ErrNoReports", what, stop, err)
				}
			}
		}
	})
}
