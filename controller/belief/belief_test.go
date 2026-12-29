// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

func TestDesync(t *testing.T) {
	t.Run("T-MODEL-376", func(t *testing.T) {
		w := worldOf(t, "s", rule("power-on", platform.DesyncDropped))
		w.operate(machine.Power{Computer: "host", Op: machine.Off})
		w.clk.Advance(time.Minute)
		if v, _ := w.core.View().Value(hostPower); v.Text != statekey.PowerOff {
			t.Fatalf("the host is %q, want it off", v.Text)
		}
		id := w.arm("power-on", 1)
		on := machine.Command{From: ctl, Act: machine.Power{Computer: "host", Op: machine.On}}
		if r := w.b.Do(on); r.Outcome != machine.Applied {
			t.Fatalf("the dropped power-on answered %+v, want it applied", r)
		}
		w.clk.Advance(time.Minute)
		if v, _ := w.core.View().Value(hostPower); v.Text != statekey.PowerOff {
			t.Errorf("the host is %q after a dropped power-on, want it still off", v.Text)
		}
		rep := w.b.Report()
		if rep.Dropped != 1 || len(rep.Differs) != 0 || len(rep.Armed) != 1 || rep.Armed[0].ID != id ||
			rep.Armed[0].Applied != 1 {
			t.Errorf("report %+v, want one dropped, the armed entry applied once and no difference", rep)
		}
		if v, _ := w.b.View().Value(hostPower); v.Text != statekey.PowerOff {
			t.Errorf("the controller sees %q, want the truth", v.Text)
		}
		if r := w.b.Do(on); r.Outcome != machine.Applied {
			t.Fatalf("the second power-on answered %+v", r)
		}
		w.clk.Advance(time.Minute)
		if v, _ := w.core.View().Value(hostPower); v.Text != statekey.PowerOn {
			t.Errorf("the host is %q after the armed entry was used up, want it on", v.Text)
		}
		if rep := w.b.Report(); rep.Dropped != 1 {
			t.Errorf("dropped = %d after a power-on that took, want 1", rep.Dropped)
		}
	})

	t.Run("T-MODEL-377", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
		id := w.arm("boot-order", 1)
		if r := w.write("b", "a"); r.Outcome != machine.Applied {
			t.Fatalf("the dropped write answered %+v", r)
		}
		if got := w.order(); got != orderAB {
			t.Errorf("the machine holds %s, want it unchanged", got)
		}
		if v, ok := w.b.View().Value(hostOrder); !ok || v.Text != orderBA {
			t.Errorf("the controller shows %q, %v; want the order that was written", v.Text, ok)
		}
		rep := w.b.Report()
		if len(rep.Differs) != 1 {
			t.Fatalf("differs %+v, want the boot order alone", rep.Differs)
		}
		d := rep.Differs[0]
		if d.Key != hostOrder.String() || d.Surface != "redfish" || d.Truth == nil || *d.Truth != orderAB ||
			d.Belief == nil || *d.Belief != orderBA || d.Cause.ID != id || d.Cause.Effect != "boot-order" ||
			d.Cause.Outcome != platform.DesyncDropped || d.Cause.By != "act" || !d.Cause.At.Equal(epoch) {
			t.Errorf("difference %+v, want the written order against the held, caused by the armed entry", d)
		}
		if r := w.write("b", "a"); r.Outcome != machine.Applied || w.order() != orderBA {
			t.Errorf("the next write left %s, want it to take", w.order())
		}
		if v, _ := w.b.View().Value(hostOrder); v.Text != orderBA || len(w.b.Report().Differs) != 0 {
			t.Errorf("belief %q and differs %+v after the truth caught up, want them agreed and none", v.Text,
				w.b.Report().Differs)
		}
	})

	t.Run("T-MODEL-378", func(t *testing.T) {
		w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDeferred)))
		id := w.arm("boot-order", 1)
		if r := w.write("b", "a"); r.Outcome != machine.Applied {
			t.Fatalf("the deferred write answered %+v", r)
		}
		rep := w.b.Report()
		if len(rep.Deferred) != 1 || rep.Deferred[0].ID == 0 || rep.Deferred[0].ID == id ||
			rep.Deferred[0].Effect != "boot-order" ||
			rep.Deferred[0].Until != "dc-cycle" || !rep.Deferred[0].At.Equal(epoch) || len(rep.Differs) != 1 {
			t.Fatalf("report %+v, want one deferred write until a DC cycle and one difference", rep)
		}
		w.operate(machine.Reset{Target: "host", Class: machine.HostReset})
		w.clk.Advance(time.Minute)
		if rep := w.b.Report(); len(rep.Deferred) != 1 || w.order() != orderAB {
			t.Errorf("after a host reset: deferred %d, order %s; want it still waiting", len(rep.Deferred), w.order())
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if got := w.order(); got != orderBA {
			t.Errorf("the machine holds %s as the cycle is asked, want the written order landed with it", got)
		}
		w.clk.Advance(time.Minute)
		if v, _ := w.b.View().Value(hostOrder); v.Text != orderBA {
			t.Errorf("the controller shows %q after the cycle, want the written order", v.Text)
		}
		rep = w.b.Report()
		if w.order() != orderBA || len(rep.Deferred) != 0 || len(rep.Differs) != 0 {
			t.Errorf("after the cycle: order %s, deferred %d, differs %d; want it landed and none left", w.order(),
				len(rep.Deferred), len(rep.Differs))
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		w.clk.Advance(time.Minute)
		if got := w.order(); got != orderBA || len(w.b.Report().Deferred) != 0 {
			t.Errorf("a second cycle left %s: a landed write must not land again", got)
		}
	})

	t.Run("T-MODEL-380", func(t *testing.T) {
		t.Run("every", func(t *testing.T) {
			w := worldOf(t, "s", patterned(rule("boot-order", platform.DesyncDropped), platform.DesyncPattern{Every: 2,
				Offset: 1}))
			var got []string
			for i := 1; i <= 6; i++ {
				w.write(strconv.Itoa(i))
				got = append(got, w.order())
			}
			if want := []string{`["1"]`, `["1"]`, `["3"]`, `["3"]`, `["5"]`, `["5"]`}; !slices.Equal(got, want) {
				t.Errorf("orders %v, want attempts 2, 4 and 6 dropped: %v", got, want)
			}
		})
		t.Run("probability", func(t *testing.T) {
			run := func(seed string) []bool {
				w := worldOf(t, seed, patterned(rule("boot-order", platform.DesyncDropped),
					platform.DesyncPattern{Probability: 0.5}))
				var dropped []bool
				for i := range 48 {
					w.write(strconv.Itoa(i))
					dropped = append(dropped, w.order() != `["`+strconv.Itoa(i)+`"]`)
				}
				return dropped
			}
			a, b, other := run("one"), run("one"), run("two")
			if !slices.Equal(a, b) {
				t.Error("one seed drew two sequences, want it to repeat exactly")
			}
			if slices.Equal(a, other) {
				t.Error("two seeds drew one sequence")
			}
			if n := countTrue(a); n == 0 || n == len(a) {
				t.Errorf("%d of %d attempts dropped at probability a half, want some and not all", n, len(a))
			}
		})
		t.Run("a rule with no pattern does nothing unarmed", func(t *testing.T) {
			w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
			w.write("x")
			if got := w.order(); got != `["x"]` || w.b.Report().Dropped != 0 {
				t.Errorf("order %s: an unarmed rule without a pattern dropped a write", got)
			}
		})
	})

	t.Run("T-MODEL-381", func(t *testing.T) {
		t.Run("count", func(t *testing.T) {
			w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
			w.arm("boot-order", 2)
			var got []string
			for i := 1; i <= 4; i++ {
				w.write(strconv.Itoa(i))
				got = append(got, w.order())
			}
			if want := []string{orderAB, orderAB, `["3"]`, `["4"]`}; !slices.Equal(got, want) {
				t.Errorf("orders %v, want the first two dropped: %v", got, want)
			}
			if a := w.b.Report().Armed; len(a) != 1 || a[0].Applied != 2 || a[0].Count != 2 {
				t.Errorf("armed %+v, want it applied twice of two", a)
			}
		})
		t.Run("no limit", func(t *testing.T) {
			w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
			w.arm("boot-order", 0)
			for i := range 5 {
				w.write(strconv.Itoa(i))
			}
			if got := w.order(); got != orderAB || w.b.Report().Dropped != 5 {
				t.Errorf("order %s after five writes under no limit, want them all dropped", got)
			}
		})
		t.Run("window", func(t *testing.T) {
			w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
			if _, err := w.b.Arm(belief.Arm{Effect: "boot-order", After: time.Minute, For: time.Minute}); err != nil {
				t.Fatal(err)
			}
			var got []string
			for range 4 {
				w.write(strconv.Itoa(len(got)))
				got = append(got, w.order())
				w.clk.Advance(40 * time.Second)
			}
			// The attempts are at 0, 40, 80 and 120 seconds; the window is open from 60 to 120.
			if want := []string{`["0"]`, `["1"]`, `["1"]`, `["3"]`}; !slices.Equal(got, want) {
				t.Errorf("orders %v, want only the attempt inside the window dropped: %v", got, want)
			}
			if a := w.b.Report().Armed[0]; a.Window == nil || a.Window.After != "1m0s" || a.Window.For != "1m0s" {
				t.Errorf("armed %+v, want its window listed", a)
			}
		})
		t.Run("armed wins over a pattern", func(t *testing.T) {
			r := asked(patterned(rule("boot-order", platform.DesyncDropped), platform.DesyncPattern{Every: 1}))
			w := worldOf(t, "s", r)
			id := w.arm("boot-order", 1)
			w.write("1")
			w.write("2")
			if d := w.b.Report().Differs; len(d) != 1 || d[0].Cause.By != "pattern" || d[0].Cause.ID != 0 ||
				*d[0].Belief != `["2"]` {
				t.Fatalf("differs %+v, want the last write held by the pattern", d)
			}
			if a := w.b.Report().Armed; a[0].ID != id || a[0].Applied != 1 {
				t.Errorf("armed %+v, want the entry applied by the first attempt alone", a)
			}
		})
		t.Run("the armed entry is the cause of the attempt it took", func(t *testing.T) {
			r := asked(patterned(rule("boot-order", platform.DesyncDropped), platform.DesyncPattern{Every: 1}))
			w := worldOf(t, "s", r)
			id := w.arm("boot-order", 1)
			w.write("1")
			if d := w.b.Report().Differs; len(d) != 1 || d[0].Cause.By != "act" || d[0].Cause.ID != id {
				t.Errorf("differs %+v, want the armed entry named, though the pattern also applied", d)
			}
		})
	})

	t.Run("T-MODEL-389", func(t *testing.T) {
		w := worldOf(t, "s", rule("boot-order", platform.DesyncDeferred))
		w.arm("boot-order", 0)
		for i := range 16 {
			w.write(strconv.Itoa(i))
		}
		rep := w.b.Report()
		if len(rep.Deferred) != 16 || rep.Overflow != 0 || w.order() != orderAB {
			t.Fatalf("deferred %d, overflow %d, order %s; want 16 held and nothing forwarded", len(rep.Deferred), rep.Overflow,
				w.order())
		}
		if r := w.write("last"); r.Outcome != machine.Applied {
			t.Fatalf("the write over the bound answered %+v", r)
		}
		rep = w.b.Report()
		if len(rep.Deferred) != 0 || rep.Overflow != 1 || w.order() != `["last"]` {
			t.Errorf("deferred %d, overflow %d, order %s; want the 17th forwarded and counted, superseding the 16 held of "+
				"its key", len(rep.Deferred), rep.Overflow, w.order())
		}
	})
}

