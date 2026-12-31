// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// manyFed is the rig on three feeds: each of the first two feeds a supply of its own, and both a third supply. The second
// supply carries a blower with no chart, and has a fan charted under it that takes no loss of AC. The third feed feeds nothing.
func manyFed() *platform.Hardware {
	hw := rigHardware()
	hw.Components["psu1"] = platform.Component{Kind: "psu", Firmware: []string{"fw"}}
	hw.Components["psu2"] = platform.Component{Kind: "psu", Firmware: []string{"fw"}}
	hw.Components["psu3"] = platform.Component{Kind: "psu"}
	hw.Components["blower"] = platform.Component{Kind: "blower", Board: "psu2", Firmware: []string{"fw"}}
	hw.Components["psufan"] = platform.Component{Kind: "fan"}
	hw.FirmwareRules["psu.fw"] = platform.FirmwareRule{RealisedBy: "ac-cycle"}
	hw.FirmwareRules["blower.fw"] = platform.FirmwareRule{RealisedBy: "ac-cycle"}
	hw.Statechart["psu2"], hw.Statechart["psu3"] = hw.Statechart["psu1"], hw.Statechart["psu1"]
	hw.Statechart["psu2"].ParentEvents["power-on"] = "propagate"
	hw.Statechart["psufan"] = chart("psu2", []string{statekey.PowerRegion, statekey.BootProgress},
		map[string]string{"power-on": "propagate"}, nil)
	hw.Power.Sources = map[string]platform.PowerSource{
		"feed-a": {External: true}, "feed-b": {External: true}, "feed-c": {External: true}}
	hw.Power.Graph = map[string][]string{"feed-a": {"psu1", "psu3"}, "feed-b": {"psu2", "psu3"}}
	return hw
}

// feedParts are the parts of manyFed that a feed feeds, or that hang on one that it does.
var feedParts = []string{"psu1", "psu2", "psu3", "psufan"}

var fanBoot = statekey.Region("psufan", statekey.BootProgress)

// onFeeds is the machine of hw, on.
func onFeeds(t testing.TB, hw *platform.Hardware, o rigOpts) *machine.Core {
	t.Helper()
	o.hw = hw
	if o.state == nil {
		o.state = powered()
	}
	for _, p := range feedParts {
		if _, charted := hw.Statechart[p]; charted {
			o.state[pw(p)] = valid(statekey.PowerOn)
		}
	}
	if _, charted := hw.Statechart["psufan"]; charted {
		o.state[fanBoot] = valid("Spinning")
	}
	return build(t, o)
}

func lose(feed string) machine.Command   { return cmd(operator, machine.Feed{Feed: feed}) }
func regain(feed string) machine.Command { return cmd(operator, machine.Feed{Feed: feed, On: true}) }

// inputs are which of the feed parts have power, and the unit's power and the host's.
func inputs(m *machine.Core) string {
	v := m.View()
	out := ""
	for _, k := range append([]statekey.Key{nodePower, hostPower}, mapPw(feedParts)...) {
		is, _ := v.Value(k)
		out += is.Text + " "
	}
	return out[:len(out)-1]
}

func wantInputs(t *testing.T, m *machine.Core, after, want string) {
	t.Helper()
	if got := inputs(m); got != want {
		t.Errorf("after %s the unit, the host, psu1..3 and the supply's fan are %q, want %q", after, got, want)
	}
}

