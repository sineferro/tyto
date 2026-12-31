// SPDX-License-Identifier: BSD-3-Clause

package belief_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
)

// stateRules are a deferred boot order the controller reports as asked, and a staged setting dropped at every second
// attempt.
func stateRules() []platform.DesyncEffect {
	return []platform.DesyncEffect{asked(rule("boot-order", platform.DesyncDeferred)),
		patterned(rule("settings", platform.DesyncDropped), platform.DesyncPattern{Every: 2, Offset: 1})}
}

// midway is a world in the middle of a desync: an entry armed with a window, a write deferred and believed, and one
// staged setting taken, so that the next is dropped.
func midway(t *testing.T) *world {
	t.Helper()
	w := worldOf(t, "s", stateRules()...)
	w.arm("boot-order", 1)
	w.write("b", "a")
	if _, err := w.b.Arm(belief.Arm{Effect: "settings", After: time.Minute, For: time.Hour}); err != nil {
		t.Fatal(err)
	}
	w.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"x": "1"}}})
	return w
}

// restored is a fresh world under the same rules, an hour later, with s loaded as a restore loads it.
func restored(t *testing.T, s []byte) *world {
	t.Helper()
	w := worldOf(t, "s", stateRules()...)
	w.clk.Advance(time.Hour)
	st, err := belief.Read(jsonwalk.New(s))
	if err != nil {
		t.Fatalf("Read = %v", err)
	}
	if err := w.b.Check(st); err != nil {
		t.Fatalf("Check = %v", err)
	}
	w.load(st)
	w.ids = st.Top()
	return w
}

