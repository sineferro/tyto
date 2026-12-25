// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// deferredOrder is a world whose controller has deferred the boot order b, a until a DC cycle.
func deferredOrder(t *testing.T, reports string) *world {
	t.Helper()
	r := rule("boot-order", platform.DesyncDeferred)
	r.Reports = reports
	w := worldOf(t, "s", r)
	w.arm("boot-order", 1)
	if res := w.write("b", "a"); res.Outcome != machine.Applied || w.order() != orderAB {
		t.Fatalf("the deferred write answered %+v and left %s", res, w.order())
	}
	return w
}

// A deferred effect lands at its event, in order with every other write, whoever looks or does not.
func TestDesyncLandsEagerly(t *testing.T) {
	t.Run("not without its event, however many batches pass", func(t *testing.T) {
		w := deferredOrder(t, "")
		for i := range 5000 {
			w.operate(machine.Stage{Computer: "host", Settings: map[string]string{"n": strconv.Itoa(i)}})
		}
		w.b.View()
		if rep := w.b.Report(); w.order() != orderAB || len(rep.Deferred) != 1 {
			t.Fatalf("order %s, deferred %d after batches past the history, want it still waiting", w.order(),
				len(rep.Deferred))
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if w.order() != orderBA {
			t.Errorf("order %s after the cycle, want the write landed", w.order())
		}
	})
	t.Run("whole, to a reader beside the writer: the controller shows what it asked until the truth holds it",
		func(t *testing.T) {
			w := deferredOrder(t, platform.ReportsAsked)
			var shows []string
			w.core.Hook("peer", watcher{func() {
				v, _ := w.b.View().Value(hostOrder)
				shows = append(shows, v.Text)
				if rep := w.b.Report(); len(rep.Deferred) != 1 || len(rep.Differs) != 1 {
					t.Errorf("report %+v before the landing is the truth, want the write still deferred", rep)
				}
			}})
			w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
			if len(shows) == 0 || slices.ContainsFunc(shows, func(s string) bool { return s != orderBA }) {
				t.Errorf("the controller showed %v as the write landed, want %s throughout", shows, orderBA)
			}
		})
	t.Run("before a later write of the operator's", func(t *testing.T) {
		w := deferredOrder(t, "")
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		w.operate(machine.BootOrder{Computer: "host", Entries: []string{"c"}})
		w.b.View()
		if got := w.order(); got != `["c"]` {
			t.Errorf("order %s, want the operator's later write to stand", got)
		}
	})
	t.Run("before anyone looks: the machine holds it, and so does every other reader", func(t *testing.T) {
		w := deferredOrder(t, "")
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if got := w.order(); got != orderBA {
			t.Errorf("the machine holds %s after the cycle, before any look, want the write landed", got)
		}
		if len(w.b.Report().Deferred) != 0 {
			t.Error("the effect is still listed as deferred")
		}
	})
	t.Run("as a power-on the controller deferred, which is itself an event", func(t *testing.T) {
		w := worldOf(t, "s", rule("power-on", platform.DesyncDeferred), asked(rule("boot-order", platform.DesyncDeferred)))
		w.operate(machine.Power{Computer: "host", Op: machine.Off})
		w.clk.Advance(time.Minute)
		w.arm("boot-order", 1)
		w.write("b", "a")
		w.arm("power-on", 1)
		w.b.Do(machine.Command{From: ctl, Act: machine.Power{Computer: "host", Op: machine.On}})
		if got := w.order(); got != orderAB {
			t.Fatalf("order %s, want nothing landed yet", got)
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if got := w.order(); got != orderBA {
			t.Errorf("order %s: the landed power-on is a power-on, and the write waiting for it lands", got)
		}
	})
}

// Reading the controller's view or its report changes nothing of the machine.
func TestDesyncReadsChangeNothing(t *testing.T) {
	w := deferredOrder(t, platform.ReportsAsked)
	seq := w.core.View().Seq()
	for range 3 {
		w.b.View()
		w.b.Report()
	}
	if got := w.core.View().Seq(); got != seq || w.order() != orderAB {
		t.Errorf("reads moved the machine from %d to %d, order %s", seq, got, w.order())
	}
}

// A write of the controller's that the machine takes ends what the controller believed of each key it sets, changed or
// not, and supersedes an older deferred write to the same key.
func TestDesyncWriteTaken(t *testing.T) {
	t.Run("a write the machine already holds ends a stale belief", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		w.arm("boot-order", 1)
		w.write("b", "a")
		seq := w.core.View().Seq()
		w.write("a", "b")
		if w.core.View().Seq() != seq {
			t.Fatal("a write of the held order changed the machine")
		}
		if v, _ := w.b.View().Value(hostOrder); v.Text != orderAB || len(w.b.Report().Differs) != 0 {
			t.Errorf("the controller shows %q with differs %+v, want the order it wrote last", v.Text, w.b.Report().Differs)
		}
	})
	t.Run("a later write supersedes an older deferred one to its key", func(t *testing.T) {
		w := deferredOrder(t, platform.ReportsAsked)
		w.write("c")
		if rep := w.b.Report(); len(rep.Deferred) != 0 || len(rep.Differs) != 0 {
			t.Errorf("report %+v, want the older deferred write gone and nothing believed otherwise", rep)
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if got := w.order(); got != `["c"]` {
			t.Errorf("order %s after the cycle, want the later write to stand", got)
		}
	})
	t.Run("a write to another key leaves it", func(t *testing.T) {
		w := deferredOrder(t, platform.ReportsAsked)
		w.b.Do(machine.Command{From: ctl, Act: machine.Media{Computer: "host", Slot: "cd", Image: "x"}})
		if rep := w.b.Report(); len(rep.Deferred) != 1 || len(rep.Differs) != 1 {
			t.Errorf("report %+v, want the deferred write and its belief kept", rep)
		}
	})
	t.Run("two deferred writes land in the order they were accepted", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 2)
		w.write("b", "a")
		w.write("c")
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if got := w.order(); got != `["c"]` || len(w.b.Report().Deferred) != 0 {
			t.Errorf("order %s, want both landed in the order they were accepted", got)
		}
	})
	t.Run("a landing does not supersede a newer deferred write to its key, nor what it made the controller believe",
		func(t *testing.T) {
			override := asked(rule("boot-override", platform.DesyncDeferred))
			override.Until = "host-reset"
			w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDeferred)), override)
			w.arm("boot-order", 1)
			w.arm("boot-override", 1)
			w.write("b", "a")
			w.b.Do(machine.Command{From: ctl, Act: machine.Boot{Computer: "host", Target: "Pxe", Order: []string{"c"}}})
			w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
			if got := w.order(); got != orderBA || len(w.b.Report().Deferred) != 1 {
				t.Fatalf("order %s, deferred %+v; want the older landed and the newer kept", got, w.b.Report().Deferred)
			}
			if v, _ := w.b.View().Value(hostOrder); v.Text != `["c"]` {
				t.Errorf("the controller shows %q, want the order of the newer write it still believes", v.Text)
			}
			w.clk.Advance(time.Minute)
			w.operate(machine.Reset{Target: "host", Class: machine.HostReset})
			if got := w.order(); got != `["c"]` {
				t.Errorf("order %s after the host reset, want the newer write landed", got)
			}
		})
	t.Run("a write after a landing supersedes a deferred write to its key", func(t *testing.T) {
		override := rule("boot-override", platform.DesyncDeferred)
		override.Until = "host-reset"
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred), override)
		w.arm("boot-order", 1)
		w.arm("boot-override", 1)
		w.write("b", "a")
		w.b.Do(machine.Command{From: ctl, Act: machine.Boot{Computer: "host", Target: "Pxe", Order: []string{"c"}}})
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		w.write("z")
		w.clk.Advance(time.Minute)
		w.operate(machine.Reset{Target: "host", Class: machine.HostReset})
		if got := w.order(); got != `["z"]` || len(w.b.Report().Deferred) != 0 {
			t.Errorf("order %s, want the later write to stand over the deferred one it superseded", got)
		}
	})
	t.Run("a write of the operator's leaves the controller's belief", func(t *testing.T) {
		w := deferredOrder(t, platform.ReportsAsked)
		w.operate(machine.BootOrder{Computer: "host", Entries: []string{"c"}})
		if v, _ := w.b.View().Value(hostOrder); v.Text != orderBA {
			t.Errorf("the controller shows %q, want what it was asked", v.Text)
		}
	})
	t.Run("a belief the machine comes to hold is one no longer", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		w.arm("boot-order", 1)
		w.write("b", "a")
		w.operate(machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}})
		w.operate(machine.BootOrder{Computer: "host", Entries: []string{"c"}})
		if v, _ := w.b.View().Value(hostOrder); v.Text != `["c"]` {
			t.Errorf("the controller shows %q, want the truth once it had held the belief", v.Text)
		}
	})
}