func TestFeedOfMany(t *testing.T) {
	t.Run("a lost feed takes the input of what it alone feeds, and of what hangs on that, and nothing else", func(t *testing.T) {
		m := onFeeds(t, manyFed(), rigOpts{})
		applied(t, m, lose("feed-b"), lose("feed-b"))
		wantBatches(t, allBatches(t, m), batch(lose("feed-b"), epoch,
			set(pw("psu2"), statekey.PowerOff), set(pw("psufan"), statekey.PowerOff), set(fanBoot, statekey.BootNone),
			set(statekey.Region("psufan", statekey.BootProgressSince), stampAt(epoch))))
		seq := m.View().Seq()
		applied(t, m, regain("feed-b"), regain("feed-b"))
		wantBatches(t, since(t, m, seq), batch(regain("feed-b"), epoch,
			set(pw("psu2"), statekey.PowerOn), set(pw("psufan"), statekey.PowerOn)))
	})
	t.Run("the last feed lost takes the AC, whichever it is, and any one back returns it", func(t *testing.T) {
		const off = "ac-off off off off off off"
		for _, c := range []struct{ lost, back []string }{
			{[]string{"feed-a", "feed-b", "feed-c"}, []string{"feed-b", "feed-a", "feed-c"}},
			{[]string{"feed-c", "feed-b", "feed-a"}, []string{"feed-a", "feed-c", "feed-b"}},
		} {
			m := onFeeds(t, manyFed(), rigOpts{})
			before := map[string]string{"feed-a": "standby off on off on off", "feed-b": "standby off off on on on"}
			applied(t, m, lose(c.lost[0]), lose(c.lost[1]))
			if v := read(m.View(), hostPower, nodePower); v[hostPower] != valid("on") || v[nodePower] != valid("main") {
				t.Errorf("with %s left: %v, want the host on", c.lost[2], v)
			}
			applied(t, m, lose(c.lost[2]))
			wantInputs(t, m, "every loss", off)
			applied(t, m, regain(c.back[0]))
			wantInputs(t, m, "the return of "+c.back[0], before[c.back[0]])
			applied(t, m, regain(c.back[1]), regain(c.back[2]))
			wantInputs(t, m, "every return", "standby off on on on on")
		}
	})
	t.Run("the return of a further feed is nothing to what has its power", func(t *testing.T) {
		m := onFeeds(t, manyFed(), rigOpts{})
		applied(t, m, lose("feed-a"), lose("feed-b"), lose("feed-c"), regain("feed-a"), hostOn)
		seq := m.View().Seq()
		applied(t, m, regain("feed-c"))
		nothingPublished(t, m, seq, "the return of a feed that feeds nothing")
		applied(t, m, regain("feed-b"))
		wantBatches(t, since(t, m, seq), batch(regain("feed-b"), epoch,
			set(pw("psu2"), statekey.PowerOn), set(pw("psufan"), statekey.PowerOn)))
	})
}

