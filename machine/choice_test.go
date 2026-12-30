// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	modeActive  = statekey.Slot("card", "mode", statekey.Active)
	modeStaged  = statekey.Slot("card", "mode", statekey.Pending)
	modePassed  = statekey.Slot("card", "mode", statekey.Passed)
	hostStopped = statekey.Region("host", statekey.Halted)
)

// choosingHardware is the rig with a card of no chart that its controller flashes for its choices alone. The host runs unless
// the card's mode is Plain, which the resets by make it, three of them where none are given.
func choosingHardware(by ...string) *platform.Hardware {
	hw := rigHardware()
	if len(by) == 0 {
		by = []string{"host-reset", "host-reset", "dc-cycle"}
	}
	two := []string{"off", "on"}
	hw.Components["card"] = platform.Component{Kind: "card", Choices: map[string]platform.Choice{
		"mode": {Values: []string{"Smart", "Plain", "Spare"}, RealisedBy: by},
		"live": {Values: two, RealisedBy: platform.ResetSteps{"none"}},
		"cold": {Values: two, RealisedBy: platform.ResetSteps{"ac-cycle"}},
		"own":  {Values: two, RealisedBy: platform.ResetSteps{"controller-reset"}},
	}}
	w := hw.Wiring["bmc"]
	w.Flash = append(w.Flash, "card")
	hw.Wiring["bmc"] = w
	hw.Hosts = map[string]platform.Host{"host": {StartsWhile: "mirror(card.mode.active) != Plain"}}
	return hw
}

func choose(from machine.Source, choice, slot, value string) machine.Command {
	return cmd(from, machine.Choose{Component: "card", Choice: choice, Slot: slot, Value: value})
}

func chose(value string) machine.Command { return choose(bmc, "mode", statekey.Pending, value) }
func made(value string) machine.Command  { return choose(operator, "mode", statekey.Active, value) }

// unhalted requires the host not to be halted.
func unhalted(t testing.TB, m machine.Machine, when string) {
	t.Helper()
	if v, ok := m.View().Value(hostStopped); ok {
		t.Errorf("%s the host is halted by %q", when, v.Text)
	}
}

// chosen is the active and staged values of a choice of the card, and how many of its resets have passed.
func chosen(m machine.Machine, choice string) [3]string {
	var out [3]string
	for i, slot := range []string{statekey.Active, statekey.Pending, statekey.Passed} {
		v, _ := m.View().Value(statekey.Slot("card", choice, slot))
		out[i] = v.Text
	}
	return out
}