// load makes st what the wrapper holds as a restore does, beside a restore of the machine as it is.
func (w *world) load(st *belief.State) {
	w.t.Helper()
	var b bytes.Buffer
	if err := w.core.Save(&b, nil); err != nil {
		w.t.Fatal(err)
	}
	img, err := w.core.Prepare(&b)
	if err == nil {
		err = w.core.Install(img, func() { w.b.Load(st) })
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func TestDesyncState(t *testing.T) {
	t.Run("a wrapper that holds nothing saves nothing", func(t *testing.T) {
		w := worldOf(t, "s", stateRules()...)
		if s, err := w.b.Save(); s != nil || err != nil {
			t.Errorf("Save = %s, %v; want none", s, err)
		}
	})
	t.Run("a wrapper that has only counted attempts saves them", func(t *testing.T) {
		w := worldOf(t, "s", stateRules()...)
		w.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"x": "1"}}})
		s, err := w.b.Save()
		if s == nil || err != nil {
			t.Fatalf("Save = %s, %v; want the count of attempts", s, err)
		}
		b := restored(t, s)
		b.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"y": "1"}}})
		if b.b.Report().Dropped != 1 {
			t.Error("the restored count did not make the second attempt the one dropped")
		}
	})
	t.Run("a choice, several and a forced cycle kept until their event are read back as they were", func(t *testing.T) {
		rules := []platform.DesyncEffect{rule("choice", platform.DesyncDeferred), rule("power-cycle", platform.DesyncDeferred)}
		w := worldOf(t, "s", rules...)
		w.arm("choice", 2)
		w.arm("power-cycle", 1)
		for _, a := range []machine.Act{machine.Choose{Component: "card", Choice: "mode", Slot: "pending", Value: "Plain"},
			machine.ChooseAll{Choices: []machine.Choose{{Component: "card", Choice: "mode", Slot: "pending", Value: "Plain"}}},
			machine.Reset{Target: "host", Class: machine.DCCycle, Forced: true}} {
			if r := w.b.Do(machine.Command{From: ctl, Act: a}); r.Outcome != machine.Applied {
				t.Fatalf("Do(%+v) = %+v", a, r)
			}
		}
		s, err := w.b.Save()
		if err != nil || !bytes.Contains(s, []byte(`{"choose":{"choice":"mode","component":"card","slot":"pending",`+
			`"value":"Plain"}}`)) || !bytes.Contains(s, []byte(`{"choose-all":{"choices":[{"choice":"mode","component":"card",`+
			`"slot":"pending","value":"Plain"}]}}`)) ||
			!bytes.Contains(s, []byte(`{"reset":{"class":"dc-cycle","forced":true,"target":"host"}}`)) {
			t.Fatalf("Save = %s, %v; want every act", s, err)
		}
		st, err := belief.Read(jsonwalk.New(s))
		if err != nil {
			t.Fatalf("Read = %v", err)
		}
		if err := w.b.Check(st); err != nil {
			t.Errorf("Check = %v", err)
		}
		if again, err := st.Encode(); err != nil || !bytes.Equal(again, s) {
			t.Errorf("read and written again it is %s, %v; want %s", again, err, s)
		}
	})
	t.Run("one state loaded into two wrappers is each one's own, moved once", func(t *testing.T) {
		s, err := midway(t).b.Save()
		if err != nil || s == nil {
			t.Fatalf("Save = %s, %v", s, err)
		}
		st, err := belief.Read(jsonwalk.New(s))
		if err != nil {
			t.Fatalf("Read = %v", err)
		}
		var ws [2]*world
		var first []byte
		for i := range ws {
			ws[i] = worldOf(t, "s", stateRules()...)
			ws[i].clk.Advance(time.Hour)
			ws[i].load(st)
			if i == 0 {
				first, _ = ws[0].b.Save()
			}
		}
		for i, w := range ws {
			if got, _ := w.b.Save(); !bytes.Equal(got, first) {
				t.Errorf("after both loads wrapper %d holds %s, want what the first load gave, %s", i, got, first)
			}
		}
		before, _ := ws[1].b.Save()
		ws[0].b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"y": "1"}}})
		ws[0].b.ClearAll()
		if after, _ := ws[1].b.Save(); !bytes.Equal(after, before) {
			t.Errorf("a change through one wrapper changed the other's state from %s to %s", before, after)
		}
	})
	t.Run("a restore puts back what was held, what is pending moved with the clock, history as it was", func(t *testing.T) {
		a := midway(t)
		s, err := a.b.Save()
		if err != nil || s == nil {
			t.Fatalf("Save = %s, %v", s, err)
		}
		refused := `"refused":[{"id":9,"effect":"settings","outcome":"invalid","at":"2026-03-04T05:06:07Z"}]`
		b := restored(t, []byte(strings.Replace(string(s), `"refused":[]`, refused, 1)))
		want := a.b.Report()
		want.Refused = []belief.Refusal{{ID: 9, Effect: "settings", Outcome: "invalid", At: epoch}}
		for i := range want.Deferred {
			want.Deferred[i].At = want.Deferred[i].At.Add(time.Hour)
		}
		if got := b.b.Report(); !reflect.DeepEqual(got, want) {
			t.Errorf("restored report %+v, want %+v", got, want)
		}
		if v, _ := b.b.View().Value(hostOrder); v.Text != orderBA {
			t.Errorf("the restored controller shows %q, want the order it was asked", v.Text)
		}
		b.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"y": "1"}}})
		if b.b.Report().Dropped != 1 {
			t.Error("the second staged setting was not dropped: the count of attempts was not kept")
		}
		stage := machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{"z": "1"}}}
		b.b.Do(stage)
		if b.b.Report().Dropped != 1 {
			t.Error("a setting was dropped before the armed window, moved with the clock, opened")
		}
		b.clk.Advance(time.Minute)
		b.b.Do(stage)
		if b.b.Do(stage); b.b.Report().Dropped != 3 {
			t.Error("the armed window, moved with the clock, did not drop the setting")
		}
		b.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if b.order() != orderBA || len(b.b.Report().Deferred) != 0 {
			t.Errorf("order %s after the restored node's cycle, want the deferred write landed", b.order())
		}
		if id := b.arm("boot-order", 1); id <= a.ids {
			t.Errorf("a new entry took id %d, want one past every restored id", id)
		}
	})
	t.Run("a restore of nothing drops what was held", func(t *testing.T) {
		w := midway(t)
		w.load(nil)
		if rep := w.b.Report(); len(rep.Armed)+len(rep.Deferred)+len(rep.Differs) != 0 {
			t.Errorf("report %+v, want it empty", rep)
		}
		w.operate(machine.Reset{Target: "host", Class: machine.DCCycle})
		if w.order() != orderAB {
			t.Errorf("order %s: a write dropped by the restore landed", w.order())
		}
	})
	t.Run("a state the wrapper could not have saved is refused", func(t *testing.T) {
		s, err := midway(t).b.Save()
		if err != nil {
			t.Fatal(err)
		}
		good := string(s)
		for _, c := range []struct{ name, from, to string }{
			{"an effect the rules lack", `"settings":`, `"media":`},
			{"an id twice", `"id":3`, `"id":1`},
			{"an act of another effect", `{"boot-order":{"computer":"host","entries":["b","a"]}}`,
				`{"media":{"computer":"host","slot":"x","image":"y"}}`},
			{"a deferred id twice", `"id":2`, `"id":1`},
			{"a count of attempts below zero", `"settings":1`, `"settings":-1`},
			{"a count of attempts of a rule with no pattern", `"attempts":{`, `"attempts":{"boot-order":1,`},
			{"a deferred effect of a rule that drops", `"effect":"boot-order","until":"dc-cycle","at":"2026-03-04T05:06:07Z",` +
				`"act":{"boot-order":{"computer":"host","entries":["b","a"]}}`, `"effect":"settings","until":"",` +
				`"at":"2026-03-04T05:06:07Z","act":{"stage":{"computer":"host","settings":{"x":"1"},"now":false}}`},
			{"a count below zero", `"count":1`, `"count":-1`},
			{"a validity no value has", `"validity":"valid"`, `"validity":"glowing"`},
			{"a cause by nothing", `"by":"act"`, `"by":"chance"`},
			{"a refusal of no id", `"refused":[]`,
				`"refused":[{"id":0,"effect":"settings","outcome":"invalid","at":"2026-03-04T05:06:07Z"}]`},
			{"a refusal of an effect the rules lack", `"refused":[]`,
				`"refused":[{"id":9,"effect":"media","outcome":"invalid","at":"2026-03-04T05:06:07Z"}]`},
			{"a deferred effect awaiting another event", `"until":"dc-cycle"`, `"until":"host-reset"`},
		} {
			t.Run(c.name, func(t *testing.T) {
				bad := strings.Replace(good, c.from, c.to, 1)
				if bad == good {
					t.Fatalf("the edit %s did not apply to %s", c.from, good)
				}
				st, err := belief.Read(jsonwalk.New([]byte(bad)))
				if err == nil {
					err = worldOf(t, "s", stateRules()...).b.Check(st)
				}
				if !errors.Is(err, belief.ErrState) {
					t.Errorf("read and checked: %v, want ErrState", err)
				}
			})
		}
		for _, c := range []struct{ name, from, to string }{
			{"a member missing", `"dropped":0,`, ``},
			{"a member unknown", `"dropped":0,`, `"dropped":0,"lost":0,`},
			{"a key that is no key", `"key":"`, `"key":"?`},
			{"an act of two kinds", `"act":{`, `"act":{"reset":{"target":"host","class":"dc-cycle"},`},
			{"an act of no kind", `"act":{"boot-order"`, `"act":{"boot-menu"`},
		} {
			t.Run(c.name, func(t *testing.T) {
				bad := strings.Replace(good, c.from, c.to, 1)
				if bad == good {
					t.Fatalf("the edit %s did not apply to %s", c.from, good)
				}
				if _, err := belief.Read(jsonwalk.New([]byte(bad))); !errors.Is(err, belief.ErrState) {
					t.Errorf("Read = %v, want ErrState", err)
				}
			})
		}
		t.Run("more deferred effects than a wrapper holds", func(t *testing.T) {
			i := strings.Index(good, `"deferred":[`) + len(`"deferred":[`)
			j := i + strings.Index(good[i:], `}],"dropped"`)
			one := good[i : j+1]
			bad := good[:i] + strings.Repeat(one+",", 16) + one + good[j+1:]
			if _, err := belief.Read(jsonwalk.New([]byte(bad))); !errors.Is(err, belief.ErrState) {
				t.Errorf("Read = %v, want ErrState", err)
			}
		})
	})
}

