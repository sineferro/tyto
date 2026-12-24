// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// rebooting is a modelled controller over f's feed, holding the feed's report entries.
func rebooting(t *testing.T, f *feed) (*controller.Sim, *controller.Reports) {
	t.Helper()
	r := f.reports(t)
	sim, err := controller.New(writeTree(), direct, f.m, f.clk, controller.WithWrites(writesWith(formsA, &recBinder{})),
		controller.WithBootTime("bmc", bootPause), controller.WithReports(r))
	if err != nil {
		t.Fatal(err)
	}
	return sim, r
}

func TestReportsThroughReboot(t *testing.T) {
	for name, reboot := range map[string]func(*controller.Sim){"a reset": (*controller.Sim).Reset,
		"a factory default": (*controller.Sim).FactoryDefault} {
		t.Run(name+" misses every refresh due while the controller boots, and takes the first after", func(t *testing.T) {
			f := newFeed()
			sim, r := rebooting(t, f)
			start := readAll(t, r)
			f.clk.Advance(500 * time.Millisecond)
			reboot(sim)
			for n := 1; n <= 26; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.temp"); v != start["rpt.temp"].v || !at.Equal(start["rpt.temp"].at) {
				t.Errorf("booting until 30.5 s, the entry took a refresh: %+v at %v", v, at)
			}
			for n := 27; n <= 31; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.temp"); v != f.seen[31][temp] || !at.Equal(tickAt(31)) {
				t.Errorf("once booted the entry reads %+v at %v, want tick 31's %+v", v, at, f.seen[31][temp])
			}
		})
	}
	t.Run("a controller continuing one that boots misses the refreshes due until that boot ends", func(t *testing.T) {
		f := newFeed()
		sim, _ := rebooting(t, f)
		next, r := rebooting(t, f)
		start := readAll(t, r)
		f.clk.Advance(500 * time.Millisecond)
		sim.Reset()
		next.Continue(sim)
		for n := 1; n <= 26; n++ {
			f.tick(n)
		}
		if v, at, _ := r.Read("rpt.temp"); v != start["rpt.temp"].v || !at.Equal(start["rpt.temp"].at) {
			t.Errorf("continuing a boot until 30.5 s, the entry took a refresh: %+v at %v", v, at)
		}
		for n := 27; n <= 31; n++ {
			f.tick(n)
		}
		if v, at, _ := r.Read("rpt.temp"); v != f.seen[31][temp] || !at.Equal(tickAt(31)) {
			t.Errorf("once booted the entry reads %+v at %v, want tick 31's %+v", v, at, f.seen[31][temp])
		}
	})
	t.Run("a restore keeps its entries over the history it replaced, and refreshes from the next one due",
		func(t *testing.T) {
			f := newFeed()
			sim, r := rebooting(t, f)
			f.tick(1)
			saved := sim.Save()
			for n := 2; n <= 7; n++ {
				f.tick(n)
			}
			testkit.Must(t, sim.Restore(saved))
			if v, at, _ := r.Read("rpt.temp"); v != f.seen[1][temp] || !at.Equal(tickAt(1)) {
				t.Errorf("restored, the entry reads %+v at %v, want tick 1's %+v", v, at, f.seen[1][temp])
			}
			for n := 8; n <= 11; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.temp"); v != f.seen[11][temp] || !at.Equal(tickAt(11)) {
				t.Errorf("after the restore the entry reads %+v at %v, want tick 11's %+v", v, at, f.seen[11][temp])
			}
		})
	t.Run("a restore ends a boot; Prepare checks without ending it", func(t *testing.T) {
		f := newFeed()
		sim, r := rebooting(t, f)
		saved := sim.Save()
		bad := saved
		bad.Reports = nil
		f.clk.Advance(500 * time.Millisecond)
		sim.Reset()
		if _, err := sim.Prepare(bad); err == nil {
			t.Error("Prepare took a state lacking the report entries")
		}
		if _, err := sim.Prepare(saved); err != nil {
			t.Errorf("Prepare refused a saved state: %v", err)
		}
		for n := 1; n <= 6; n++ {
			f.tick(n)
		}
		if _, at, _ := r.Read("rpt.temp"); at.Equal(tickAt(6)) {
			t.Error("Prepare ended the boot: the entry refreshed at tick 6")
		}
		testkit.Must(t, sim.Restore(saved))
		for n := 7; n <= 11; n++ {
			f.tick(n)
		}
		if _, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(11)) {
			t.Errorf("restored mid-boot, the entry refreshed at %v, want tick 11: a restored controller is ready", at)
		}
	})
}