func TestChoose(t *testing.T) {
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	acCycle := hostCycle(operator, machine.ACCycle)
	own := cmd(bmc, machine.Reset{Target: "bmc", Class: machine.ControllerReset})
	card := func(a machine.Act) machine.Command { return cmd(operator, a) }
	pulled := card(machine.Fault{Target: "card", Name: statekey.FaultAbsent})
	back := card(machine.Fault{Target: "card", Name: statekey.FaultAbsent, Clear: true})
	type cmds = []machine.Command
	for _, c := range []struct {
		name, choice string
		acts         cmds
		want         [3]string
	}{
		{"a value waits for its resets", "mode", cmds{chose("Plain")}, [3]string{"Smart", "Plain"}},
		{"two resets of three", "mode", cmds{chose("Plain"), reset, reset}, [3]string{"Smart", "Plain", "2"}},
		{"a third that is too weak", "mode", cmds{chose("Plain"), reset, reset, reset}, [3]string{"Smart", "Plain", "2"}},
		{"the last", "mode", cmds{chose("Plain"), reset, reset, cycle}, [3]string{"Plain"}},
		{"a stronger reset is one step", "mode", cmds{chose("Plain"), acCycle}, [3]string{"Smart", "Plain", "1"}},
		{"off and on is a DC cycle", "mode", cmds{chose("Plain"), reset, reset, hostOff, hostOn}, [3]string{"Plain"}},
		{"AC back to a computer that stays off is no step of its resets", "mode", cmds{chose("Plain"), feedOff, feedOn},
			[3]string{"Smart", "Plain"}},
		{"AC lost and back is one step, as the computer comes on", "mode", cmds{chose("Plain"), feedOff, feedOn, hostOn},
			[3]string{"Smart", "Plain", "1"}},
		{"the controller's reset is no step of a host's", "mode", cmds{chose("Plain"), own}, [3]string{"Smart", "Plain"}},
		{"the active value takes the staged one away", "mode", cmds{chose("Plain"), reset, chose("Smart")},
			[3]string{"Smart"}},
		{"another value waits anew", "mode", cmds{chose("Plain"), reset, chose("Spare")}, [3]string{"Smart", "Spare"}},
		{"the staged value set again waits anew", "mode", cmds{chose("Plain"), reset, chose("Plain")},
			[3]string{"Smart", "Plain"}},
		{"the operator makes the staged value active", "mode", cmds{chose("Plain"), reset, made("Plain")},
			[3]string{"Plain"}},
		{"the operator makes a third active", "mode", cmds{chose("Plain"), reset, made("Spare")},
			[3]string{"Spare", "Plain", "1"}},
		{"one that needs no reset", "live", cmds{choose(bmc, "live", statekey.Pending, "on")}, [3]string{"on"}},
		{"one of an AC cycle, by a DC cycle", "cold", cmds{choose(bmc, "cold", statekey.Pending, "on"), cycle},
			[3]string{"off", "on"}},
		{"one of an AC cycle", "cold", cmds{choose(bmc, "cold", statekey.Pending, "on"), acCycle}, [3]string{"on"}},
		{"one of an AC cycle, by a reseat", "cold", cmds{choose(bmc, "cold", statekey.Pending, "on"),
			card(machine.Reseat{Component: "card"})}, [3]string{"on"}},
		{"one of an AC cycle, by AC lost and back", "cold", cmds{choose(bmc, "cold", statekey.Pending, "on"), feedOff, feedOn},
			[3]string{"on"}},
		{"one of its controller's reset", "own", cmds{choose(bmc, "own", statekey.Pending, "on"), own}, [3]string{"on"}},
		{"one of its controller's reset, by AC lost and back", "own", cmds{choose(bmc, "own", statekey.Pending, "on"), feedOff,
			feedOn}, [3]string{"on"}},
		{"a part that is out goes through none", "mode", cmds{chose("Plain"), pulled, reset, cycle},
			[3]string{"Smart", "Plain"}},
		{"a part put back was without power", "mode", cmds{chose("Plain"), pulled, reset, back},
			[3]string{"Smart", "Plain", "1"}},
		{"the operator sets one of a part that is out", "mode", cmds{pulled, choose(operator, "mode", statekey.Pending, "Plain")},
			[3]string{"Smart", "Plain"}},
		{"a new part is as it starts", "mode", cmds{made("Spare"), chose("Plain"), reset,
			card(machine.Replace{Component: "card", Serial: "S2"})}, [3]string{"Smart"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := driven(t, rigOpts{hw: choosingHardware(), state: with(powered(), statekey.Serial("card"), "S1"),
				hosts: none(machine.OSHonours)})
			applied(t, m, c.acts...)
			if got := chosen(m, c.choice); got != c.want {
				t.Errorf("active, pending and passed are %q, want %q", got, c.want)
			}
			o := rigOpts{hw: choosingHardware(), hosts: none(machine.OSHonours)}
			restoresInto(t, m, o, "the machine")
		})
	}
	t.Run("what is no act is refused, and changes nothing", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware()})
		refusedAll(t, m, machine.Invalid, chose("Other"), choose(bmc, "other", statekey.Pending, "Plain"),
			choose(operator, "mode", statekey.Passed, "Plain"),
			cmd(bmc, machine.Choose{Component: "gpu1", Choice: "mode", Slot: statekey.Pending, Value: "Plain"}))
		refusedAll(t, m, machine.Unreachable, choose(armBMC, "mode", statekey.Pending, "Plain"))
		refusedBy(t, m, choose(bmc, "mode", statekey.Active, "Plain"), "active-slot")
		applied(t, m, pulled)
		refusedBy(t, m, chose("Plain"), statekey.FaultAbsent)
		if got := chosen(m, "mode"); got != [3]string{"Smart"} {
			t.Errorf("the choice is %q, want it as it started", got)
		}
	})
	all := func(from machine.Source, cs ...machine.Command) machine.Command {
		var a machine.ChooseAll
		for _, c := range cs {
			a.Choices = append(a.Choices, c.Act.(machine.Choose))
		}
		return cmd(from, a)
	}
	t.Run("several are one change of all", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware()})
		applied(t, m, chose("Plain"))
		seq := m.View().Seq()
		c := all(bmc, choose(bmc, "cold", statekey.Pending, "on"), chose("Smart"), choose(bmc, "live", statekey.Pending, "on"),
			choose(bmc, "cold", statekey.Pending, "on"))
		applied(t, m, c)
		c.Act.(machine.ChooseAll).Choices[0].Value = "off"
		oneBatch(t, m, seq, set(statekey.Slot("card", "cold", statekey.Pending), "on"),
			machine.Change{Key: modeStaged, Gone: true}, set(statekey.Slot("card", "live", statekey.Active), "on"))
		if got := since(t, m, seq)[0].Cause.Act.(machine.ChooseAll).Choices[0].Value; got != "on" {
			t.Errorf("the history holds the value %q, want the one that was given", got)
		}
	})
	t.Run("several of which one is not taken change nothing", func(t *testing.T) {
		hw := choosingHardware()
		hw.Components["spare"] = platform.Component{Kind: "card", Choices: map[string]platform.Choice{
			"mode": {Values: []string{"Smart", "Plain"}, RealisedBy: platform.ResetSteps{"host-reset"}}}}
		m, _ := driven(t, rigOpts{hw: hw})
		cold := choose(bmc, "cold", statekey.Pending, "on")
		spare := cmd(bmc, machine.Choose{Component: "spare", Choice: "mode", Slot: statekey.Pending, Value: "Plain"})
		refusedAll(t, m, machine.Invalid, all(bmc), all(bmc, cold, chose("Other")))
		refusedAll(t, m, machine.Unreachable, all(bmc, cold, spare), all(bmc, spare, cold), all(armBMC, cold, chose("Plain")))
		active := choose(bmc, "mode", statekey.Active, "Plain")
		refusedBy(t, m, all(bmc, cold, active), "active-slot")
		refusedBy(t, m, all(bmc, active, cold), "active-slot")
		refusedBy(t, m, all(bmc, chose("Plain"), cold, chose("Spare")), machine.Contradicted)
		if got := [2][3]string{chosen(m, "mode"), chosen(m, "cold")}; got != [2][3]string{{"Smart"}, {"off"}} {
			t.Errorf("the choices are %q, want them as they started", got)
		}
	})
	t.Run("several of which one is of a part that is out change nothing", func(t *testing.T) {
		hw := choosingHardware()
		hw.Components["spare"] = platform.Component{Kind: "card", Choices: map[string]platform.Choice{
			"mode": {Values: []string{"Smart", "Plain"}, RealisedBy: platform.ResetSteps{"host-reset"}}}}
		w := hw.Wiring["bmc"]
		w.Flash = append(w.Flash, "spare")
		hw.Wiring["bmc"] = w
		m, _ := driven(t, rigOpts{hw: hw})
		applied(t, m, cmd(operator, machine.Fault{Target: "spare", Name: statekey.FaultAbsent}))
		refusedBy(t, m, all(bmc, chose("Plain"), cmd(bmc, machine.Choose{Component: "spare", Choice: "mode",
			Slot: statekey.Pending, Value: "Plain"})), statekey.FaultAbsent)
		if got := chosen(m, "mode"); got != [3]string{"Smart"} {
			t.Errorf("the choice is %q, want it as it started", got)
		}
	})
	t.Run("a new part's choices change in the order of their names, in every run", func(t *testing.T) {
		for range 8 {
			m := build(t, rigOpts{hw: choosingHardware(), state: with(powered(), statekey.Serial("card"), "S1")})
			for _, name := range []string{"live", "cold", "own"} {
				applied(t, m, choose(operator, name, statekey.Active, "on"))
			}
			seq := m.View().Seq()
			applied(t, m, made("Spare"), card(machine.Replace{Component: "card", Serial: "S2"}))
			var got []string
			for _, c := range changes(since(t, m, seq)[1]) {
				if p := c.Key.Parts(); p.Slot == statekey.Active {
					got = append(got, p.Name)
				}
			}
			if !slices.Equal(got, []string{"cold", "live", "mode", "own"}) {
				t.Fatalf("the choices changed in the order %q", got)
			}
		}
	})
	t.Run("the last reset shows as one change of all", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: choosingHardware(), hosts: none(machine.OSHonours)})
		applied(t, m, chose("Plain"), reset, reset)
		clk.Advance(time.Hour)
		seq := m.View().Seq()
		applied(t, m, cycle)
		oneBatch(t, m, seq, set(modeActive, "Plain"), machine.Change{Key: modeStaged, Gone: true},
			machine.Change{Key: modePassed, Gone: true}, set(hostStopped, modeActive.String()))
	})
}

