// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

func media(slot int, image string) machine.Act {
	return machine.Media{Computer: "host", Slot: "s" + strconv.Itoa(slot), Image: image}
}

// together asks for acts as one, as the controller does.
func (w *world) together(acts ...machine.Act) machine.Outcome {
	return w.b.Do(machine.Command{From: ctl, Act: machine.Together{Acts: acts}}).Outcome
}

// Of several acts done together, an effect is desynced only where the machine takes what is left of them.
func TestDesyncTogether(t *testing.T) {
	const full = 16 // the media that a computer holds
	count := func(n int) func(*world) { return func(w *world) { w.arm("media", n) } }
	for name, c := range map[string]struct {
		rule platform.DesyncEffect
		arm  func(*world)
	}{
		"deferred":     {asked(rule("media", platform.DesyncDeferred)), count(1)},
		"dropped":      {asked(rule("media", platform.DesyncDropped)), count(1)},
		"by a pattern": {patterned(rule("media", platform.DesyncDropped), platform.DesyncPattern{Every: 5}), func(*world) {}},
		"beside one over the most deferred": {rule("media", platform.DesyncDeferred), func(w *world) {
			w.arm("boot-order", 0)
			for range 15 {
				w.write("b", "a")
			}
			w.arm("media", 0)
		}},
	} {
		t.Run("where the rest is refused, nothing is left of one desynced: "+name, func(t *testing.T) {
			w := worldOf(t, "s", c.rule, rule("boot-order", platform.DesyncDeferred))
			for i := range full {
				w.operate(media(i, "old"))
			}
			c.arm(w)
			before, ids := w.b.Report(), w.ids
			if got := w.together(media(0, ""), media(1, ""), media(full, "new"), media(full+1, "new")); got != machine.Invalid {
				t.Fatalf("answered %s, want it refused: a slot is still held", got)
			}
			if got := w.b.Report(); !reflect.DeepEqual(got, before) || w.ids != ids {
				t.Errorf("report %+v after %d ids, want it as before, %+v after %d", got, w.ids, before, ids)
			}
			w.b.Do(machine.Command{From: ctl, Act: media(0, "")})
			if v, ok := w.core.View().Value(statekey.Attached("host", "s0")); !ok || v.Text != "old" {
				t.Errorf("the slot holds %q: the next eject should be desynced as if none had been asked before it", v.Text)
			}
			if got := w.b.Report(); got.Overflow != 0 {
				t.Errorf("%d over the most deferred, want none of a command that was refused", got.Overflow)
			}
		})
	}
	t.Run("each spends what the one before it left of an armed entry", func(t *testing.T) {
		w := worldOf(t, "s", rule("media", platform.DesyncDropped))
		id := w.arm("media", 2)
		if got := w.together(media(0, "x"), media(1, "x"), media(2, "x")); got != machine.Applied {
			t.Fatalf("answered %s", got)
		}
		var held []bool
		for i := range 3 {
			_, ok := w.core.View().Value(statekey.Attached("host", "s"+strconv.Itoa(i)))
			held = append(held, ok)
		}
		rep := w.b.Report()
		if !reflect.DeepEqual(held, []bool{false, false, true}) || rep.Dropped != 2 || rep.Armed[0].ID != id ||
			rep.Armed[0].Applied != 2 {
			t.Errorf("the machine holds %v, report %+v; want the first two dropped by the entry", held, rep)
		}
	})
	t.Run("each is an attempt of the pattern's", func(t *testing.T) {
		w := worldOf(t, "s", patterned(rule("media", platform.DesyncDropped), platform.DesyncPattern{Every: 3, Offset: 1}))
		w.together(media(0, "x"), media(1, "x"))
		w.together(media(2, "x"), media(3, "x"), media(4, "x"))
		var dropped []int
		for i := range 5 {
			if _, ok := w.core.View().Value(statekey.Attached("host", "s"+strconv.Itoa(i))); !ok {
				dropped = append(dropped, i)
			}
		}
		if !reflect.DeepEqual(dropped, []int{1, 4}) {
			t.Errorf("attempts %v were dropped, want 1 and 4", dropped)
		}
	})
	t.Run("one over the most deferred is done, and counted", func(t *testing.T) {
		w := worldOf(t, "s", rule("media", platform.DesyncDeferred), rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 0)
		id := w.arm("media", 0)
		for range 15 {
			w.write("b", "a")
		}
		w.together(media(0, "x"), media(1, "x"))
		_, first := w.core.View().Value(statekey.Attached("host", "s0"))
		_, second := w.core.View().Value(statekey.Attached("host", "s1"))
		rep := w.b.Report()
		if first || !second || len(rep.Deferred) != 16 || rep.Overflow != 1 || rep.Armed[1].ID != id ||
			rep.Armed[1].Applied != 1 {
			t.Errorf("the machine holds the first %v and the second %v, report %+v; want the second alone, as overflow",
				first, second, rep)
		}
	})
	t.Run("a later write supersedes one deferred beside another", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 1)
		w.together(media(0, "x"), machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}})
		if rep := w.b.Report(); len(rep.Deferred) != 1 {
			t.Fatalf("report %+v, want the order deferred", rep)
		}
		w.write("c")
		if rep := w.b.Report(); len(rep.Deferred) != 0 {
			t.Errorf("report %+v, want the later order alone to stand", rep)
		}
	})
	t.Run("one deferred or dropped outlives one before it that sets the same key", func(t *testing.T) {
		for outcome, held := range map[string]int{platform.DesyncDeferred: 1, platform.DesyncDropped: 0} {
			w := worldOf(t, "s", patterned(asked(rule("media", outcome)), platform.DesyncPattern{Every: 2, Offset: 1}),
				rule("boot-order", platform.DesyncDeferred))
			w.write("b", "a")
			if got := w.together(media(0, "x"), media(0, "y"), media(1, "x")); got != machine.Applied {
				t.Fatalf("%s: answered %s", outcome, got)
			}
			shown := func(s machine.Instant) string {
				v, _ := s.Value(statekey.Attached("host", "s0"))
				return v.Text
			}
			rep := w.b.Report()
			if len(rep.Deferred) != held || shown(w.core.View()) != "x" || shown(w.b.View()) != "y" {
				t.Errorf("%s: report %+v, the machine has %q and the controller %q; want x, and y as asked last", outcome, rep,
					shown(w.core.View()), shown(w.b.View()))
			}
			w.b.Do(machine.Command{From: ctl, Act: machine.Reset{Target: "host", Class: machine.DCCycle}})
			if got, want := shown(w.core.View()), map[int]string{1: "y", 0: "x"}[held]; got != want || shown(w.b.View()) != "y" {
				t.Errorf("%s: after the event the machine has %q and the controller %q, want %q and y", outcome, got,
					shown(w.b.View()), want)
			}
		}
	})
	t.Run("one deferred is superseded by one after it that sets the same key", func(t *testing.T) {
		w := worldOf(t, "s", patterned(asked(rule("media", platform.DesyncDeferred)),
			platform.DesyncPattern{Every: 3, Offset: 1}))
		w.together(media(0, "x"), media(0, "y"), media(0, "z"))
		v, _ := w.b.View().Value(statekey.Attached("host", "s0"))
		if rep := w.b.Report(); len(rep.Deferred) != 0 || v.Text != "z" {
			t.Errorf("report %+v, the controller has %q, want the last alone to stand", rep, v.Text)
		}
	})
	t.Run("one deferred after another deferred is superseded by a later command", func(t *testing.T) {
		w := worldOf(t, "s", rule("media", platform.DesyncDeferred))
		w.arm("media", 2)
		w.together(media(0, "x"), media(1, "x"))
		w.b.Do(machine.Command{From: ctl, Act: media(1, "y")})
		if rep := w.b.Report(); len(rep.Deferred) != 1 || rep.Deferred[0].ID != 2 {
			t.Errorf("report %+v, want the first alone to wait", rep)
		}
	})
	t.Run("one deferred outlives one before it that comes after another's landing", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred),
			patterned(rule("media", platform.DesyncDeferred), platform.DesyncPattern{Every: 2, Offset: 1}))
		w.arm("boot-order", 1)
		w.write("b", "a")
		w.together(machine.Reset{Target: "host", Class: machine.DCCycle}, media(0, "x"), media(0, "y"))
		if rep := w.b.Report(); w.order() != orderBA || len(rep.Deferred) != 1 || rep.Deferred[0].Effect != "media" {
			t.Errorf("order %s, report %+v; want the order landed and the image to wait", w.order(), rep)
		}
	})
	t.Run("one deferred until another before it waits for the next", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 1)
		cycle := machine.Reset{Target: "host", Class: machine.DCCycle}
		w.together(cycle, machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}})
		if rep := w.b.Report(); w.order() == orderBA || len(rep.Deferred) != 1 {
			t.Errorf("order %s, report %+v; want the write to wait", w.order(), rep)
		}
		w.b.Do(machine.Command{From: ctl, Act: cycle})
		if rep := w.b.Report(); w.order() != orderBA || len(rep.Deferred) != 0 {
			t.Errorf("order %s, report %+v; want the write landed at the next cycle", w.order(), rep)
		}
	})
	t.Run("one deferred until another of them lands at it", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 1)
		if got := w.together(machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}},
			machine.Reset{Target: "host", Class: machine.DCCycle}); got != machine.Applied {
			t.Fatalf("answered %s", got)
		}
		if rep := w.b.Report(); w.order() != orderBA || len(rep.Deferred) != 0 || rep.Armed[0].Applied != 1 {
			t.Errorf("order %s, report %+v; want the write landed at the cycle", w.order(), rep)
		}
	})
}

