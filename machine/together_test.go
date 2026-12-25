// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// watching is a hook that is told of each thing readers are shown.
type watching struct {
	*recorder
	told func()
}

func (w watching) Shown() { w.told() }

// Several acts are one change to every reader, each a command of its own to a hook, or none of them is done.
func TestTogether(t *testing.T) {
	staged := statekey.Staged("host", statekey.BootEntries)
	target := statekey.Region("host", statekey.BootTarget)
	boots := machine.Boot{Computer: "host", Target: "Pxe"}
	waits := machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEntries: `["b"]`}}
	mode := chose("Plain").Act
	all := func(acts ...machine.Act) machine.Command { return cmd(bmc, machine.Together{Acts: acts}) }
	t.Run("all of them are done, and no reader sees one without the others", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware("dc-cycle")})
		seq := m.View().Seq()
		var shown []int
		m.Hook("ghost", watching{&recorder{}, func() { bs, _, _ := m.Events(seq); shown = append(shown, len(bs)) }})
		applied(t, m, all(boots, waits, mode))
		if len(shown) == 0 || slices.ContainsFunc(shown, func(n int) bool { return n != 0 && n != 3 }) {
			t.Errorf("readers were shown %v of the changes, want all of them at once", shown)
		}
		wantValue(t, m, target, "Pxe", "after the act")
		wantValue(t, m, staged, `["b"]`, "after the act")
		wantValue(t, m, modeStaged, "Plain", "after the act")
		var causes []machine.Act
		for _, b := range since(t, m, seq) {
			causes = append(causes, b.Cause.Act)
		}
		if want := []machine.Act{boots, waits, mode}; !reflect.DeepEqual(causes, want) {
			t.Errorf("the changes are caused by %+v, want each by its own act", causes)
		}
	})
	t.Run("none is done where one is not taken", func(t *testing.T) {
		t.Cleanup(machine.SetSettings(1))
		many := map[string]string{"a": "1", "b": "2"}
		m, _ := driven(t, rigOpts{hw: choosingHardware("dc-cycle")})
		type acts = []machine.Act
		for name, c := range map[string]struct {
			acts acts
			want machine.Outcome
		}{
			"none given":                     {nil, machine.Invalid},
			"one with no form":               {acts{boots, choose(bmc, "mode", statekey.Pending, "Other").Act}, machine.Invalid},
			"one within another":             {acts{boots, machine.Together{Acts: acts{waits}}}, machine.Invalid},
			"one out of the source's reach":  {acts{boots, machine.Feed{Feed: "feed-a"}}, machine.Unreachable},
			"one past what a computer holds": {acts{boots, machine.Stage{Computer: "host", Settings: many}}, machine.Invalid},
			"one that the hardware refuses":  {acts{boots, choose(bmc, "mode", statekey.Active, "Plain").Act}, machine.Refused},
		} {
			seq := m.View().Seq()
			if got := m.Do(all(c.acts...)); got.Outcome != c.want {
				t.Errorf("%s: %+v, want %s", name, got, c.want)
			}
			nothingPublished(t, m, seq, name)
		}
		if !m.Takes(all(boots, waits)) || m.Takes(all(boots, nil)) {
			t.Error("the machine says it would take what it would not, or not what it would")
		}
	})
	t.Run("an act that would fail once another is done is judged, as each is, by the machine as it was", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		seq := m.View().Seq()
		out := machine.Fault{Target: "riser", Name: statekey.FaultAbsent}
		narrow := machine.Links{Links: []machine.Link{{Component: "card1", Width: 4}}}
		applied(t, m, cmd(operator, machine.Together{Acts: []machine.Act{out, narrow}}))
		wantTexts(t, m, "after the act", map[statekey.Key]string{statekey.Faulted("riser", statekey.FaultAbsent): "",
			card1Set: "4", card1Link: "0"})
		bs := since(t, m, seq)
		if len(bs) != 2 || !reflect.DeepEqual(bs[0].Cause.Act, out) || !reflect.DeepEqual(bs[1].Cause.Act, narrow) ||
			!reflect.DeepEqual(changes(bs[1]), []machine.Change{set(card1Set, "4")}) {
			t.Errorf("the history holds %+v, want each act and what it alone changed", bs)
		}
	})
	t.Run("each adds to what the one before it did", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware("dc-cycle")})
		seq := m.View().Seq()
		again := machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEntries: `["c"]`}}
		applied(t, m, all(waits, again, again))
		wantValue(t, m, staged, `["c"]`, "after the act")
		if bs := since(t, m, seq); len(bs) != 2 {
			t.Errorf("the history holds %+v, want the two that changed something", bs)
		}
		a := machine.ConsoleWrite{Computer: "host", Text: "a"}
		applied(t, m, cmd(operator, machine.Together{Acts: []machine.Act{a, a}}))
		if got, _, _ := m.Output("host", 0); string(got) != "aa" {
			t.Errorf("the console holds %q, want what both acts wrote", got)
		}
	})
	t.Run("each changes what the one before it set, after a tick too", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: sigHardware(), state: sigOn()})
		clk.Advance(time.Second)
		seq := m.View().Seq()
		by := func(by string) machine.Act { return machine.Offset{Quantity: "gpu1.temp", By: by} }
		applied(t, m, cmd(operator, machine.Together{Acts: []machine.Act{by("1"), by("2"), by("3")}}))
		var got []string
		for _, b := range since(t, m, seq) {
			for _, c := range changes(b) {
				got = append(got, string(c.Key)+"="+c.Value.Text)
			}
		}
		k := string(statekey.Biased("gpu1.temp"))
		if want := []string{k + "=1", k + "=2", k + "=3"}; !slices.Equal(got, want) {
			t.Errorf("the history holds %q, want %q", got, want)
		}
	})
	t.Run("the guards that one passes keep the next", func(t *testing.T) {
		hw := choosingHardware("dc-cycle")
		h := hw.Hosts["host"]
		h.ResetWhenOff = platform.ResetStarts
		hw.Hosts["host"] = h
		m, _ := driven(t, rigOpts{hw: hw, state: with(standby(), pw("psu1"), statekey.PowerOff), hosts: none(machine.OSHonours)})
		on, off := machine.Power{Computer: "host", Op: machine.On}, machine.Power{Computer: "host", Op: machine.Off}
		refusedBy(t, m, all(forced.Act, off, on), "host.power-on")
		applied(t, m, all(forced.Act, off))
	})
	t.Run("a hook is asked of each before any is done, and told of each once all are", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware("dc-cycle")})
		h := &recorder{matches: func(c machine.Command) bool { return reflect.DeepEqual(c.Act, boots) },
			then: []machine.Command{cmd(bmc, machine.Media{Computer: "host", Slot: "1", Image: "x"})}}
		h.decline = func(machine.Command) bool {
			if len(h.told) != 0 {
				t.Error("the hook is asked of an act after it is told of another")
			}
			return false
		}
		m.Hook("bmc", h)
		seq := m.View().Seq()
		applied(t, m, all(boots, waits))
		var asks []machine.Act
		for _, a := range h.asked {
			asks = append(asks, a.c.Act)
		}
		if !reflect.DeepEqual(asks, []machine.Act{boots, waits}) ||
			!reflect.DeepEqual(h.asked[1].changes, []machine.Change{set(staged, `["b"]`)}) ||
			!reflect.DeepEqual(h.asked[1].targets, []statekey.Key{staged}) {
			t.Errorf("asked %+v, want each act with what it alone sets", h.asked)
		}
		if bs := since(t, m, seq); len(bs) != 3 || !reflect.DeepEqual(bs[1].Cause.Act, waits) || len(h.told) != 3 {
			t.Errorf("the history holds %+v, want both acts and then what the hook landed at the first", bs)
		}
	})
	t.Run("one that needs what a hook declines is refused, and nothing is done", func(t *testing.T) {
		m, _ := driven(t, rigOpts{})
		slot := func(n int, image string) machine.Media {
			return machine.Media{Computer: "host", Slot: strconv.Itoa(n), Image: image}
		}
		n := 0
		for m.Do(cmd(bmc, slot(n, "x"))).Outcome == machine.Applied {
			n++
		}
		h := &recorder{decline: func(c machine.Command) bool { return reflect.DeepEqual(c.Act, slot(0, "")) }}
		m.Hook("bmc", h)
		seq := m.View().Seq()
		if got := m.Do(all(slot(0, ""), boots, slot(n, "x"))); got.Outcome != machine.Invalid {
			t.Errorf("%+v, want it refused", got)
		}
		nothingPublished(t, m, seq, "an act with no room")
		if len(h.asked) != 3 || len(h.commits) != 0 {
			t.Errorf("the hook was asked of %d commands and its answer committed %d times, want 3 and none", len(h.asked),
				len(h.commits))
		}
	})
	t.Run("a hook declines one and not the others", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware("dc-cycle")})
		h := &recorder{decline: func(c machine.Command) bool { _, ok := c.Act.(machine.Boot); return ok }}
		m.Hook("bmc", h)
		applied(t, m, all(boots, mode))
		if len(h.asked) != 2 || len(h.told) != 1 || !slices.Equal(h.commits, []int{0}) {
			t.Errorf("the hook was asked of %d commands and told of %d, its answer committed with %v told; want 2, 1 and once, "+
				"before it is told", len(h.asked), len(h.told), h.commits)
		}
		got := read(m.View(), target, modeStaged)
		if got[target].Text != "" || got[modeStaged].Text != "Plain" {
			t.Errorf("the machine holds %v, want the mode alone", got)
		}
	})
	t.Run("the acts are the machine's own copy", func(t *testing.T) {
		m, _ := driven(t, rigOpts{})
		settings := map[string]string{statekey.BootEntries: `["b"]`}
		seq := m.View().Seq()
		applied(t, m, all(boots, machine.Stage{Computer: "host", Settings: settings}))
		settings[statekey.BootEntries] = "changed"
		if got := since(t, m, seq)[1].Cause.Act.(machine.Stage).Settings[statekey.BootEntries]; got != `["b"]` {
			t.Errorf("the history holds %s, want what was given", got)
		}
	})
}

func TestAll(t *testing.T) {
	a, b, c := machine.Feed{Feed: "a"}, machine.Feed{Feed: "b"}, machine.Feed{Feed: "c"}
	for name, x := range map[string]struct {
		given []machine.Act
		want  machine.Act
	}{
		"none":            {nil, nil},
		"one is itself":   {[]machine.Act{a}, a},
		"none within one": {[]machine.Act{machine.All(a, b), c}, machine.Together{Acts: []machine.Act{a, b, c}}},
	} {
		if got := machine.All(x.given...); !reflect.DeepEqual(got, x.want) {
			t.Errorf("%s: %+v, want %+v", name, got, x.want)
		}
	}
}