func countTrue(bs []bool) (n int) {
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// An effect the machine would refuse is refused, not desynced, and uses none of the armed entry.
func TestDesyncRefusedIsNotDropped(t *testing.T) {
	w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
	w.arm("boot-order", 1)
	if r := w.b.Do(machine.Command{From: ctl, Act: machine.BootOrder{Computer: "nowhere",
		Entries: []string{"a"}}}); r.Outcome == machine.Applied {
		t.Fatalf("a write to no computer answered %+v", r)
	}
	if rep := w.b.Report(); rep.Armed[0].Applied != 0 || rep.Dropped != 0 {
		t.Errorf("report %+v, want nothing used by a refused write", rep)
	}
	w.write("x")
	if got := w.order(); got != orderAB {
		t.Errorf("order %s: the armed entry should still have dropped the next write", got)
	}
}

// Each act the controller makes is the effect word its rule names, and an act no word names is never desynced.
func TestDesyncEffects(t *testing.T) {
	every := func() []platform.DesyncEffect {
		var rs []platform.DesyncEffect
		for _, e := range platform.DesyncEffects {
			rs = append(rs, rule(e, platform.DesyncDropped))
		}
		return rs
	}
	cases := []struct {
		name, effect string
		act          machine.Act
		off          bool // the host starts off
	}{
		{"power on", "power-on", machine.Power{Computer: "host", Op: machine.On}, true},
		{"power off", "power-off", machine.Power{Computer: "host", Op: machine.Off}, false},
		{"shutdown", "power-off", machine.Power{Computer: "host", Op: machine.Shutdown}, false},
		{"restart", "power-cycle", machine.Power{Computer: "host", Op: machine.Restart}, false},
		{"host reset", "power-cycle", machine.Reset{Target: "host", Class: machine.HostReset}, false},
		{"dc cycle", "power-cycle", machine.Reset{Target: "host", Class: machine.DCCycle}, false},
		{"boot override", "boot-override", machine.Boot{Computer: "host", Target: "Pxe", Mode: "UEFI"}, false},
		{"boot order", "boot-order", machine.BootOrder{Computer: "host", Entries: []string{"b", "a"}}, false},
		{"settings", "settings", machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootMode: "UEFI"}}, false},
		{"media", "media", machine.Media{Computer: "host", Slot: "cd", Image: "x"}, false},
		{"firmware write", "firmware-write", machine.WriteSlot{Component: "bios", Firmware: "fw", Slot: statekey.Pending,
			Version: "2.0"}, false},
		{"choice", "choice", machine.Choose{Component: "card", Choice: "mode", Slot: statekey.Pending, Value: "Plain"}, false},
		{"choices", "choice", machine.ChooseAll{Choices: []machine.Choose{{Component: "card", Choice: "mode",
			Slot: statekey.Pending, Value: "Plain"}}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := worldOf(t, "s", every()...)
			if c.off {
				w.operate(machine.Power{Computer: "host", Op: machine.Off})
				w.clk.Advance(time.Minute)
			}
			w.arm(c.effect, 1)
			seq := w.core.View().Seq()
			if r := w.b.Do(machine.Command{From: ctl, Act: c.act}); r.Outcome != machine.Applied {
				t.Fatalf("answered %+v", r)
			}
			w.clk.Advance(time.Minute)
			if w.core.View().Seq() != seq || w.b.Report().Dropped != 1 {
				t.Errorf("the machine changed or %d dropped; want the act dropped under %s", w.b.Report().Dropped, c.effect)
			}
		})
	}
	for _, c := range []struct {
		name string
		act  machine.Act
	}{
		{"a button press", machine.Power{Computer: "host", Op: machine.Button}},
		{"the controller's own reset", machine.Reset{Target: "ctl", Class: machine.ControllerReset}},
	} {
		t.Run(c.name+" is never desynced", func(t *testing.T) {
			w := worldOf(t, "s", every()...)
			for _, e := range platform.DesyncEffects {
				w.arm(e, 0)
			}
			seq := w.core.View().Seq()
			if r := w.b.Do(machine.Command{From: ctl, Act: c.act}); r.Outcome != machine.Applied {
				t.Fatalf("answered %+v", r)
			}
			w.clk.Advance(time.Minute)
			if w.core.View().Seq() == seq || w.b.Report().Dropped != 0 {
				t.Errorf("the machine did not change or %d dropped; want it forwarded", w.b.Report().Dropped)
			}
		})
	}
}