// A step of a choice is counted once, where the power that a reset took is back, or as a reset that takes none ends.
func TestChoiceSteps(t *testing.T) {
	const (
		host, dc, ac = "host-reset", "dc-cycle", "ac-cycle"
		second       = time.Second
	)
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	acCycle := hostCycle(operator, machine.ACCycle)
	reseat := cmd(operator, machine.Reseat{Component: "card"})
	type steps = []any // commands, and times that go by
	play := func(t *testing.T, m machine.Machine, clk *clock.Driven, acts steps) {
		t.Helper()
		for _, a := range acts {
			switch a := a.(type) {
			case machine.Command:
				applied(t, m, a)
			case time.Duration:
				clk.Advance(a)
			}
		}
	}
	for _, c := range []struct {
		name         string
		by           []string
		before       steps
		early        string // the count then
		after        steps
		late         string // and in the end, "all" where the value is active
		comes, guest bool
	}{
		{name: "a host reset", by: []string{host, host}, before: steps{reset, second}, after: steps{second}, late: "1"},
		{name: "a DC cycle", by: []string{host, host}, before: steps{cycle, 3 * second}, after: steps{second}, late: "1"},
		{name: "an AC cycle", by: []string{ac, ac}, before: steps{acCycle, 5 * second}, after: steps{second}, late: "1"},
		{name: "a host reset cut short", by: []string{host, host}, before: steps{reset, second, hostOff, 3 * second},
			after: steps{hostOn, 5 * second}, late: "1"},
		{name: "a DC cycle cut short", by: []string{dc, dc}, before: steps{cycle, second, hostOff},
			after: steps{hostOn, 5 * second}, late: "1"},
		{name: "an AC cycle cut short", by: []string{host, host}, before: steps{acCycle, second, hostOff},
			after: steps{hostOn, 5 * second}, late: "1"},
		{name: "an AC cycle cut short, of a choice that waits for one", by: []string{ac, dc},
			before: steps{acCycle, second, hostOff}, early: "1", after: steps{hostOn, 5 * second}, late: "all"},
		{name: "a DC cycle that an AC cycle takes over", by: []string{dc, dc}, before: steps{cycle, second, acCycle, 5 * second},
			after: steps{second}, late: "1"},
		{name: "a start that a power-off ends", by: []string{dc, dc}, before: steps{hostOff, 3 * second, hostOn, second, hostOff},
			after: steps{hostOn, 5 * second}, late: "1"},
		{name: "an AC cycle of a computer that is off", by: []string{host, host}, before: steps{hostOff, 3 * second, acCycle},
			after: steps{hostOn, 5 * second}, late: "1"},
		{name: "an AC cycle of a computer that is off, of a choice that waits for one", by: []string{ac, dc},
			before: steps{hostOff, 3 * second, acCycle}, early: "1", after: steps{hostOn, 5 * second}, late: "all"},
		{name: "a computer that comes on with AC", by: []string{host, host}, before: steps{feedOff}, after: steps{feedOn},
			late: "1", comes: true},
		{name: "a computer that comes on with AC, of a choice that waits for it", by: []string{ac, dc}, before: steps{feedOff},
			after: steps{feedOn}, late: "1", comes: true},
		{name: "a reseat in a cycle", by: []string{host, host}, before: steps{cycle, second, reseat}, after: steps{3 * second},
			late: "1"},
		{name: "a reseat as the computer comes on", by: []string{host, host}, before: steps{hostOff, 3 * second, hostOn, reseat},
			after: steps{5 * second}, late: "1"},
		{name: "a reseat as the computer goes off", by: []string{host, host}, before: steps{hostOff, reseat}, early: "1",
			after: steps{3 * second, hostOn, 5 * second}, late: "all"},
		{name: "a reset of the guest's own", by: []string{host, host}, after: steps{resetItself(1)}, late: "1", guest: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := choosingHardware(c.by...)
			if c.comes {
				comesOn(hw)
			}
			m, clk := driven(t, rigOpts{hw: hw, hosts: none(machine.OSHonours), delays: slow})
			if c.guest {
				attachTo(t, m, "host", machinetest.NewBackend())
			}
			counted := func(when, want string) {
				t.Helper()
				held := [3]string{"Smart", "Spare", want}
				if want == "all" {
					held = [3]string{"Spare"}
				}
				if got := chosen(m, "mode"); got != held {
					t.Errorf("%s active, pending and passed are %q, want %q", when, got, held)
				}
			}
			applied(t, m, chose("Spare"))
			play(t, m, clk, c.before)
			counted("before the end", c.early)
			play(t, m, clk, c.after)
			counted("at the end", c.late)
		})
	}
	t.Run("AC is a step of the parts of no computer, and of those whose computer is on", func(t *testing.T) {
		hw := twinHardware()
		mode := map[string]platform.Choice{"mode": {Values: []string{"a", "b"}, RealisedBy: platform.ResetSteps{host, host}}}
		hw.Components = map[string]platform.Component{}
		hw.Wiring = map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"hosts"}},
			"armbmc": {Power: "arm", Flash: []string{"arms"}}, "relay": {Flash: []string{"none"}}}
		parts := []string{"arms", "hosts", "none"}
		for _, p := range parts {
			hw.Components[p] = platform.Component{Kind: "card", Choices: mode}
		}
		m, _ := driven(t, rigOpts{hw: hw, state: twinOff()})
		for _, p := range parts {
			applied(t, m, cmd(operator, machine.Choose{Component: p, Choice: "mode", Slot: statekey.Pending, Value: "b"}))
		}
		for _, c := range []struct {
			act  machine.Command
			want []string
		}{{feedOff, []string{"", "", ""}}, {feedOn, []string{"", "", "1"}}, {hostOn, []string{"", "1", "1"}},
			{acCycle, []string{"", "", ""}}} {
			applied(t, m, c.act)
			var got, active []string
			for _, p := range parts {
				n, _ := m.View().Value(statekey.Slot(p, "mode", statekey.Passed))
				v, _ := m.View().Value(statekey.Slot(p, "mode", statekey.Active))
				got, active = append(got, n.Text), append(active, v.Text)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("after %+v the parts %q counted %q, want %q", c.act.Act, parts, got, c.want)
			}
			if c.act == acCycle && !slices.Equal(active, []string{"a", "b", "b"}) {
				t.Errorf("after the AC cycle the parts %q hold %q, want only that of the computer that is off as it was", parts,
					active)
			}
		}
	})
}

