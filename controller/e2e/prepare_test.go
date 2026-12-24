// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
)

// storing is a controller with a value in its store, over f's feed, and its durable state in lockdown.
func storing(t *testing.T, f *feed) (*wrig, controller.Durable) {
	t.Helper()
	sim, _ := rebooting(t, f)
	w := &wrig{rig: &rig{t: t, sim: sim, clk: f.clk}, m: f.m, f: families[0]}
	w.wantDone("PATCH before the save", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.1"}`))
	d := sim.Save()
	d.Lockdown = true
	if len(d.Store) == 0 {
		t.Fatal("the saved controller keeps nothing")
	}
	return w, d
}

func TestPrepareCommit(t *testing.T) {
	t.Run("Prepare changes nothing, whether it takes the state or refuses it", func(t *testing.T) {
		f := newFeed()
		_, d := storing(t, f)
		other, _ := rebooting(t, f)
		before := other.Save()
		bad := d
		bad.Store = []controller.StoredValue{kept(sys1, host, `"h"`)}
		for what, in := range map[string]controller.Durable{"a good state": d, "a bad one": bad} {
			_, err := other.Prepare(in)
			if (what == "a good state") != (err == nil) {
				t.Errorf("Prepare of %s = %v", what, err)
			}
			if after := other.Save(); !reflect.DeepEqual(after, before) {
				t.Errorf("Prepare of %s changed the controller:\n%+v\n%+v", what, after, before)
			}
		}
	})
	t.Run("Commit lands what Restore lands", func(t *testing.T) {
		f := newFeed()
		_, d := storing(t, f)
		viaRestore, _ := rebooting(t, f)
		viaCommit, _ := rebooting(t, f)
		testkit.Must(t, viaRestore.Restore(d))
		p, err := viaCommit.Prepare(d)
		testkit.Must(t, err)
		viaCommit.Commit(p)
		got, want := viaCommit.Save(), viaRestore.Save()
		if !reflect.DeepEqual(got, want) || !got.Lockdown || !reflect.DeepEqual(got.Store, d.Store) {
			t.Errorf("Prepare then Commit left\n%+v\nwhere Restore left\n%+v\nof\n%+v", got, want, d)
		}
	})
	t.Run("a boot ends at Commit, and neither a Prepare nor a refused one ends it", func(t *testing.T) {
		f := newFeed()
		_, d := storing(t, f)
		sim, _ := rebooting(t, f)
		w := &wrig{rig: &rig{t: t, sim: sim, clk: f.clk}, m: f.m, f: families[0]}
		sim.Reset()
		bad := d
		bad.Reports = nil
		if _, err := sim.Prepare(bad); err == nil {
			t.Fatal("Prepare took a state lacking the report entries")
		}
		p, err := sim.Prepare(d)
		testkit.Must(t, err)
		w.wantNotReady("PATCH after Prepare", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.2"}`))
		sim.Commit(p)
		sim.Lockdown(false)
		w.wantDone("PATCH after Commit", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.2"}`))
	})
	t.Run("Commit lifts a boot's pause of the reports and never a halt", func(t *testing.T) {
		for _, halted := range []bool{false, true} {
			f := newFeed()
			sim, r := rebooting(t, f)
			f.tick(1)
			saved := sim.Save()
			held := readAll(t, r)
			f.clk.Advance(500 * time.Millisecond)
			sim.Reset()
			if halted {
				r.Halt()
			}
			p, err := sim.Prepare(saved)
			testkit.Must(t, err)
			for n := 2; n <= 6; n++ {
				f.tick(n)
			}
			if got := readAll(t, r); got["rpt.temp"] != held["rpt.temp"] {
				t.Errorf("halted %v: after Prepare the entry reads %+v, want it held at %+v", halted, got["rpt.temp"],
					held["rpt.temp"])
			}
			sim.Commit(p)
			for n := 7; n <= 11; n++ {
				f.tick(n)
			}
			_, at, _ := r.Read("rpt.temp")
			if refreshed := at.Equal(tickAt(11)); refreshed == halted {
				t.Errorf("halted %v: after Commit the entry is at %v, refreshed %v", halted, at, refreshed)
			}
		}
	})
}