// What an entry waits for is the event that names it, for the controller's own computer.
func TestDesyncLandsAt(t *testing.T) {
	events := []struct {
		until string
		act   machine.Act
	}{
		{"host-reset", machine.Reset{Target: "host", Class: machine.HostReset}},
		{"host-reset", install("host", "bios")},
		{"dc-cycle", machine.Reset{Target: "host", Class: machine.DCCycle}},
		{"ac-cycle", machine.Reset{Target: "host", Class: machine.ACCycle}},
		{"controller-reset", machine.Reset{Target: "ctl", Class: machine.ControllerReset}},
		{"power-on", machine.Power{Computer: "host", Op: machine.On}},
	}
	for _, e := range events {
		for _, c := range events {
			t.Run(e.until+" lands at "+c.until, func(t *testing.T) {
				r := rule("boot-order", platform.DesyncDeferred)
				r.Until = e.until
				w := worldOf(t, "s", r)
				if c.until == "power-on" {
					w.operate(machine.Power{Computer: "host", Op: machine.Off})
					w.clk.Advance(time.Minute)
				}
				w.arm("boot-order", 1)
				w.write("b", "a")
				w.operate(c.act)
				if landed := w.order() == orderBA; landed != (e.until == c.until) {
					t.Errorf("landed = %v after a %s of an entry waiting for %s", landed, c.until, e.until)
				}
			})
		}
	}
	t.Run("a reset of the controller lands what waits for it, though the machine changed nothing", func(t *testing.T) {
		r := rule("boot-order", platform.DesyncDeferred)
		r.Until = "controller-reset"
		w := worldOf(t, "s", r)
		reset := machine.Command{From: ctl, Act: machine.Reset{Target: "ctl", Class: machine.ControllerReset}}
		if res := w.b.Do(reset); res.Outcome != machine.Applied {
			t.Fatalf("the first reset = %+v", res)
		}
		w.arm("boot-order", 1)
		w.write("b", "a")
		seq := w.core.View().Seq()
		if res := w.b.Do(reset); res.Outcome != machine.Applied {
			t.Fatalf("the second reset = %+v", res)
		}
		if w.order() != orderBA || len(w.b.Report().Deferred) != 0 {
			t.Errorf("order %s after the controller's reset, want the write landed", w.order())
		}
		if w.core.View().Seq() == seq {
			t.Error("the landing published nothing")
		}
	})
	for _, c := range []struct {
		name, until string
		on          bool
		from        machine.SourceKind
		act         machine.Act
		lands       bool
	}{
		{"mains restored", "ac-cycle", false, machine.Operator, machine.Feed{Feed: "feed", On: true}, true},
		{"mains lost", "ac-cycle", false, machine.Operator, machine.Feed{Feed: "feed", On: false}, false},
		{"mains restored, awaiting a host reset", "host-reset", false, machine.Operator, machine.Feed{Feed: "feed", On: true},
			false},
		{"power-on by an operator", "power-on", true, machine.Operator, machine.Power{Computer: "host", Op: machine.On}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rule("boot-order", platform.DesyncDeferred)
			r.Until = c.until
			w := worldOf(t, "s", r)
			if c.until == "power-on" {
				w.operate(machine.Power{Computer: "host", Op: machine.Off})
				w.clk.Advance(time.Minute)
			}
			w.arm("boot-order", 1)
			w.write("b", "a")
			if f, ok := c.act.(machine.Feed); ok && f.On {
				w.operate(machine.Feed{Feed: "feed", On: false})
			}
			w.core.Do(machine.Command{From: machine.Source{Kind: c.from}, Act: c.act})
			if landed := w.order() == orderBA; landed != c.lands {
				t.Errorf("landed = %v, want %v", landed, c.lands)
			}
		})
	}
	for _, c := range []struct {
		until string
		act   machine.Act
	}{
		{"host-reset", machine.Reset{Target: "other", Class: machine.HostReset}},
		{"host-reset", install("other", "disk")},
		{"dc-cycle", machine.Reset{Target: "other", Class: machine.DCCycle}},
		{"power-on", machine.Power{Computer: "other", Op: machine.On}},
		{"controller-reset", machine.Reset{Target: "peer", Class: machine.ControllerReset}},
	} {
		t.Run("a "+c.until+" of another computer or controller does not land it", func(t *testing.T) {
			r := rule("boot-order", platform.DesyncDeferred)
			r.Until = c.until
			w := worldOf(t, "s", r)
			if c.until == "power-on" {
				w.operate(machine.Power{Computer: "host", Op: machine.Off})
				w.clk.Advance(time.Minute)
			}
			w.arm("boot-order", 1)
			w.write("b", "a")
			w.operate(c.act)
			w.clk.Advance(time.Minute)
			if w.order() == orderBA || len(w.b.Report().Deferred) != 1 {
				t.Errorf("order %s: landed at a %s of another", w.order(), c.until)
			}
		})
	}
	for _, c := range []struct {
		name  string
		acts  []machine.Act
		lands bool
	}{
		{"the return of a feed beside one that gave AC all along", []machine.Act{machine.Feed{Feed: "spare"},
			machine.Feed{Feed: "spare", On: true}}, false},
		{"the return of one feed of two that were lost", []machine.Act{machine.Feed{Feed: "spare"}, machine.Feed{Feed: "feed"},
			machine.Feed{Feed: "spare", On: true}}, true},
		{"the return of a feed that was never lost", []machine.Act{machine.Feed{Feed: "feed", On: true}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rule("boot-order", platform.DesyncDeferred)
			r.Until = "ac-cycle"
			w := worldOf(t, "s", r)
			w.sources["spare"] = platform.PowerSource{External: true}
			w.arm("boot-order", 1)
			w.write("b", "a")
			for _, act := range c.acts {
				w.operate(act)
			}
			if landed := w.order() == orderBA; landed != c.lands {
				t.Errorf("landed = %v, want %v", landed, c.lands)
			}
		})
	}
	t.Run("an AC cycle of any computer lands what waits for one", func(t *testing.T) {
		r := rule("boot-order", platform.DesyncDeferred)
		r.Until = "ac-cycle"
		w := worldOf(t, "s", r)
		w.arm("boot-order", 1)
		w.write("b", "a")
		w.operate(machine.Reset{Target: "other", Class: machine.ACCycle})
		if w.order() != orderBA {
			t.Errorf("order %s after an AC cycle, want the write landed: the mains are the node's", w.order())
		}
	})
}