// comesOn has the host come on as AC returns, whatever its PSU is then.
func comesOn(hw *platform.Hardware) {
	c := hw.Statechart["host"]
	c.Guards, c.ParentEvents = nil, maps.Clone(c.ParentEvents)
	c.ParentEvents["ac-restore"] = "power-on"
	hw.Statechart["host"] = c
}

// A restart that the OS carries out is a host reset to a choice, whether a timer runs the host or a guest that goes off for it.
func TestRestartSteps(t *testing.T) {
	const second = time.Second
	type run struct {
		m       *machine.Core
		clk     *clock.Driven
		restart func(n uint64) // the OS carries out the n-th restart
	}
	timed := func(t *testing.T, o rigOpts) run {
		m, clk := driven(t, o)
		return run{m, clk, func(uint64) {
			applied(t, m, restart)
			clk.Advance(time.Hour)
		}}
	}
	backed := func(t *testing.T, o rigOpts) run {
		m, clk := driven(t, o)
		attachTo(t, m, "host", machinetest.NewBackend())
		return run{m, clk, func(n uint64) {
			clk.Advance(time.Hour)
			applied(t, m, restart, turnedOff(n))
			clk.Advance(8 * second)
		}}
	}
	options := func(delays map[string]machine.Delays, by ...string) rigOpts {
		return rigOpts{hw: choosingHardware(by...), hosts: none(machine.OSHonours), delays: delays}
	}
	for name, start := range map[string]func(*testing.T, rigOpts) run{"by the timers": timed, "by a backend": backed} {
		for _, c := range []struct {
			by   []string
			want [][3]string // after each restart
		}{
			{[]string{"dc-cycle"}, [][3]string{{"Smart", "Spare"}}},
			{[]string{"host-reset"}, [][3]string{{"Spare"}}},
			{[]string{"host-reset", "host-reset", "dc-cycle"}, [][3]string{{"Smart", "Spare", "1"}, {"Smart", "Spare", "2"},
				{"Smart", "Spare", "2"}}},
		} {
			for speed, delays := range map[string]map[string]machine.Delays{"at once": nil, "in its time": slow} {
				t.Run(strings.Join(c.by, ", ")+" "+name+" "+speed, func(t *testing.T) {
					r := start(t, options(delays, c.by...))
					applied(t, r.m, chose("Spare"))
					for i, want := range c.want {
						r.restart(uint64(i) + 1)
						if got := chosen(r.m, "mode"); got != want {
							t.Errorf("after %d restarts the choice is %q, want %q", i+1, got, want)
						}
					}
				})
			}
		}
	}
	// comingOn is a machine whose guest went off to restart, a second into the power-on that ends it.
	comingOn := func(t *testing.T) (*machine.Core, *clock.Driven) {
		m, clk := driven(t, options(slow, "dc-cycle"))
		attachTo(t, m, "host", machinetest.NewBackend())
		applied(t, m, chose("Spare"), restart, turnedOff(1))
		clk.Advance(4 * second)
		wantValue(t, m, hostPower, statekey.PoweringOn, "in the restart")
		return m, clk
	}
	t.Run("a power-off ends it, and the power-on after that is a DC cycle", func(t *testing.T) {
		m, clk := comingOn(t)
		applied(t, m, hostOff, hostOn)
		clk.Advance(5 * second)
		wantValue(t, m, modeActive, "Spare", "after the power-on")
	})
	t.Run("a snapshot holds it", func(t *testing.T) {
		from, _ := comingOn(t)
		blob := saved(t, from)
		plain := mutate(t, blob, func(v map[string]any) { delete(transition(v), "as") })
		for want, blobs := range map[string][2][]byte{"Smart": {plain, blob}, "Spare": {blob, plain}} {
			m, clk := driven(t, options(slow, "dc-cycle"))
			mustRestore(t, m, blobs[0])
			mustRestore(t, m, blobs[1])
			if got := saved(t, m); !bytes.Contains(got, []byte(`"as":"host-reset"`)) != (want == "Spare") {
				t.Errorf("a save of what was restored is %s", got)
			}
			clk.Advance(4 * second)
			wantValue(t, m, hostPower, statekey.PowerOn, "restored, at the end")
			wantValue(t, m, modeActive, want, "restored, at the end")
		}
		to := build(t, options(slow, "dc-cycle"))
		for what, f := range map[string]func(map[string]any){
			"as another reset":      func(due map[string]any) { due["as"] = "dc-cycle" },
			"as none":               func(due map[string]any) { due["as"] = "" },
			"as no text":            func(due map[string]any) { due["as"] = 1 },
			"of another transition": func(due map[string]any) { due["event"] = "dc-cycle" },
			"of a part's apply":     func(due map[string]any) { due["event"], due["target"] = "apply-done", "gpu1" },
		} {
			bad := mutate(t, blob, func(v map[string]any) {
				f(transition(v))
				if transition(v)["event"] != "power-on" {
					entry(v, hostPower)["text"] = statekey.PowerOff
				}
				if transition(v)["event"] == "apply-done" {
					entry(v, nodePower)["text"] = statekey.Standby
					stateOf(v)[statekey.Slot("gpu1", "fw", statekey.Applying).String()] = map[string]any{"text": "2.0",
						"validity": "valid"}
				}
			})
			if err := to.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("a power-on %s: Restore = %v, want ErrSnapshot", what, err)
			}
		}
	})
}

