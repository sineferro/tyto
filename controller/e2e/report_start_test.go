// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// A controller started from a capture serves each report entry as the capture shows it, value and Timestamp, until the
// entry's next refresh: the unit was serving it then. An entry the capture shows no value of, or shows stamped after
// the controller's clock, starts from its quantity as of its last refresh.
func TestReportsStartAsCaptured(t *testing.T) {
	captured := entries(t)[0] // rpt.temp, captured off the whole second; it refreshes first at tick 1
	refreshed := func(f *feed) reading { return reading{f.seen[1][temp], tickAt(1)} }
	for _, c := range []struct {
		name  string
		held  machine.Value
		at    time.Time
		start func(f *feed) reading
	}{
		{"a captured value its quantity has moved from", ok("38"), captured.Captured,
			func(*feed) reading { return reading{ok("38"), captured.Captured} }},
		{"no captured value", machine.Value{}, captured.Captured,
			func(f *feed) reading { return reading{f.seen[0][temp], tickAt(-4)} }},
		{"a captured stamp after the controller's clock", ok("38"), tickAt(1),
			func(f *feed) reading { return reading{f.seen[0][temp], tickAt(-4)} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFeed()
			e := captured
			e.Held, e.Captured = c.held, c.at
			r, err := controller.NewReports(f.m, f.clk, []controller.Entry{e})
			testkit.Must(t, err)
			for _, want := range []func(*feed) reading{c.start, refreshed} {
				v, at, _ := r.Read(e.ID)
				if got := (reading{v, at}); got != want(f) {
					t.Errorf("at %v the entry reads %+v, want %+v", f.clk.Now(), got, want(f))
				}
				f.tick(1)
			}
		})
	}
	t.Run("an entry still as captured is restored as it was", func(t *testing.T) {
		f := newFeed()
		e := captured
		e.Held = ok("38")
		start := func() (*controller.Sim, *controller.Reports) {
			r, err := controller.NewReports(f.m, f.clk, []controller.Entry{e})
			testkit.Must(t, err)
			sim, err := controller.New(writeTree(), direct, f.m, f.clk, controller.WithReports(r))
			testkit.Must(t, err)
			return sim, r
		}
		sim, _ := start()
		e.Held = machine.Value{}
		other, r := start()
		testkit.Must(t, other.Restore(sim.Save()))
		if v, at, _ := r.Read(e.ID); (reading{v, at}) != (reading{ok("38"), captured.Captured}) {
			t.Errorf("restored, the entry reads %+v at %v, want the captured %+v at %v", v, at, ok("38"), captured.Captured)
		}
	})
}