// The armed entries are listed, cleared by id or all, and refused when they name no rule or are too many.
func TestDesyncArming(t *testing.T) {
	w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
	if _, err := w.b.Arm(belief.Arm{Effect: "media"}); !errors.Is(err, belief.ErrRule) {
		t.Errorf("an effect the rules lack: %v, want ErrRule", err)
	}
	if _, err := w.b.Arm(belief.Arm{Effect: "boot-order", Count: -1}); !errors.Is(err, belief.ErrArm) {
		t.Errorf("a count below zero: %v, want ErrArm", err)
	}
	if _, err := w.b.Arm(belief.Arm{Effect: "boot-order", After: -time.Second}); !errors.Is(err, belief.ErrArm) {
		t.Errorf("a window before now: %v, want ErrArm", err)
	}
	a, b := w.arm("boot-order", 1), w.arm("boot-order", 1)
	if a == b || a == 0 || b == 0 {
		t.Errorf("ids %d and %d, want two distinct ids", a, b)
	}
	if err := w.b.Clear(a); err != nil {
		t.Errorf("Clear(%d) = %v", a, err)
	}
	if err := w.b.Clear(a); !errors.Is(err, belief.ErrNoID) {
		t.Errorf("Clear of a cleared id = %v, want ErrNoID", err)
	}
	if got := w.b.Report().Armed; len(got) != 1 || got[0].ID != b {
		t.Errorf("armed %+v, want the second alone", got)
	}
	w.b.ClearAll()
	w.write("x")
	if got := w.order(); got != `["x"]` || len(w.b.Report().Armed) != 0 {
		t.Errorf("order %s, armed %d after ClearAll, want the write to take", got, len(w.b.Report().Armed))
	}
	for range 64 {
		w.arm("boot-order", 1)
	}
	if _, err := w.b.Arm(belief.Arm{Effect: "boot-order"}); !errors.Is(err, belief.ErrFull) {
		t.Errorf("a 65th entry: %v, want ErrFull", err)
	}
}