// A state holds a choice at its first value where it holds none, and no value that the choice cannot have.
func TestChoiceState(t *testing.T) {
	hw := choosingHardware()
	hold := func(texts ...string) map[statekey.Key]machine.Value {
		s := powered()
		for i, k := range []statekey.Key{modeActive, modeStaged, modePassed} {
			if i < len(texts) && texts[i] != "" {
				s[k] = valid(texts[i])
			}
		}
		return s
	}
	failed := hold("Smart")
	failed[modeActive] = machine.Value{Text: "Smart", Validity: machine.Failed}
	liveStaged := with(powered(), statekey.Slot("card", "live", statekey.Pending), "on")
	coldPassed := with(with(powered(), statekey.Slot("card", "cold", statekey.Pending), "on"),
		statekey.Slot("card", "cold", statekey.Passed), "1")
	for what, c := range map[string]struct {
		state map[statekey.Key]machine.Value
		ok    bool
	}{
		"none":                             {hold(), true},
		"another than the first":           {hold("Spare"), true},
		"a staged value and a count":       {hold("Spare", "Smart", "2"), true},
		"a value that is none":             {hold("Other"), false},
		"a staged value that is none":      {hold("Smart", "Other"), false},
		"the active value staged":          {hold("Smart", "Smart"), false},
		"a count of nothing staged":        {hold("Smart", "", "1"), false},
		"a count of none":                  {hold("Smart", "Plain", "0"), false},
		"a count of all":                   {hold("Smart", "Plain", "3"), false},
		"a count of more digits":           {hold("Smart", "Plain", "10"), false},
		"a count that is no number":        {hold("Smart", "Plain", "a"), false},
		"a value that failed":              {failed, false},
		"a staged one that is never":       {liveStaged, false},
		"a count of a choice of one reset": {coldPassed, false},
	} {
		tryNew(t, what, machine.Config{SKU: "rig", Hardware: hw, State: c.state}, c.ok)
	}
	m := build(t, rigOpts{hw: hw, state: hold("Spare", "Plain", "1")})
	if got := chosen(m, "mode"); got != [3]string{"Spare", "Plain", "1"} {
		t.Errorf("a machine started with a choice holds %q", got)
	}
	for k, want := range map[statekey.Key]bool{modeActive: true, modeStaged: true, modePassed: true, hostStopped: true,
		statekey.Slot("card", "live", statekey.Pending): false, statekey.Slot("card", "cold", statekey.Passed): false} {
		if got := m.MayHold(k); got != want {
			t.Errorf("MayHold(%s) = %v, want %v", k, got, want)
		}
	}
	t.Run("a snapshot of before there were choices", func(t *testing.T) {
		old := build(t, rigOpts{hw: rigHardware()})
		applied(t, m, made("Plain"))
		mustRestore(t, m, saved(t, old))
		if got := chosen(m, "mode"); got != [3]string{"Smart"} {
			t.Errorf("the choice is %q, want it at the value it starts at", got)
		}
	})
}