// A landing the machine refuses is kept in the report, with the machine's outcome.
func TestDesyncLandingRefused(t *testing.T) {
	w := worldOf(t, "s", asked(rule("media", platform.DesyncDeferred)))
	w.arm("media", 1)
	if res := w.b.Do(machine.Command{From: ctl, Act: machine.Media{Computer: "host", Slot: "late", Image: "x"}}); res.Outcome !=
		machine.Applied {
		t.Fatalf("the deferred attach answered %+v", res)
	}
	for i := range 16 {
		w.operate(machine.Media{Computer: "host", Slot: "s" + strconv.Itoa(i), Image: "x"})
	}
	w.clk.Advance(time.Second)
	w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
	rep := w.b.Report()
	if len(rep.Deferred) != 0 || len(rep.Refused) != 1 || rep.Refused[0].Effect != "media" ||
		rep.Refused[0].Outcome != string(machine.Invalid) || !rep.Refused[0].At.Equal(epoch.Add(time.Second)) {
		t.Errorf("report %+v, want the landing refused and recorded at the cycle", rep)
	}
	if v, ok := w.b.View().Value(statekey.Attached("host", "late")); !ok || v.Text != "x" || len(rep.Differs) != 1 {
		t.Errorf("the controller shows %q, %v: a refused landing leaves what the controller was asked", v.Text, ok)
	}
}