// The wrapper passes the machine through where nothing is desynced.
func TestDesyncPassesThrough(t *testing.T) {
	w := worldOf(t, "s", rule("boot-order", platform.DesyncDropped))
	if got, want := w.b.View().Seq(), w.core.View().Seq(); got != want {
		t.Errorf("Seq = %d, want %d", got, want)
	}
	w.write("x")
	batches, _, ok := w.b.Events(0)
	want, _, _ := w.core.Events(0)
	if !ok || len(batches) != len(want) || len(batches) == 0 {
		t.Errorf("Events gave %d batches, ok %v; want the machine's %d", len(batches), ok, len(want))
	}
	if v, ok := w.b.View().Value(hostOrder); !ok || v.Text != `["x"]` {
		t.Errorf("belief %q, %v; want the truth", v.Text, ok)
	}
	serial := statekey.Serial("bios")
	w.core.Do(machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.Replace{Component: "bios", Serial: "SN-2"}})
	if got := w.b.LastChange(serial); got == 0 || got != w.core.LastChange(serial) {
		t.Errorf("the serial last changed at %d, want the machine's %d", got, w.core.LastChange(serial))
	}
	if err := w.core.Attach("host", machinetest.NewBackend()); err != nil {
		t.Fatal(err)
	}
	w.core.Do(machine.Command{From: machine.Source{Kind: machine.Computer, ID: "host"},
		Act: machine.GuestClock{Computer: "host", Start: 1, Offset: time.Hour}})
	if got := w.b.ClockAt("host", epoch); got != time.Hour {
		t.Errorf("the RTC is %v ahead, want an hour", got)
	}
}