// A report reads beside the machine's writer what a command spends.
func TestDesyncReportBesideWrites(t *testing.T) {
	w := worldOf(t, "s", rule("media", platform.DesyncDropped))
	w.arm("media", 0)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				w.b.Report()
			}
		}
	}()
	for range 200 {
		w.together(media(0, "x"), media(1, "x"))
	}
	close(stop)
	<-stopped
	if got := w.b.Report(); got.Dropped != 400 || got.Armed[0].Applied != 400 {
		t.Errorf("report %+v, want 400 dropped by the entry", got)
	}
}

// between runs f once between a hook's answer and its commit, where an operator's request can fall.
type between struct {
	*belief.Machine
	f func()
}

func (h *between) Take(asked []machine.Asked, at time.Time) ([]int, func()) {
	declined, commit := h.Machine.Take(asked, at)
	return declined, func() {
		f := h.f
		h.f = func() {}
		f()
		commit()
	}
}

// Clearing the history while a command is taken clears what that command adds to it too.
func TestDesyncClearedInCommand(t *testing.T) {
	w := worldOf(t, "s", patterned(rule("media", platform.DesyncDropped), platform.DesyncPattern{Every: 2, Offset: 1}),
		rule("boot-order", platform.DesyncDeferred))
	h := &between{w.b, func() {}}
	w.core.Hook("ctl", h)
	w.b.Do(machine.Command{From: ctl, Act: media(0, "x")})
	w.arm("boot-order", 0)
	for range 16 {
		w.write("b", "a")
	}
	h.f = w.b.ClearAll
	w.together(media(1, "x"), machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}})
	if _, ok := w.core.View().Value(statekey.Attached("host", "s1")); ok {
		t.Fatal("the second attempt was done, want it dropped")
	}
	if got := w.b.Report(); got.Dropped != 0 || got.Overflow != 0 {
		t.Errorf("%d dropped and %d over the most deferred, want none after the clear", got.Dropped, got.Overflow)
	}
	w.b.Do(machine.Command{From: ctl, Act: media(2, "x")})
	if _, ok := w.core.View().Value(statekey.Attached("host", "s2")); !ok {
		t.Error("the first attempt after the clear was dropped, want the pattern begun again")
	}
}