// A computer that its hardware keeps from running has power and nothing else, until it is judged again.
func TestHalted(t *testing.T) {
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	nmi := hostOp(bmc, machine.NMI)
	kill := func(n uint64) backend.Order { return anOrder(backend.Kill, n) }
	halts := func(t *testing.T, delays map[string]machine.Delays, state map[statekey.Key]machine.Value) (*machine.Core,
		*clock.Driven, *machinetest.Backend) {
		t.Helper()
		m, clk := driven(t, rigOpts{hw: choosingHardware(), state: state, hosts: none(machine.OSHonours), delays: delays})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		return m, clk, b
	}
	isHalted := func(t *testing.T, m machine.Machine, when string) {
		t.Helper()
		wantValue(t, m, hostPower, statekey.PowerOn, when)
		wantValue(t, m, hostBoot, statekey.BootNone, when)
		wantValue(t, m, hostStopped, "card.mode.active", when)
	}
	runs := func(t *testing.T, m machine.Machine, when string) {
		t.Helper()
		unhalted(t, m, when)
		wantValue(t, m, hostBoot, cpuInit, when)
	}
	t.Run("a power-on", func(t *testing.T) {
		m, clk, b := halts(t, nil, with(standby(), hostBoot, complete))
		applied(t, m, made("Plain"), hostOn)
		clk.Advance(time.Hour)
		isHalted(t, m, "an hour after the power-on")
		if ok, _ := m.Settled(); !ok {
			t.Error("a halted computer is not at rest")
		}
		applied(t, m, made("Smart"))
		isHalted(t, m, "once the choice is made active, and before a reset")
		applied(t, m, reset)
		runs(t, m, "after a reset")
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
	})
	t.Run("the end of a reset", func(t *testing.T) {
		for _, c := range []machine.Command{reset, cycle, hostCycle(operator, machine.ACCycle)} {
			m, clk, b := halts(t, slow, standby())
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, made("Plain"))
			unhalted(t, m, "of a computer that runs")
			applied(t, m, c)
			clk.Advance(time.Hour)
			isHalted(t, m, "after the reset")
			applied(t, m, made("Smart"), c)
			unhalted(t, m, "through a reset")
			clk.Advance(6 * time.Second)
			applied(t, m, nmi)
			wantOrders(t, b, anOrder(backend.Start, 1), kill(1), anOrder(backend.Start, 2), anOrder(backend.NMI, 2))
		}
	})
	t.Run("a reset of the guest's own", func(t *testing.T) {
		m, _, b := halts(t, nil, standby())
		applied(t, m, hostOn, bootReq("Pxe", "", false), made("Plain"), resetItself(1))
		isHalted(t, m, "after the guest reset itself")
		refusedBy(t, m, resetItself(1), "stale-start")
		wantOrders(t, b, anOrder(backend.Start, 1), kill(1))
	})
	t.Run("what ends it", func(t *testing.T) {
		m, clk, _ := halts(t, map[string]machine.Delays{"host": {Off: 3 * time.Second}}, standby())
		applied(t, m, made("Plain"), hostOn, hostOff)
		wantValue(t, m, hostPower, statekey.PoweringOff, "with a power-off under way")
		wantValue(t, m, hostStopped, "card.mode.active", "with a power-off under way")
		restoresInto(t, m, rigOpts{hw: choosingHardware(), hosts: none(machine.OSHonours)}, "the power-off of a halted computer")
		clk.Advance(3 * time.Second)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the end of a power-off")
		unhalted(t, m, "at the end of a power-off")
		applied(t, m, hostOn)
		isHalted(t, m, "on again")
		applied(t, m, feedOff)
		unhalted(t, m, "without AC")
	})
	t.Run("a loss of AC that its chart does not take ends it too", func(t *testing.T) {
		hw := choosingHardware()
		c := hw.Statechart["host"]
		c.ParentEvents = nil
		hw.Statechart["host"] = c
		m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, made("Plain"), hostOn, feedOff)
		unhalted(t, m, "without AC")
	})
	t.Run("its OS takes no request, nor has it any", func(t *testing.T) {
		hosts := map[string]machine.Host{"host": {OS: machine.OSHonours}}
		m, clk := driven(t, rigOpts{hw: choosingHardware(), state: with(standby(), hostBoot, statekey.BootNone), hosts: hosts})
		applied(t, m, made("Plain"), hostOn)
		seq := m.View().Seq()
		applied(t, m, shutdown, hostOp(bmc, machine.Restart), hostOp(bmc, machine.Button), nmi, hostOn)
		refusedBy(t, m, cmd(operator, machine.ConsoleWrite{Computer: "host", Text: "x"}), "not-running")
		clk.Advance(time.Hour)
		nothingPublished(t, m, seq, "a request to a halted computer's OS")
	})
	t.Run("a computer that comes on with AC finds what the return of AC made", func(t *testing.T) {
		for _, c := range []struct {
			key      statekey.Key
			from, to string
			staged   machine.Command
		}{
			{modeActive, "Smart", "Plain", chose("Plain")},
			{modeActive, "Plain", "Smart", chose("Smart")},
			{bioActive, "1.0", "Plain", stageImage("bios", "Plain")},
			{bioActive, "Plain", "1.0", stageImage("bios", "1.0")},
		} {
			hw := choosingHardware("ac-cycle")
			hw.Hosts["host"] = platform.Host{StartsWhile: "mirror(" + c.key.String() + ") != Plain"}
			comesOn(hw)
			m, _ := driven(t, rigOpts{hw: hw, state: with(powered(), c.key, c.from), hosts: none(machine.OSHonours)})
			applied(t, m, c.staged, feedOff, feedOn)
			if c.to == "Plain" {
				wantValue(t, m, hostPower, statekey.PowerOn, "on with AC")
				wantValue(t, m, hostStopped, c.key.String(), "on with AC")
			} else {
				runs(t, m, "on with AC")
			}
		}
	})
	t.Run("a hold for the BIOS", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware("host-reset"), state: standby(), hosts: none(machine.OSHonours)})
		a := asker{make(chan uint64, 8)}
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		if err := m.AttachBIOS("host", a); err != nil {
			t.Fatal(err)
		}
		applied(t, m, hostOn)
		ask := a.next(t)
		applied(t, m, chose("Plain"), reset)
		isHalted(t, m, "after a reset in the hold")
		refusedBy(t, m, answer(ask, machine.Boot{}), "stale-ask")
		applied(t, m, chose("Smart"), reset)
		applied(t, m, answer(a.next(t), machine.Boot{}), nmi)
		runs(t, m, "once the BIOS let it start")
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
	})
}