// The truth beneath a controller's view is the machine's, whatever the controller believes; an instant no controller
// believes anything of is its own truth.
func TestDesyncTruth(t *testing.T) {
	w := worldOf(t, "s", asked(rule("boot-order", platform.DesyncDropped)))
	w.arm("boot-order", 1)
	w.write("b", "a")
	if v, _ := belief.Truth(w.b.View()).Value(hostOrder); v.Text != orderAB {
		t.Errorf("the truth beneath the controller's view holds %q, want the machine's %s", v.Text, orderAB)
	}
	if truth := w.core.View(); belief.Truth(truth) != truth {
		t.Error("the truth of the machine's own view is not that view")
	}
}

// A cycle that the machine skips is no attempt that a rule desyncs, nor a cycle that a write kept until one lands at. One that
// the machine's guard lets by is kept as any other, and refused where the guard no longer does as it lands.
func TestDesyncSkippedCycle(t *testing.T) {
	skips := machine.Command{From: ctl, Act: machine.Reset{Target: "host", Class: machine.DCCycle, Skips: true}}
	cycles := rule("power-cycle", platform.DesyncDeferred)
	cycles.Until = "host-reset"
	w := worldOf(t, "s", cycles, rule("boot-order", platform.DesyncDeferred))
	w.arm("boot-order", 1)
	w.write("b", "a")
	w.arm("power-cycle", 1)
	kept := func(n int, when string) {
		t.Helper()
		if rep := w.b.Report(); len(rep.Deferred) != n || w.order() != orderAB {
			t.Errorf("%s %+v is deferred and the order is %s, want %d and the order as it was", when, rep.Deferred, w.order(), n)
		}
	}
	w.operate(machine.Power{Computer: "other", Op: machine.On}) // which the guard is on
	if got := w.b.Do(skips); got != (machine.Result{Outcome: machine.Applied, Constraint: machine.Skipped}) {
		t.Errorf("the guarded cycle = %+v, want it skipped", got)
	}
	kept(1, "after a skipped cycle")
	w.operate(machine.Power{Computer: "other", Op: machine.Off})
	if got := w.b.Do(skips); got.Outcome != machine.Applied {
		t.Errorf("the cycle = %+v, want it answered as applied", got)
	}
	kept(2, "after a cycle that a rule puts off")
	w.operate(machine.Power{Computer: "other", Op: machine.On})
	w.operate(machine.Reset{Target: "host", Class: machine.HostReset})
	kept(1, "after the event it waited for")
	if rep := w.b.Report(); len(rep.Refused) != 1 || rep.Refused[0].Effect != "power-cycle" {
		t.Errorf("refused %+v, want the cycle that landed at a guard", rep.Refused)
	}
}