func TestSnapshotJoinsReports(t *testing.T) {
	t.Run("a saved controller holds each report entry as of its last refresh, and a restore brings it back",
		func(t *testing.T) {
			f := newFeed()
			sim, _ := rebooting(t, f)
			f.tick(1)
			f.tick(2)
			saved := sim.Save()
			want := map[string]controller.ReportValue{}
			for _, h := range saved.Reports {
				want[h.ID] = h
			}
			if got := want["rpt.temp"]; len(saved.Reports) != 3 || got.Value != ok("41") || !got.At.Equal(tickAt(1)) {
				t.Fatalf("saved report entries %+v, want three, the temperature 41 at tick 1", saved.Reports)
			}
			sim2, r2 := rebooting(t, f)
			if v, _, _ := r2.Read("rpt.temp"); v != ok("42") {
				t.Fatalf("a fresh controller's temperature entry = %+v, want the present 42", v)
			}
			if err := sim2.Restore(saved); err != nil {
				t.Fatalf("restore: %v", err)
			}
			for id, h := range want {
				if v, at, _ := r2.Read(id); v != h.Value || !at.Equal(h.At) {
					t.Errorf("restored %s = %+v at %v, want %+v at %v", id, v, at, h.Value, h.At)
				}
			}
		})
	t.Run("a restore refused for its store or for an entry no report holds leaves the entries and the store as they were",
		func(t *testing.T) {
			f := newFeed()
			sim, r := rebooting(t, f)
			w := &wrig{rig: &rig{t: t, sim: sim, clk: f.clk}, m: f.m, f: families[0]}
			w.wantDone("PATCH before the restore", w.write("PATCH", syslog, `{"SyslogServer":"192.0.2.1"}`))
			before := readAll(t, r)
			temp99 := controller.ReportValue{ID: "rpt.temp", Value: ok("99"), At: tickAt(0)}
			for what, bad := range map[string]controller.Durable{
				"a bad store": {Store: []controller.StoredValue{kept(sys1, host, `"h"`)},
					Reports: []controller.ReportValue{temp99}},
				"an unknown entry": {Store: []controller.StoredValue{kept(syslog, "/SyslogServer", `"192.0.2.7"`)},
					Reports: []controller.ReportValue{temp99, {ID: "rpt.none", Value: ok("1"), At: tickAt(0)}}},
			} {
				wantDurable(t, sim.Restore(bad), "restore of %s", what)
				if after := readAll(t, r); after["rpt.temp"] != before["rpt.temp"] {
					t.Errorf("after a refused restore of %s the temperature entry = %+v, want %+v", what, after["rpt.temp"],
						before["rpt.temp"])
				}
				w.wantStore("after a refused restore of "+what, kept(syslog, "/SyslogServer", `"192.0.2.1"`))
			}
		})
}