func TestHaltedState(t *testing.T) {
	hosts := none(machine.OSHonours)
	o := rigOpts{hw: choosingHardware(), hosts: hosts}
	m, _ := driven(t, rigOpts{hw: choosingHardware(), state: standby(), hosts: hosts})
	applied(t, m, made("Plain"), hostOn)
	blob := saved(t, m)
	t.Run("it survives a save and a restore, over a guest that runs", func(t *testing.T) {
		restoresInto(t, m, o, "a halted machine")
		to, clk := driven(t, rigOpts{hw: choosingHardware(), state: standby(), hosts: hosts})
		b := machinetest.NewBackend()
		attachTo(t, to, "host", b)
		applied(t, to, hostOn)
		mustRestore(t, to, blob)
		clk.Advance(time.Hour)
		wantValue(t, to, hostStopped, "card.mode.active", "restored")
		wantValue(t, to, hostBoot, statekey.BootNone, "restored")
		applied(t, to, hostOff, made("Smart"), hostOn, hostOp(bmc, machine.NMI))
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.Kill, 1), anOrder(backend.Start, 2),
			anOrder(backend.NMI, 2))
	})
	t.Run("a backend attached to it has nothing to run", func(t *testing.T) {
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, made("Smart"), hostCycle(bmc, machine.HostReset), hostOp(bmc, machine.NMI))
		wantOrders(t, b, anOrder(backend.Start, 1), anOrder(backend.NMI, 1))
	})
	t.Run("a state that is none is refused", func(t *testing.T) {
		state := func(f func(state map[string]any)) []byte {
			return mutate(t, blob, func(v map[string]any) { f(stateOf(v)) })
		}
		text := func(k statekey.Key, text string) func(map[string]any) {
			return func(s map[string]any) { s[k.String()] = map[string]any{"text": text, "validity": "valid"} }
		}
		due := func(event string) []byte {
			return mutate(t, blob, func(v map[string]any) {
				v["scheduled"] = []any{map[string]any{"due": epoch.Add(time.Second).Format(time.RFC3339Nano), "target": "host",
					"event": event}}
			})
		}
		to := build(t, o)
		for what, bad := range map[string][]byte{
			"halted by another key": state(text(hostStopped, "card.cold.active")),
			"halted and off":        state(text(hostPower, statekey.PowerOff)),
			"halted and in POST":    state(text(hostBoot, complete)),
			"halted and in a reset": due("host-reset"),
			"halted and asking":     due("bios-ask"),
			"no state":              mutate(t, blob, func(v map[string]any) { delete(v, "state") }),
			"on, and in no POST":    state(func(s map[string]any) { delete(s, hostStopped.String()) }),
		} {
			if err := to.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("%s: Restore = %v, want ErrSnapshot", what, err)
			}
		}
		if err := build(t, rigOpts{hosts: hosts}).Restore(bytes.NewReader(blob)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("a halt of a computer that runs always: Restore = %v, want ErrSnapshot", err)
		}
	})
	t.Run("a machine that starts with it settles so", func(t *testing.T) {
		state := map[statekey.Key]machine.Value{hostPower: valid(statekey.PowerOn), modeActive: valid("Plain"),
			gpuActive: valid("1.0"), bioActive: valid("1.0")}
		hw := choosingHardware()
		c := hw.Statechart["host"]
		c.Guards = nil
		hw.Statechart["host"] = c
		cfg := machine.Config{SKU: "rig", Hardware: hw, State: state, Hosts: hosts}
		start, still, err := machine.Start(cfg, "host")
		if err != nil || start[hostStopped] != valid("card.mode.active") || slices.Contains(still, hostStopped) {
			t.Fatalf("Start = %v, still %v, %v; want the computer halted", start, still, err)
		}
		cfg.State = start
		tryNew(t, "the state it settled in", cfg, true)
		cfg.State = maps.Clone(state)
		cfg.State[modeActive] = valid("Smart")
		if start, _, err := machine.Start(cfg, "host"); err != nil || start[hostPower] != valid(statekey.PowerOn) {
			t.Errorf("a computer that may run: Start = %v, %v", start, err)
		} else if why, held := start[hostStopped]; held {
			t.Errorf("a computer that may run is halted by %+v", why)
		}
		for _, c := range []struct{ active, staged, halted string }{{"Smart", "Plain", ""},
			{"Plain", "Smart", "card.mode.active"}} {
			cfg := machine.Config{SKU: "rig", Hardware: choosingHardware("dc-cycle"), State: maps.Clone(state), Hosts: hosts}
			cfg.Hardware.Statechart = hw.Statechart
			cfg.State[modeActive], cfg.State[modeStaged] = valid(c.active), valid(c.staged)
			start, _, err := machine.Start(cfg, "host")
			if err != nil || start[modeActive].Text != c.active || start[modeStaged].Text != c.staged ||
				start[hostStopped].Text != c.halted {
				t.Fatalf("Start with %s staged of %s = %v, %v; want both kept, and it halted by %q", c.staged, c.active, start,
					err, c.halted)
			}
			cfg.State = start
			tryNew(t, "the state it settled in with "+c.staged+" staged", cfg, true)
		}
		waits := machine.Config{SKU: "rig", Hardware: hw, State: maps.Clone(state), Hosts: hosts}
		waits.State[modeActive], waits.State[modeStaged], waits.State[modePassed] = valid("Smart"), valid("Plain"), valid("2")
		if start, _, err := machine.Start(waits, "host"); err != nil || start[modePassed].Text != "2" ||
			start[modeActive].Text != "Smart" || start[hostStopped].Text != "" {
			t.Errorf("Start two resets into a mode = %v, %v; want the count kept, and no reset made", start, err)
		}
		state[hostBoot] = valid(complete)
		cfg.State = state
		if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrMidBoot) {
			t.Errorf("a computer that a capture shows booted, and that is halted: Start = %v, want ErrMidBoot", err)
		}
	})
}

// forced is the host's controller cycling its power past its guards.
var forced = cmd(bmc, machine.Reset{Target: "host", Class: machine.DCCycle, Forced: true})

func TestForcedCycle(t *testing.T) {
	unpowered := func() map[statekey.Key]machine.Value { return with(powered(), pw("psu1"), statekey.PowerOff) }
	t.Run("it passes the guard that keeps a cycle", func(t *testing.T) {
		m, _ := driven(t, rigOpts{state: unpowered()})
		refusedBy(t, m, hostCycle(bmc, machine.DCCycle), "host.dc-cycle")
		applied(t, m, forced)
		wantValue(t, m, hostResets, "2", "after a forced cycle, a loss of power and a reset")
	})
	t.Run("it does not pass a constraint, nor a reset under way", func(t *testing.T) {
		hw := rigHardware()
		hw.Power.Constraints = map[string]platform.Constraint{"psu-up": {Require: "count(psu, healthy) >= 1", For: "dc-cycle"}}
		m, _ := driven(t, rigOpts{hw: hw, state: unpowered()})
		refusedBy(t, m, forced, "psu-up")
		m, _ = driven(t, rigOpts{delays: slow})
		applied(t, m, hostCycle(bmc, machine.HostReset))
		refusedBy(t, m, forced, "transition")
	})
	t.Run("only a DC cycle is forced", func(t *testing.T) {
		m, _ := driven(t, rigOpts{})
		refusedAll(t, m, machine.Invalid,
			cmd(bmc, machine.Reset{Target: "host", Class: machine.HostReset, Forced: true}),
			cmd(bmc, machine.Reset{Target: "bmc", Class: machine.ControllerReset, Forced: true}))
	})
}