// A controller that was just put in believes the machine, and nothing that the one before it was to do comes.
func TestDesyncRenewed(t *testing.T) {
	deferred := asked(rule("boot-order", platform.DesyncDeferred))
	deferred.Until = "ac-cycle"
	w := worldOf(t, "s", deferred)
	was := w.order()
	w.arm("boot-order", 1)
	w.write("b", "a")
	w.arm("boot-order", 1)
	if r := w.b.Report(); len(r.Deferred) != 1 || len(r.Armed) == 0 || len(r.Differs) == 0 {
		t.Fatalf("report %+v, want a write deferred, one armed, and what the controller believes", r)
	}
	w.b.Renew()
	if r := w.b.Report(); len(r.Deferred)+len(r.Armed)+len(r.Differs) != 0 {
		t.Errorf("report %+v after it was renewed, want nothing held", r)
	}
	if v, _ := w.b.View().Value(hostOrder); v.Text != was {
		t.Errorf("it believes the order %s, want the machine's %s", v.Text, was)
	}
	w.operate(machine.Reset{Target: "host", Class: machine.ACCycle})
	if got := w.order(); got != was {
		t.Errorf("order %s after an AC cycle, want %s: the write was another's", got, was)
	}
	w.arm("boot-order", 1)
	w.write("b", "a")
	if got := w.order(); got != was {
		t.Errorf("order %s, want the write deferred by the new one", got)
	}
}