// The landings refused are kept, at most 16, the latest last.
func TestDesyncRefusedBound(t *testing.T) {
	w := worldOf(t, "s", rule("media", platform.DesyncDeferred))
	w.arm("media", 0)
	round := func(from int, n int) {
		for i := range n {
			w.b.Do(machine.Command{From: ctl, Act: machine.Media{Computer: "host", Slot: "late" + strconv.Itoa(from+i),
				Image: "x"}})
		}
		for i := range 16 {
			w.operate(machine.Media{Computer: "host", Slot: "s" + strconv.Itoa(i), Image: "x"})
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		for i := range 16 {
			w.operate(machine.Media{Computer: "host", Slot: "s" + strconv.Itoa(i)})
		}
	}
	round(0, 16)
	first := w.b.Report().Refused
	round(16, 1)
	got := w.b.Report().Refused
	if len(first) != 16 || len(got) != 16 || got[0] != first[1] || got[15].ID == first[15].ID {
		t.Errorf("refused %+v after %+v, want the 16 latest", got, first)
	}
}

// What a rule reports: the truth unless it says asked.
func TestDesyncReports(t *testing.T) {
	for _, reports := range []string{"", platform.ReportsTruth} {
		w := worldOf(t, "s", func() platform.DesyncEffect {
			r := rule("boot-order", platform.DesyncDropped)
			r.Reports = reports
			return r
		}())
		w.arm("boot-order", 1)
		w.write("b", "a")
		if v, _ := w.b.View().Value(hostOrder); v.Text != orderAB || len(w.b.Report().Differs) != 0 {
			t.Errorf("reports %q: the controller shows %q, want the truth", reports, v.Text)
		}
	}
	t.Run("at most 256 differences are listed", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("settings", platform.DesyncDropped)))
		w.arm("settings", 1)
		settings := map[string]string{}
		for i := range 300 {
			settings["s"+strconv.Itoa(i)] = "x"
		}
		w.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: settings}})
		if got := len(w.b.Report().Differs); got != 256 {
			t.Errorf("%d differences listed, want 256", got)
		}
	})
}

// watcher is another controller's hook that looks on as it is told of each command the machine took.
type watcher struct{ look func() }

func (watcher) Take(machine.Command, []machine.Change, []statekey.Key, time.Time) bool { return true }

func (w watcher) Took(machine.Command, time.Time, []statekey.Key, machine.Instant, func(machine.Command) machine.Result) {
	w.look()
}

func (watcher) Shown() {}