// Supplies without input count as failed ones do: they gate the requests the hardware says, and stop nothing that runs.
func TestFeedLeavesTooFew(t *testing.T) {
	for name, uncharted := range map[string]bool{"supplies with a power region": false, "supplies with none": true} {
		t.Run(name, func(t *testing.T) {
			hw := manyFed()
			hw.Power.Constraints = map[string]platform.Constraint{
				"psu-min": {Require: "count(psu, healthy) >= 3", For: "dc-cycle"}}
			if uncharted {
				for _, p := range append([]string{"psu1"}, feedParts...) {
					delete(hw.Statechart, p)
				}
				hw.Statechart["host"].Guards["power-on"] = "mirror(fan1.power) == on"
				delete(hw.Statechart["host"].Guards, "dc-cycle")
			}
			state := powered()
			if uncharted {
				delete(state, pw("psu1"))
			}
			m := onFeeds(t, hw, rigOpts{state: state})
			dc := cmd(bmc, machine.Reset{Target: "host", Class: machine.DCCycle})
			applied(t, m, dc, lose("feed-b"))
			if v := read(m.View(), hostPower); v[hostPower] != valid(statekey.PowerOn) {
				t.Errorf("the host is %v with too few supplies left, want it to run on", v[hostPower])
			}
			if r := m.Do(dc); r != (machine.Result{Outcome: machine.Refused, Constraint: "psu-min"}) {
				t.Errorf("a DC cycle with too few supplies = %+v, want it refused by psu-min", r)
			}
			applied(t, m, regain("feed-b"), dc)
		})
	}
	t.Run("a supply with no power region is not sampled without its feed, nor once restored so", func(t *testing.T) {
		hw := manyFed()
		delete(hw.Statechart, "psu2")
		delete(hw.Statechart, "psufan")
		hw.Signals = map[string]platform.Signal{"psu1.temp": {From: "1"}, "psu2.temp": {From: "1"}}
		m := onFeeds(t, hw, rigOpts{})
		want := func(after string, want2 machine.Validity) {
			t.Helper()
			temp1, temp2 := statekey.Quantity("psu1.temp"), statekey.Quantity("psu2.temp")
			v := read(m.View(), temp1, temp2)
			if v[temp1].Validity != machine.Valid || v[temp2].Validity != want2 {
				t.Errorf("after %s the supplies read %v, want the second %s", after, v, want2)
			}
		}
		applied(t, m, lose("feed-b"))
		want("the loss", machine.Unpowered)
		blob := saved(t, m)
		applied(t, m, regain("feed-b"))
		want("the return", machine.Valid)
		if err := m.Restore(bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		want("the restore", machine.Unpowered)
	})
}

// What has no input goes through nothing until its own feed is back, which is an AC cycle to it alone.
func TestFeedIsAnACCycleToItsParts(t *testing.T) {
	version := func(part, slot string) statekey.Key { return statekey.Slot(part, "fw", slot) }
	parts := []string{"psu1", "psu2", "blower"}
	staged := func(t *testing.T) *machine.Core {
		state := powered()
		for _, p := range parts {
			state[version(p, statekey.Active)] = valid("1.0")
		}
		m := onFeeds(t, manyFed(), rigOpts{state: state, supplied: []string{"psu1", "psu2", "blower"}})
		for _, p := range parts {
			applied(t, m, stageImage(p, "2.0"))
		}
		return m
	}
	// is what each part runs and how often its power came back.
	is := func(m *machine.Core) (out []string) {
		for _, p := range parts {
			v := read(m.View(), version(p, statekey.Active), statekey.Region(p, statekey.Supplies))
			out = append(out, v[version(p, statekey.Active)].Text+"/"+v[statekey.Region(p, statekey.Supplies)].Text)
		}
		return out
	}
	acCycle := hostCycle(operator, machine.ACCycle)
	for _, c := range []struct {
		name string
		acts []machine.Command
		want []string
	}{
		{"a loss alone", []machine.Command{lose("feed-b")}, []string{"1.0/", "1.0/", "1.0/"}},
		{"a loss and a return", []machine.Command{lose("feed-b"), regain("feed-b")}, []string{"1.0/", "2.0/1", "2.0/1"}},
		{"an AC cycle, which gives back no lost feed", []machine.Command{lose("feed-b"), acCycle},
			[]string{"2.0/1", "1.0/", "1.0/"}},
		{"a return after an AC cycle", []machine.Command{lose("feed-b"), acCycle, regain("feed-b")},
			[]string{"2.0/1", "2.0/1", "2.0/1"}},
		{"the first feed back of all", []machine.Command{lose("feed-a"), lose("feed-b"), lose("feed-c"), regain("feed-a")},
			[]string{"2.0/1", "1.0/", "1.0/"}},
		{"a reseat of a supply with no input",
			[]machine.Command{lose("feed-b"), cmd(operator, machine.Reseat{Component: "psu2"})},
			[]string{"1.0/", "1.0/", "1.0/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := staged(t)
			applied(t, m, c.acts...)
			if got := is(m); !slices.Equal(got, c.want) {
				t.Errorf("psu1, its fellow and the blower on that run and count %q, want %q", got, c.want)
			}
		})
	}
	t.Run("the host's power-on brings no supply up that has no input", func(t *testing.T) {
		hw := manyFed()
		hw.Statechart["psu2"] = chart("host", []string{statekey.PowerRegion}, hw.Statechart["psu2"].ParentEvents, nil)
		m := onFeeds(t, hw, rigOpts{})
		applied(t, m, lose("feed-b"), hostOff, hostOn)
		wantInputs(t, m, "a power-on with the feed lost", "main on on off on off")
	})
	t.Run("a choice of a supply is made by the return of its own feed", func(t *testing.T) {
		hw := manyFed()
		c := hw.Components["psu2"]
		c.Choices = map[string]platform.Choice{"mode": {Values: []string{"a", "b"}, RealisedBy: platform.ResetSteps{"ac-cycle"}}}
		hw.Components["psu2"] = c
		m := onFeeds(t, hw, rigOpts{})
		made := func(after, want string) {
			t.Helper()
			k := statekey.Slot("psu2", "mode", statekey.Active)
			if got := read(m.View(), k)[k].Text; got != want {
				t.Errorf("after %s the choice is %q, want %q", after, got, want)
			}
		}
		choose := func(slot, value string) machine.Command {
			return cmd(operator, machine.Choose{Component: "psu2", Choice: "mode", Slot: slot, Value: value})
		}
		applied(t, m, choose(statekey.Active, "a"), choose(statekey.Pending, "b"), lose("feed-b"), acCycle)
		made("an AC cycle with the feed lost", "a")
		applied(t, m, regain("feed-b"))
		made("the return", "b")
	})
	t.Run("a part charted under a supply hears of the return only what the supply passes on", func(t *testing.T) {
		hw := manyFed()
		hw.Statechart["psufan"] = chart("psu2", []string{statekey.PowerRegion, statekey.BootProgress},
			map[string]string{"ac-restore": "power-on"}, nil)
		m := onFeeds(t, hw, rigOpts{})
		applied(t, m, lose("feed-b"), regain("feed-b"))
		wantInputs(t, m, "the return", "main on on on on off")
	})
	t.Run("a flash of a supply is cut as its feed goes", func(t *testing.T) {
		hw := manyFed()
		hw.Wiring["bmc"] = platform.Wiring{Power: "host", Flash: []string{"gpu1", "bios", "psu*"}}
		m := onFeeds(t, hw, rigOpts{})
		flash := func(part string) machine.Command {
			return cmd(bmc, machine.Flash{Images: []machine.FlashImage{
				{Component: part, Firmware: "fw", Version: "3.0", For: time.Minute}}})
		}
		applied(t, m, flash("psu1"), flash("psu2"), lose("feed-b"))
		v := read(m.View(), version("psu1", statekey.Applying), version("psu2", statekey.Applying),
			statekey.Faulted("psu2", statekey.FaultFallback))
		want := map[statekey.Key]machine.Value{version("psu1", statekey.Applying): valid("3.0"),
			statekey.Faulted("psu2", statekey.FaultFallback): valid(statekey.FaultFallback)}
		if !maps.Equal(v, want) {
			t.Errorf("the flashes are %v, want %v", v, want)
		}
	})
	t.Run("a counter and a condition go with the input of their own part", func(t *testing.T) {
		hw := manyFed()
		hw.Signals = map[string]platform.Signal{"psu1.in": {From: "counter(1)"}, "psu2.in": {From: "counter(1)"}}
		hw.Counters = map[string]platform.CounterRow{"in": {Signals: []string{"psu*.in"}, Lives: platform.InMachine,
			ResetOn: []string{"ac-restore"}}}
		hw.Faults = platform.Faults{ConditionClearedOn: []string{"ac-loss"}}
		state := powered()
		in1, in2 := statekey.Quantity("psu1.in"), statekey.Quantity("psu2.in")
		state[in1], state[in2] = valid("5"), valid("5")
		m := onFeeds(t, hw, rigOpts{state: state})
		warn := func(part string) machine.Command {
			return cmd(operator, machine.Condition{Component: part, Health: statekey.HealthWarning})
		}
		seen := func() [4]string {
			v := read(m.View(), in1, in2, statekey.Region("psu1", statekey.HealthRegion),
				statekey.Region("psu2", statekey.HealthRegion))
			return [4]string{v[in1].Text, v[in2].Text, v[statekey.Region("psu1", statekey.HealthRegion)].Text,
				v[statekey.Region("psu2", statekey.HealthRegion)].Text}
		}
		applied(t, m, warn("psu1"), warn("psu2"), lose("feed-b"))
		if got, want := seen(), [4]string{"5", "5", "warning", "ok"}; got != want {
			t.Errorf("after the loss the counts and healths are %q, want %q", got, want)
		}
		applied(t, m, warn("psu2"), acCycle)
		if got, want := seen(), [4]string{"0", "5", "ok", "warning"}; got != want {
			t.Errorf("after an AC cycle with the feed lost the counts and healths are %q, want %q", got, want)
		}
		applied(t, m, regain("feed-b"))
		if got, want := seen(), [4]string{"0", "0", "ok", "warning"}; got != want {
			t.Errorf("after the return the counts and healths are %q, want %q", got, want)
		}
	})
}

// A part of a computer has its power from its feed and its computer both, so it comes on with whichever is back last.
func TestFeedOfAComputersPart(t *testing.T) {
	// The slot is under a tray that has no power region, and only passes on what the host sends.
	rig := func() *platform.Hardware {
		hw := manyFed()
		hw.Components["tray"], hw.Components["slot"] = platform.Component{Kind: "tray"}, platform.Component{Kind: "slot"}
		passes := map[string]string{"ac-loss": "propagate", "power-on": "propagate", "power-off": "propagate"}
		hw.Statechart["tray"] = chart("host", nil, passes, nil)
		hw.Statechart["slot"] = chart("tray", []string{statekey.PowerRegion}, maps.Clone(passes), nil)
		hw.Power.Graph["feed-b"] = append(hw.Power.Graph["feed-b"], "gpu1", "pex1", "slot")
		return hw
	}
	parts := []string{"gpu1", "pex1", "pexport", "slot"}
	for _, c := range []struct {
		name string
		acts []machine.Command
		want string
	}{
		{"the feed lost", []machine.Command{lose("feed-b")}, statekey.PowerOff},
		{"the feed back beside a host that is on", []machine.Command{lose("feed-b"), regain("feed-b")}, statekey.PowerOn},
		{"the feed back beside a host that is off", []machine.Command{lose("feed-b"), hostOff, regain("feed-b")},
			statekey.PowerOff},
		{"the host on after that", []machine.Command{lose("feed-b"), hostOff, regain("feed-b"), hostOn}, statekey.PowerOn},
		{"the last feed back, the host on by then", []machine.Command{lose("feed-a"), lose("feed-b"), lose("feed-c"),
			regain("feed-a"), hostOn, regain("feed-b")}, statekey.PowerOn},
	} {
		state := powered()
		state[pw("slot")] = valid(statekey.PowerOn)
		m := onFeeds(t, rig(), rigOpts{state: state})
		applied(t, m, c.acts...)
		for _, p := range parts {
			if got := read(m.View(), pw(p))[pw(p)]; got != valid(c.want) {
				t.Errorf("%s: %s is %v, want %s", c.name, p, got, c.want)
			}
		}
	}
	t.Run("a tray that keeps the host's power-on to itself has none for its slot", func(t *testing.T) {
		hw := rig()
		delete(hw.Statechart["tray"].ParentEvents, "power-on")
		state := powered()
		state[pw("slot")] = valid(statekey.PowerOn)
		m := onFeeds(t, hw, rigOpts{state: state})
		applied(t, m, lose("feed-b"), regain("feed-b"))
		if got := read(m.View(), pw("slot"))[pw("slot")]; got != valid(statekey.PowerOff) {
			t.Errorf("the slot is %v, want it off", got)
		}
	})
	t.Run("a tray that has no power itself passes none on until it has", func(t *testing.T) {
		hw := rig()
		hw.Power.Graph["feed-c"] = []string{"tray"}
		state := powered()
		state[pw("slot")] = valid(statekey.PowerOn)
		m := onFeeds(t, hw, rigOpts{state: state})
		applied(t, m, lose("feed-b"), lose("feed-c"), regain("feed-b"))
		if got := read(m.View(), pw("slot"))[pw("slot")]; got != valid(statekey.PowerOff) {
			t.Errorf("with the tray's feed lost the slot is %v, want it off", got)
		}
		applied(t, m, regain("feed-c"))
		if got := read(m.View(), pw("slot"))[pw("slot")]; got != valid(statekey.PowerOn) {
			t.Errorf("with the tray's feed back the slot is %v, want it on", got)
		}
	})
	t.Run("the return is one AC cycle to it", func(t *testing.T) {
		hw := rig()
		gpu := hw.Components["gpu1"]
		gpu.Choices = map[string]platform.Choice{"mode": {Values: []string{"a", "b"},
			RealisedBy: platform.ResetSteps{"dc-cycle", "dc-cycle"}}}
		hw.Components["gpu1"] = gpu
		hw.Signals = map[string]platform.Signal{"gpu1.ons": {From: "counter(1)"}}
		hw.Counters = map[string]platform.CounterRow{
			"on": {Signals: []string{"gpu1.ons"}, Lives: platform.InMachine, ResetOn: []string{"power-on"}}}
		ons, state := statekey.Quantity("gpu1.ons"), powered()
		state[pw("slot")], state[ons] = valid(statekey.PowerOn), valid("5")
		m := onFeeds(t, hw, rigOpts{state: state, supplied: []string{"gpu1"}})
		mode := func(slot string) statekey.Key { return statekey.Slot("gpu1", "mode", slot) }
		applied(t, m, stageImage("gpu1", "2.0"), cmd(operator, machine.Choose{Component: "gpu1", Choice: "mode",
			Slot: statekey.Pending, Value: "b"}), lose("feed-b"), regain("feed-b"))
		supplies := statekey.Region("gpu1", statekey.Supplies)
		got := read(m.View(), gpuActive, supplies, mode(statekey.Active), mode(statekey.Passed), ons)
		want := map[statekey.Key]machine.Value{gpuActive: valid("2.0"), supplies: valid("1"), mode(statekey.Active): valid("a"),
			mode(statekey.Passed): valid("1"), ons: valid("0")}
		if !maps.Equal(got, want) {
			t.Errorf("the part has %v, want %v", got, want)
		}
	})
}

// A supply that is a source feeds while it is fed itself.
func TestFedSource(t *testing.T) {
	// The feeds go to the supplies, and the fan is on both of these; the blower is a fan of the second alone.
	rig := func() *platform.Hardware {
		hw := manyFed()
		for _, p := range []string{"psu1", "psu2"} {
			hw.Power.Sources[p] = platform.PowerSource{}
		}
		hw.Statechart["blower"] = hw.Statechart["fan1"]
		hw.Power.Graph = map[string][]string{"feed-a": {"psu1"}, "feed-b": {"psu2"}, "psu1": {"fan1"}, "psu2": {"fan1", "blower"}}
		return hw
	}
	is := func(m *machine.Core) (out string) {
		v := m.View()
		for _, k := range mapPw([]string{"psu1", "psu2", "fan1", "blower"}) {
			p, _ := v.Value(k)
			out += p.Text + " "
		}
		return out
	}
	start := func(t *testing.T, hw *platform.Hardware) *machine.Core {
		state := powered()
		state[pw("blower")] = valid(statekey.PowerOn)
		return onFeeds(t, hw, rigOpts{state: state})
	}
	for _, c := range []struct {
		name string
		edit func(hw *platform.Hardware)
		acts []machine.Command
		want string
	}{
		{"a supply with no input feeds nothing", nil, []machine.Command{lose("feed-b")}, "on off on off "},
		{"nor do two", nil, []machine.Command{lose("feed-b"), lose("feed-a")}, "off off off off "},
		{"the input back gives what it feeds its power back", nil,
			[]machine.Command{lose("feed-b"), lose("feed-a"), regain("feed-b")}, "off on on on "},
		{"a supply that is out feeds as it did", nil,
			[]machine.Command{cmd(operator, machine.Fault{Target: "psu2", Name: statekey.FaultAbsent})}, "on on on on "},
		{"a source that is no part has its power from elsewhere", func(hw *platform.Hardware) {
			hw.Power.Sources["battery"] = platform.PowerSource{}
			hw.Power.Graph["battery"] = []string{"blower"}
		}, []machine.Command{lose("feed-b")}, "on off on on "},
		{"a supply that nothing feeds has its own", func(hw *platform.Hardware) {
			hw.Power.Graph["feed-b"] = []string{"psu3"}
		}, []machine.Command{lose("feed-b")}, "on on on on "},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := rig()
			if c.edit != nil {
				c.edit(hw)
			}
			m := start(t, hw)
			applied(t, m, c.acts...)
			if got := is(m); got != c.want {
				t.Errorf("the supplies, the fan and the blower are %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a board that feeds itself by a supply it carries goes with its feed alone", func(t *testing.T) {
		hw := rig()
		delete(hw.Statechart, "psu2")
		delete(hw.Statechart, "psufan")
		hw.Components["psu2"] = platform.Component{Kind: "psu", Board: "psu3"}
		hw.Power.Graph = map[string][]string{"feed-b": {"psu3"}, "psu2": {"psu3", "blower"}, "feed-a": {"psu1"}}
		m := start(t, hw)
		applied(t, m, lose("feed-a"))
		if got := is(m); got != "off  on on " {
			t.Errorf("after the loss of another feed they are %q", got)
		}
		applied(t, m, regain("feed-a"), lose("feed-b"))
		if got := is(m) + read(m.View(), pw("psu3"))[pw("psu3")].Text; got != "on  on off off" {
			t.Errorf("after the loss of the feed they and the board are %q", got)
		}
		delete(hw.Power.Graph, "feed-b")
		m = start(t, hw)
		applied(t, m, lose("feed-a"), lose("feed-b"))
		if got := read(m.View(), pw("psu3"))[pw("psu3")]; got != valid(statekey.PowerOn) {
			t.Errorf("a board that no feed feeds is %v after the loss of two others, want it on", got)
		}
	})
}

func TestFeedSnapshot(t *testing.T) {
	restored := func(t *testing.T, m *machine.Core, blob []byte) error {
		t.Helper()
		return m.Restore(bytes.NewReader(blob))
	}
	partial := func(t *testing.T) []byte {
		m := onFeeds(t, manyFed(), rigOpts{})
		applied(t, m, lose("feed-b"), lose("feed-c"))
		return saved(t, m)
	}
	t.Run("a feed lost at the save is lost once restored, and one with AC is not", func(t *testing.T) {
		m := onFeeds(t, manyFed(), rigOpts{})
		whole := saved(t, m)
		if err := restored(t, m, partial(t)); err != nil {
			t.Fatal(err)
		}
		wantInputs(t, m, "a restore", "main on on off on off")
		applied(t, m, lose("feed-a"))
		wantInputs(t, m, "the loss of the feed that was left", "ac-off off off off off off")
		if err := restored(t, m, whole); err != nil {
			t.Fatal(err)
		}
		applied(t, m, lose("feed-a"))
		wantInputs(t, m, "a restore of every feed and the loss of one", "main on off on on on")
	})
	t.Run("only feeds lost beside one that is not are named", func(t *testing.T) {
		m := onFeeds(t, manyFed(), rigOpts{})
		for _, act := range []machine.Command{lose("feed-a"), lose("feed-b"), lose("feed-c")} {
			applied(t, m, act)
		}
		if b := saved(t, m); bytes.Contains(b, []byte("feed-")) {
			t.Errorf("a machine with no AC saves the feeds it lost: %s", b)
		}
	})
	t.Run("feeds that the state or the hardware contradicts are refused", func(t *testing.T) {
		blob := partial(t)
		for name, f := range map[string]func(map[string]any){
			"an unknown feed":           func(v map[string]any) { v["lostFeeds"] = []any{"feed-z"} },
			"a feed given twice":        func(v map[string]any) { v["lostFeeds"] = []any{"feed-b", "feed-b"} },
			"every feed, with AC":       func(v map[string]any) { v["lostFeeds"] = []any{"feed-a", "feed-b", "feed-c"} },
			"none":                      func(v map[string]any) { v["lostFeeds"] = []any{} },
			"a number":                  func(v map[string]any) { v["lostFeeds"] = []any{1} },
			"no list":                   func(v map[string]any) { v["lostFeeds"] = "feed-b" },
			"a feed whose supply is on": func(v map[string]any) { v["lostFeeds"] = []any{"feed-a"} },
		} {
			m := onFeeds(t, manyFed(), rigOpts{})
			if err := restored(t, m, mutate(t, blob, f)); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("%s: %v, want ErrSnapshot", name, err)
			}
		}
		m := onFeeds(t, manyFed(), rigOpts{})
		applied(t, m, lose("feed-a"), lose("feed-b"), lose("feed-c"))
		dark := mutate(t, saved(t, m), func(v map[string]any) { v["lostFeeds"] = []any{"feed-b"} })
		if err := restored(t, m, dark); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("a feed lost beside none, with no AC: %v, want ErrSnapshot", err)
		}
		hw := manyFed()
		for id := range hw.Power.Sources {
			hw.Power.Sources[id] = platform.PowerSource{External: id == "feed-a"}
		}
		one := build(t, rigOpts{hw: hw, state: func() map[statekey.Key]machine.Value {
			s := powered()
			for _, p := range feedParts {
				s[pw(p)] = valid(statekey.PowerOn)
			}
			return s
		}()})
		if err := restored(t, one, blob); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("sources that are no feeds from outside: %v, want ErrSnapshot", err)
		}
	})
}

// The AC takes the power of a computer whose chart does not name its loss too, which counts as any other loss of power.
func TestFeedCountsEveryComputer(t *testing.T) {
	hw := twinHardware()
	hw.Statechart["arm"] = chart("", []string{statekey.PowerRegion}, map[string]string{}, nil)
	state := twinOff()
	state[nodePower], state[hostPower], state[armPower] = valid(statekey.Main), valid(statekey.PowerOn), valid(statekey.PowerOn)
	m := build(t, rigOpts{hw: hw, state: state})
	mustDo(t, m, lose("feed-a"), machine.Applied)
	for _, c := range []string{"host", "arm"} {
		power, resets := statekey.Region(c, statekey.PowerRegion), statekey.Region(c, statekey.Resets)
		v := read(m.View(), power, resets)
		if v[power] != valid(statekey.PowerOff) || v[resets].Text != "1" || machine.PowerCuts(m.View(), c) != 1 {
			t.Errorf("after the loss of AC %s has power %q, resets %q and %d power cuts, want off, 1 and 1", c, v[power].Text,
				v[resets].Text, machine.PowerCuts(m.View(), c))
		}
	}
}