// stage stages one setting as the controller does.
func (w *world) stage(name string) {
	w.b.Do(machine.Command{From: ctl, Act: machine.Stage{Computer: "host", Settings: map[string]string{name: "1"}}})
}

// read is what s, saved, reads as.
func read(t *testing.T, s []byte) *belief.State {
	t.Helper()
	st, err := belief.Read(jsonwalk.New(s))
	if err != nil {
		t.Fatalf("Read = %v", err)
	}
	return st
}

func TestDesyncHistory(t *testing.T) {
	historied := func(t *testing.T) []byte {
		t.Helper()
		w := worldOf(t, "s", stateRules()...)
		w.stage("x")
		w.stage("y")
		s, err := w.b.Save()
		if err != nil || s == nil {
			t.Fatalf("Save = %s, %v", s, err)
		}
		refused := `"refused":[{"id":9,"effect":"settings","outcome":"invalid","at":"2026-03-04T05:06:07Z"}]`
		return []byte(strings.Replace(string(s), `"refused":[]`, refused, 1))
	}
	bootOnly := func(t *testing.T) *world { return worldOf(t, "s", asked(rule("boot-order", platform.DesyncDeferred))) }
	t.Run("history of a rule the wrapper lacks is refused, and fitted it is dropped and the rest kept", func(t *testing.T) {
		s := historied(t)
		w := bootOnly(t)
		if err := w.b.Check(read(t, s)); !errors.Is(err, belief.ErrState) {
			t.Fatalf("Check of history unfitted = %v, want ErrState", err)
		}
		st := read(t, s)
		w.b.Fit(st)
		if err := w.b.Check(st); err != nil || st.Pending() {
			t.Fatalf("fitted: Check = %v, pending %v; want it taken, history alone", err, st.Pending())
		}
		w.load(st)
		if rep := w.b.Report(); rep.Dropped != 1 || len(rep.Refused) != 0 {
			t.Errorf("fitted report dropped %d, refused %+v; want the count kept and the refusal dropped", rep.Dropped,
				rep.Refused)
		}
		same := worldOf(t, "s", stateRules()...)
		kept := read(t, s)
		same.b.Fit(kept)
		if same.load(kept); len(same.b.Report().Refused) != 1 {
			t.Error("Fit dropped a refusal of a rule the wrapper holds")
		}
		same.stage("z")
		if same.b.Report().Dropped != 1 {
			t.Error("Fit dropped the count of attempts of a rule the wrapper counts")
		}
	})
	t.Run("an entry in force of a rule the wrapper lacks is refused even fitted", func(t *testing.T) {
		s, err := midway(t).b.Save()
		testkit.Must(t, err)
		st := read(t, s)
		w := bootOnly(t)
		if w.b.Fit(st); !st.Pending() || !errors.Is(w.b.Check(st), belief.ErrState) {
			t.Errorf("fitted, an armed setting reads pending %v and checks, want it refused", st.Pending())
		}
	})
	t.Run("a value believed alone is nothing pending: a level without its rule may drop it", func(t *testing.T) {
		believed := `{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":0,"overflow":0,"armed":[],"deferred":[],` +
			`"overlay":[{"key":"host.boot-order","text":"[\"b\",\"a\"]","validity":"valid","gone":false,"entry":0,` +
			`"cause":{"id":1,"effect":"boot-order","outcome":"deferred","by":"act","at":"2026-03-04T05:06:07Z"}}],` +
			`"refused":[]}`
		if read(t, []byte(believed)).Pending() {
			t.Error("a state holding a believed value alone reads as pending")
		}
	})
	t.Run("a clear of all drops the history with the entries", func(t *testing.T) {
		w := worldOf(t, "s", stateRules()...)
		w.arm("boot-order", 1)
		w.stage("x")
		w.stage("y")
		if w.b.Report().Dropped != 1 {
			t.Fatal("the second setting was not dropped")
		}
		w.b.ClearAll()
		if rep := w.b.Report(); rep.Dropped != 0 || len(rep.Armed) != 0 {
			t.Errorf("after a clear of all the report is %+v, want nothing armed or dropped", rep)
		}
		if s, err := w.b.Save(); s != nil || err != nil {
			t.Errorf("after a clear of all Save = %s, %v; want none", s, err)
		}
		w.stage("z")
		if w.b.Report().Dropped != 0 {
			t.Error("the count of attempts was kept: the first setting after the clear was dropped")
		}
	})
}