func TestRestoredReports(t *testing.T) {
	build := func(f *feed, opts ...controller.Option) *controller.Sim {
		sim, err := controller.New(writeTree(), direct, f.m, f.clk, append([]controller.Option{
			controller.WithReports(f.reports(t))}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return sim
	}
	f := newFeed()
	f.tick(1)
	f.tick(2)
	sim := build(f, controller.WithWrites(writesWith(formsA, &recBinder{})), controller.WithBootTime("bmc", 0))
	saved := sim.Save()
	t.Run("entries are saved in id order", func(t *testing.T) {
		for range 20 {
			ids := []string{}
			for _, h := range sim.Save().Reports {
				ids = append(ids, h.ID)
			}
			if !slices.IsSorted(ids) || len(ids) != 3 {
				t.Fatalf("saved entries %q, want the three in id order", ids)
			}
		}
	})
	with := func(change func([]controller.ReportValue) []controller.ReportValue) controller.Durable {
		d := saved
		d.Reports = change(slices.Clone(saved.Reports))
		return d
	}
	for what, d := range map[string]controller.Durable{
		"no entries":      with(func([]controller.ReportValue) []controller.ReportValue { return nil }),
		"two of three":    with(func(hs []controller.ReportValue) []controller.ReportValue { return hs[1:] }),
		"an entry twice":  with(func(hs []controller.ReportValue) []controller.ReportValue { return append(hs[1:], hs[1]) }),
		"one entry twice": with(func(hs []controller.ReportValue) []controller.ReportValue { return append(hs, hs[0]) }),
		"an unknown validity": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].Value.Validity = "bogus"
			return hs
		}),
		"text not UTF-8": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].Value.Text = "\xff"
			return hs
		}),
		"no instant": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].At = time.Time{}
			return hs
		}),
		"an instant off its phase": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].At = hs[0].At.Add(-time.Second)
			return hs
		}),
		"an instant before its capture": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].At = time.Date(2025, 12, 31, 23, 59, 56, 0, time.UTC)
			return hs
		}),
		"text over the cap": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].Value.Text = strings.Repeat("9", 4<<10+1)
			return hs
		}),
		"an instant within a second": with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].At = hs[0].At.Add(-time.Millisecond)
			return hs
		}),
	} {
		wantDurable(t, sim.Restore(d), "restore of %s", what)
	}
	moved := with(func(hs []controller.ReportValue) []controller.ReportValue {
		hs[0].Value, hs[0].At = machine.Value{Validity: machine.Absent}, hs[0].At.Add(-5*time.Second)
		hs[1].Value.Text = strings.Repeat("9", 4<<10)
		hs[2].At = time.Date(2025, 12, 31, 22, 0, 3, 0, time.UTC)
		return hs
	})
	if err := sim.Restore(moved); err != nil {
		t.Fatalf("restore of every entry, one an interval earlier = %v", err)
	}
	if got := sim.Save().Reports; !slices.Equal(got, moved.Reports) {
		t.Errorf("after the restore the entries are %+v, want %+v", got, moved.Reports)
	}
	t.Run("an entry dated after now, as a clock that was ahead left it, holds until the next refresh of now", func(t *testing.T) {
		g := newFeed()
		g.tick(1)
		g.tick(2)
		behind := build(g, controller.WithWrites(writesWith(formsA, &recBinder{})), controller.WithBootTime("bmc", 0))
		ahead := with(func(hs []controller.ReportValue) []controller.ReportValue {
			hs[0].At = hs[0].At.Add(time.Hour)
			return hs
		})
		if err := behind.Restore(ahead); err != nil {
			t.Fatalf("restore of an entry an hour ahead = %v", err)
		}
		if got := behind.Save().Reports; !slices.Equal(got, ahead.Reports) {
			t.Errorf("after the restore the entries are %+v, want %+v as saved", got, ahead.Reports)
		}
		g.tick(8)
		if got := behind.Save().Reports[0].At; got.After(g.clk.Now()) || !got.After(tickAt(2)) {
			t.Errorf("the entry is dated %v after the next refreshes, want refreshed by %v", got, g.clk.Now())
		}
	})
	t.Run("a batch at the instant of the last refresh never dates an entry back", func(t *testing.T) {
		g := newFeed()
		r := g.reports(t)
		g.clk.Advance(tickAt(6).Sub(g.clk.Now()))
		if at := readAll(t, r)["rpt.temp"].at; !at.Equal(tickAt(6)) {
			t.Fatalf("the entry is dated %v, want the refresh at %v", at, tickAt(6))
		}
		g.m.Publish(ticked, machine.Change{Key: statekey.UnitPower, Value: ok(statekey.ACOff)})
		if got := readAll(t, r)["rpt.temp"].at; !got.Equal(tickAt(6)) {
			t.Errorf("after a batch of the same instant the entry is dated %v, want %v", got, tickAt(6))
		}
	})
	t.Run("a controller holding reports alone restores its own save and nothing more", func(t *testing.T) {
		alone := build(f)
		d := alone.Save()
		if len(d.Reports) != 3 {
			t.Fatalf("a reports-only controller saved %+v, want its three entries", d)
		}
		if err := alone.Restore(d); err != nil {
			t.Errorf("a reports-only controller's restore of its own save = %v", err)
		}
		d.Lockdown = true
		wantDurable(t, alone.Restore(d), "a reports-only controller's restore of a lockdown")
	})
}