func TestResetWhenOff(t *testing.T) {
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	starting := func() *platform.Hardware {
		hw := choosingHardware("dc-cycle", "dc-cycle")
		h := hw.Hosts["host"]
		h.ResetWhenOff = platform.ResetStarts
		hw.Hosts["host"] = h
		return hw
	}
	starts := func(t *testing.T, state map[statekey.Key]machine.Value, delays map[string]machine.Delays) (*machine.Core,
		*clock.Driven) {
		return driven(t, rigOpts{hw: starting(), state: state, hosts: none(machine.OSHonours), delays: delays})
	}
	t.Run("one that is off stays so where nothing is said", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: choosingHardware(), state: standby()})
		applied(t, m, reset, cycle)
		nothingPublished(t, m, 0, "a reset of a computer that is off")
	})
	t.Run("it comes on, by one DC cycle to its parts", func(t *testing.T) {
		for _, c := range []machine.Command{reset, cycle} {
			m, _ := starts(t, standby(), nil)
			applied(t, m, chose("Plain"), c)
			wantValue(t, m, hostPower, statekey.PowerOn, "after the reset")
			wantValue(t, m, hostBoot, cpuInit, "after the reset")
			wantValue(t, m, modePassed, "1", "after the reset")
			applied(t, m, cycle)
			wantValue(t, m, modeActive, "Plain", "after a cycle of the computer that is on")
		}
	})
	t.Run("an AC cycle leaves it off", func(t *testing.T) {
		m, _ := starts(t, standby(), nil)
		applied(t, m, hostCycle(operator, machine.ACCycle))
		wantValue(t, m, hostPower, statekey.PowerOff, "after an AC cycle")
	})
	t.Run("the reset again asks for what is under way, and a power-off ends it", func(t *testing.T) {
		m, clk := starts(t, standby(), slow)
		applied(t, m, reset)
		wantValue(t, m, hostPower, statekey.PoweringOn, "with the start under way")
		seq := m.View().Seq()
		applied(t, m, reset, cycle, hostOn)
		nothingPublished(t, m, seq, "the request again")
		applied(t, m, hostOff)
		wantValue(t, m, hostPower, statekey.PowerOff, "after the power-off")
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "long after the start would have ended")
	})
	t.Run("the guards of the reset and of the power-on hold it, but for one that is forced", func(t *testing.T) {
		m, _ := starts(t, with(standby(), pw("psu1"), statekey.PowerOff), nil)
		refusedBy(t, m, cycle, "host.dc-cycle")
		refusedBy(t, m, reset, "host.power-on")
		applied(t, m, forced)
		wantValue(t, m, hostPower, statekey.PowerOn, "after a forced cycle")
		wantValue(t, m, nodePower, statekey.Main, "after a forced cycle")
	})
	t.Run("a constraint of the reset or of the power-on holds it, forced or not", func(t *testing.T) {
		for request, held := range map[string][]machine.Command{"power-on": {reset, cycle, forced}, "host-reset": {reset},
			"dc-cycle": {cycle, forced}} {
			hw := starting()
			hw.Power.Constraints = map[string]platform.Constraint{"psu-up": {Require: "count(psu, healthy) >= 1", For: request}}
			m, _ := driven(t, rigOpts{hw: hw, state: with(standby(), statekey.Region("psu1", statekey.HealthRegion),
				statekey.HealthCritical), hosts: none(machine.OSHonours)})
			for _, c := range held {
				refusedBy(t, m, c, "psu-up")
			}
			wantValue(t, m, hostPower, statekey.PowerOff, "held by a constraint of "+request)
		}
	})
	t.Run("without AC it stays off, whether a guard holds it too or not", func(t *testing.T) {
		unguarded := starting()
		c := unguarded.Statechart["host"]
		c.Guards = nil
		unguarded.Statechart["host"] = c
		for _, hw := range []*platform.Hardware{starting(), unguarded} {
			m, _ := driven(t, rigOpts{hw: hw, state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, feedOff, hostCycle(operator, machine.HostReset))
			refusedBy(t, m, hostCycle(operator, machine.DCCycle), "ac-off")
			wantValue(t, m, hostPower, statekey.PowerOff, "without AC")
		}
	})
}

// FuzzRestoreChoices holds, of a machine with choices and a computer they halt, that Restore refuses any bytes with one of its
// errors, or restores a state that is saved as it was restored, and from which the machine runs on to one that restores too. A
// snapshot may leave a choice out, which FuzzRestore would take for a change.
func FuzzRestoreChoices(f *testing.F) {
	o := rigOpts{hw: choosingHardware(), state: standby(), hosts: none(machine.OSHonours)}
	m, clk := driven(f, o)
	add := func(cs ...machine.Command) {
		applied(f, m, cs...)
		f.Add(saved(f, m))
	}
	add(chose("Plain"), hostOn, hostCycle(bmc, machine.HostReset))
	clk.Advance(time.Hour)
	add(hostCycle(bmc, machine.DCCycle), hostCycle(bmc, machine.DCCycle))
	add(chose("Spare"), hostOff)
	f.Add(saved(f, build(f, rigOpts{state: standby()})))
	again, late := driven(f, rigOpts{hw: o.hw, hosts: o.hosts, delays: slow})
	attachTo(f, again, "host", machinetest.NewBackend())
	applied(f, again, restart, turnedOff(1))
	late.Advance(4 * time.Second)
	f.Add(saved(f, again))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := driven(t, o)
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			if !slices.ContainsFunc(sentinels, func(e error) bool { return errors.Is(err, e) }) {
				t.Fatalf("Restore refused with %v, wrapping none of its errors", err)
			}
			return
		}
		restoresInto(t, m, o, "a restored state")
		clk.Advance(time.Hour)
		for _, c := range []machine.Command{chose("Plain"), hostOn, hostCycle(bmc, machine.HostReset), feedOff, feedOn, hostOn} {
			m.Do(c)
		}
		restoresInto(t, m, o, "the state the machine ran on to")
	})
}
