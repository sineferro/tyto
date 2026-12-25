// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/testing/testkit"
)

// A halted controller's reports hold what they held at the halt, however long it lasts, until the boot that follows a
// reset ends; they then take the first refresh due at or after its end.
func TestReportsHalted(t *testing.T) {
	t.Run("a halt ends with its reset's boot, and the refreshes due meanwhile stay missed", func(t *testing.T) {
		f := newFeed()
		sim, r := rebooting(t, f)
		f.tick(1)
		held := readAll(t, r)
		r.Halt()
		for n := 2; n <= 46; n++ {
			f.tick(n)
		}
		if got := readAll(t, r); got["rpt.temp"] != held["rpt.temp"] {
			t.Errorf("halted, the temperature entry reads %+v, want the %+v it held", got["rpt.temp"], held["rpt.temp"])
		}
		sim.Reset()
		for n := 47; n <= 75; n++ {
			f.tick(n)
		}
		if got := readAll(t, r); got["rpt.temp"] != held["rpt.temp"] {
			t.Errorf("booting until tick 76, the entry took a refresh: %+v", got["rpt.temp"])
		}
		f.tick(76)
		if v, at, _ := r.Read("rpt.temp"); v != f.seen[76][temp] || !at.Equal(tickAt(76)) {
			t.Errorf("at the end of the boot the entry reads %+v at %v, want the refresh due then, tick 76's %+v", v, at,
				f.seen[76][temp])
		}
	})
	t.Run("a restore lifts a boot's pause and never a halt", func(t *testing.T) {
		f := newFeed()
		sim, r := rebooting(t, f)
		f.tick(1)
		saved := sim.Save()
		held := readAll(t, r)
		r.Halt()
		testkit.Must(t, sim.Restore(saved))
		for n := 2; n <= 16; n++ {
			f.tick(n)
		}
		if got := readAll(t, r); got["rpt.temp"] != held["rpt.temp"] {
			t.Errorf("after a restore of a halted controller the entry reads %+v, want it halted at %+v", got["rpt.temp"],
				held["rpt.temp"])
		}
		sim.Reset()
		for n := 17; n <= 46; n++ {
			f.tick(n)
		}
		if _, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(46)) {
			t.Errorf("a halted controller's reset and boot left the entry at %v, want it refreshed at tick 46", at)
		}
	})
}