func TestDesyncHeld(t *testing.T) {
	t.Run("a state held apart reports, writes and clears as the wrapper that saved it", func(t *testing.T) {
		a := midway(t)
		s, err := a.b.Save()
		testkit.Must(t, err)
		st := read(t, s)
		if got := st.Report("ctl", a.core.View()); !reflect.DeepEqual(got, a.b.Report()) {
			t.Errorf("held report %+v, want the wrapper's %+v", got, a.b.Report())
		}
		if again, err := st.Encode(); err != nil || string(again) != string(s) {
			t.Errorf("held written again as %s, %v; want %s", again, err, s)
		}
		if err := st.Clear(99); !errors.Is(err, belief.ErrNoID) {
			t.Errorf("Clear of an id held nowhere = %v, want ErrNoID", err)
		}
		if err := st.Clear(1); err != nil || len(st.Report("ctl", a.core.View()).Armed) != 1 {
			t.Errorf("Clear(1) = %v, leaving %+v armed; want the setting's entry alone", err,
				st.Report("ctl", a.core.View()).Armed)
		}
		st.ClearAll()
		if rep := st.Report("ctl", a.core.View()); len(rep.Armed) != 0 || len(rep.Deferred) != 1 || !st.Pending() {
			t.Errorf("after a clear of all the held report is %+v, want the deferred write alone", rep)
		}
	})
}
