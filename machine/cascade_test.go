// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	feedOff = cmd(operator, machine.Feed{Feed: "feed-a", On: false})
	feedOn  = cmd(operator, machine.Feed{Feed: "feed-a", On: true})
	hostOn  = cmd(bmc, machine.Power{Computer: "host", Op: machine.On})
	hostOff = cmd(bmc, machine.Power{Computer: "host", Op: machine.Off})
	armOff  = cmd(armBMC, machine.Power{Computer: "arm", Op: machine.Off})
)

func stageImage(component, version string) machine.Command {
	return cmd(operator, machine.WriteSlot{Component: component, Firmware: "fw", Slot: statekey.Pending, Version: version})
}

func reset(from machine.Source, class machine.ResetClass) machine.Command {
	return cmd(from, machine.Reset{Target: "host", Class: class})
}

func resetEnds(class machine.ResetClass) machine.Command {
	return cmd(sched, machine.Reset{Target: "host", Class: class})
}

// holds requires b to carry each of want among its changes.
func holds(t testing.TB, b machine.Batch, want ...machine.Change) {
	t.Helper()
	got := changes(b)
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("batch %+v lacks %+v", got, w)
		}
	}
}

func mapPw(parts []string) []statekey.Key {
	out := make([]statekey.Key, len(parts))
	for i, p := range parts {
		out[i] = pw(p)
	}
	return out
}

// rigClass names which whole state of the rig s holds: "powered", "standby" or "dark"; "" is anything else.
func rigClass(s machine.Instant) string {
	v := read(s, append([]statekey.Key{nodePower}, mapPw(rigParts)...)...)
	on := func(parts ...string) bool {
		for _, p := range rigParts {
			if (v[pw(p)] == valid(statekey.PowerOn)) != slices.Contains(parts, p) {
				return false
			}
		}
		return true
	}
	switch {
	case v[nodePower] == valid(statekey.Main) && on(rigParts...):
		return "powered"
	case v[nodePower] == valid(statekey.Standby) && on("fan1", "sbcard", "psu1"):
		return "standby"
	case v[nodePower] == valid(statekey.ACOff) && on():
		return "dark"
	}
	return ""
}

// AC loss on the only feed takes every region down in one batch, parent first, then children by id, depth first.
func TestACLoss(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-216", func(t *testing.T) {
		t.Run("the whole cascade is one batch with one cause and instant", func(t *testing.T) {
			m := build(t, rigOpts{})
			mustDo(t, m, feedOff, machine.Applied)
			wantBatches(t, allBatches(t, m), batch(feedOff, epoch,
				set(nodePower, statekey.ACOff),
				set(pw("fan1"), statekey.PowerOff),
				set(hostPower, statekey.PowerOff),
				set(hostBoot, statekey.BootNone),
				set(hostSince, stampAt(epoch)), set(hostResets, "1"),
				set(pw("gpu1"), statekey.PowerOff),
				set(pw("nic1"), statekey.PowerOff),
				set(pw("nicport"), statekey.PowerOff),
				set(pw("pex1"), statekey.PowerOff),
				set(pw("pexport"), statekey.PowerOff),
				set(pw("sbcard"), statekey.PowerOff),
				set(pw("psu1"), statekey.PowerOff)))
		})
		t.Run("a feed already off changes nothing and publishes nothing", func(t *testing.T) {
			m := build(t, rigOpts{state: dark()})
			mustDo(t, m, feedOff, machine.Applied)
			if b := allBatches(t, m); len(b) != 0 || m.View().Seq() != 0 {
				t.Errorf("a moot feed published %+v", b)
			}
			if c := rigClass(m.View()); c != "dark" {
				t.Errorf("the rig is %q, want still dark", c)
			}
		})
		t.Run("a reader sees each whole state the feed takes the rig through, and nothing between", lockstep)
		t.Run("AC loss ends a power transition in progress, which never completes", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: 2 * time.Second}}})
			mustDo(t, m, hostOn, machine.Applied)
			if v := read(m.View(), hostPower); v[hostPower] != valid(statekey.PoweringOn) {
				t.Fatalf("host %+v, want powering on", v)
			}
			mustDo(t, m, feedOff, machine.Applied)
			seq := m.View().Seq()
			clk.Advance(5 * time.Second)
			nothingPublished(t, m, seq, "a cancelled transition")
			if c := rigClass(m.View()); c != "dark" {
				t.Errorf("the rig is %q, want dark", c)
			}
		})
	})
}

// lockstep toggles the feed while a reader reports each state it sees; the writer goes on only once the reader
// has seen the state it made, so both whole states are seen every round, and a half state would be too.
func lockstep(t *testing.T) {
	const rounds = 300
	m := build(t, rigOpts{})
	seen := make(chan string)
	done := make(chan struct{})
	defer close(done)
	go func() {
		last := "-"
		for {
			c := rigClass(m.View())
			if c == last {
				select {
				case <-done:
					return
				default:
				}
				continue
			}
			last = c
			select {
			case seen <- c:
			case <-done:
				return
			}
		}
	}()
	await := func(want string) {
		t.Helper()
		deadline := time.After(30 * time.Second)
		for {
			select {
			case c := <-seen:
				if c == "" {
					t.Fatal("a reader saw half a cascade")
				}
				if c == want {
					return
				}
			case <-deadline:
				t.Fatalf("the reader never saw the rig %s", want)
			}
		}
	}
	await("powered")
	for range rounds {
		mustDo(t, m, feedOff, machine.Applied)
		await("dark")
		mustDo(t, m, feedOn, machine.Applied)
		await("standby")
	}
	if b := allBatches(t, m); len(b) != 2*rounds {
		t.Errorf("%d batches, want one per feed change", len(b))
	}
}

// Parent events propagate, transform and stop where a child ignores them, and the node follows its computers.
func TestParentEvents(t *testing.T) {
	t.Run("the last computer off takes the node to standby once its power-off ends", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(hostOff, epoch, set(hostPower, statekey.PoweringOff)))
		seq := m.View().Seq()
		clk.Advance(time.Second)
		wantBatches(t, since(t, m, seq), batch(hostOffEnds, epoch.Add(time.Second),
			set(hostPower, statekey.PowerOff),
			set(hostBoot, statekey.BootNone),
			set(hostSince, stampAt(epoch.Add(time.Second))), set(hostResets, "1"),
			set(pw("gpu1"), statekey.PowerOff),
			set(pw("nic1"), statekey.PowerOff),
			set(pw("nicport"), statekey.PowerOff),
			set(pw("pex1"), statekey.PowerOff),
			set(pw("pexport"), statekey.PowerOff),
			set(nodePower, statekey.Standby)))
		v := read(m.View(), pw("sbcard"), pw("fan1"), pw("psu1"))
		if len(v) != 3 || v[pw("sbcard")] != valid(statekey.PowerOn) ||
			v[pw("fan1")] != valid(statekey.PowerOn) || v[pw("psu1")] != valid(statekey.PowerOn) {
			t.Errorf("standby parts %+v, want all still on: the card ignores the host's power-off", v)
		}
	})
	t.Run("the node stays on main while any computer is on or changing", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		state := twinOff()
		state[nodePower], state[hostPower], state[armPower] = valid(statekey.Main), valid(statekey.PowerOn),
			valid(statekey.PowerOn)
		m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: state,
			delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, armOff, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(armOff, epoch, set(armPower, statekey.PowerOff),
			set(statekey.Region("arm", statekey.Resets), "1")))
		seq := m.View().Seq()
		mustDo(t, m, hostOff, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(hostOff, epoch, set(hostPower, statekey.PoweringOff)))
		seq = m.View().Seq()
		clk.Advance(time.Second)
		wantBatches(t, since(t, m, seq), batch(cmd(sched, machine.Power{Computer: "host", Op: machine.Off}),
			epoch.Add(time.Second), set(hostPower, statekey.PowerOff), set(hostResets, "1"), set(nodePower, statekey.Standby)))
		seq = m.View().Seq()
		mustDo(t, m, armOn, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(armOn, epoch.Add(time.Second),
			set(nodePower, statekey.Main), set(armPower, statekey.PowerOn), firstBoot))
	})
	t.Run("an event goes down a deep chain in order in one batch, and stops below a part that ignores it", func(t *testing.T) {
		const stop = 7
		hw, state, chain := deep(12, stop)
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, hostOff, machine.Applied)
		want := []machine.Change{set(hostPower, statekey.PowerOff), set(hostResets, "1")}
		for _, c := range chain[:stop] {
			want = append(want, set(pw(c), statekey.PowerOff))
		}
		want = append(want, set(nodePower, statekey.Standby))
		wantBatches(t, allBatches(t, m), batch(hostOff, epoch, want...))
		v := read(m.View(), mapPw(chain)...)
		for _, c := range chain[stop:] {
			if v[pw(c)] != valid(statekey.PowerOn) {
				t.Errorf("%s %+v: the event went past the part that ignores it", c, v[pw(c)])
			}
		}
	})
	t.Run("a guard that fails inside a cascade skips its part and everything below it", func(t *testing.T) {
		for _, c := range []struct {
			fan  string
			want string
		}{{statekey.PowerOn, statekey.PowerOn}, {statekey.PowerOff, statekey.PowerOff}} {
			hw, state := guarded()
			state[pw("fan1")] = valid(c.fan)
			m := build(t, rigOpts{hw: hw, state: state})
			mustDo(t, m, hostOn, machine.Applied)
			v := read(m.View(), hostPower, pw("riser"), pw("card"))
			if v[hostPower] != valid(statekey.PowerOn) || v[pw("riser")] != valid(c.want) || v[pw("card")] != valid(c.want) {
				t.Errorf("with the fan %s: %+v, want the riser and its card %s", c.fan, v, c.want)
			}
		}
	})
}

// deep is a host with a chain of n parts, each the parent of the next; the part at stop ignores power-off,
// and those below it would propagate it.
func deep(n, stop int) (*platform.Hardware, map[statekey.Key]machine.Value, []string) {
	hw := &platform.Hardware{
		SKU:        "deep",
		Computers:  map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{},
		Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{"host": chart("", []string{statekey.PowerRegion}, nil, nil)},
	}
	state := map[statekey.Key]machine.Value{nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn)}
	var chain []string
	parent := "host"
	for i := range n {
		id := fmt.Sprintf("d%02d", i)
		events := map[string]string{"power-off": "propagate"}
		if i == stop {
			events = nil
		}
		hw.Components[id] = platform.Component{Kind: "riser"}
		hw.Statechart[id] = chart(parent, []string{statekey.PowerRegion}, events, nil)
		state[pw(id)] = valid(statekey.PowerOn)
		chain = append(chain, id)
		parent = id
	}
	return hw, state, chain
}

// guarded is a host with a riser that powers on with it only while a fan on the standby rail is not off, and a
// card on the riser.
func guarded() (*platform.Hardware, map[statekey.Key]machine.Value) {
	const p = "propagate"
	power := []string{statekey.PowerRegion}
	hw := &platform.Hardware{
		SKU:        "guarded",
		Computers:  map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{"fan1": {Kind: "fan"}, "riser": {Kind: "riser"}, "card": {Kind: "card"}},
		Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", power, nil, nil),
			"fan1": chart("", power, nil, nil),
			"riser": chart("host", power, map[string]string{"power-on": p},
				map[string]string{"power-on": "mirror(fan1.power) != off"}),
			"card": chart("riser", power, map[string]string{"power-on": p}, nil),
		},
	}
	state := map[statekey.Key]machine.Value{nodePower: valid(statekey.Standby), hostPower: valid(statekey.PowerOff),
		pw("riser"): valid(statekey.PowerOff), pw("card"): valid(statekey.PowerOff)}
	return hw, state
}

// Each reset is a command and a transition that ends it after the reset class's time. The parts that follow the
// host's power go down and come back with it; the card on the standby rail does not.
func TestResets(t *testing.T) {
	followers := []string{"gpu1", "nic1", "nicport", "pex1", "pexport"}
	outage := []machine.Change{set(hostPower, statekey.PowerOff), set(hostBoot, statekey.BootNone),
		set(hostSince, stampAt(epoch)), set(hostResets, "2")} // its power goes, and then it is reset
	back := []machine.Change{set(hostPower, statekey.PowerOn)}
	for _, p := range followers {
		outage, back = append(outage, set(pw(p), statekey.PowerOff)), append(back, set(pw(p), statekey.PowerOn))
	}
	back = append(back, firstBoot)
	delays := map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{
		machine.HostReset: time.Second, machine.DCCycle: 2 * time.Second, machine.ACCycle: 3 * time.Second}}}
	for _, c := range []struct {
		name       string
		from       machine.Source
		class      machine.ResetClass
		took       time.Duration
		start, end []machine.Change
	}{
		{"a host reset sends boot progress back and keeps power", bmc, machine.HostReset, time.Second,
			[]machine.Change{set(hostBoot, statekey.BootNone), set(hostSince, stampAt(epoch)), set(hostResets, "1")},
			[]machine.Change{firstBoot}},
		{"a DC cycle drops the host's power, and the parts that follow it, until it ends", bmc, machine.DCCycle,
			2 * time.Second, outage, back},
		{"an AC cycle drops the host's power, and the parts that follow it, until it ends", operator, machine.ACCycle,
			3 * time.Second, outage, back},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{delays: delays})
			r := reset(c.from, c.class)
			mustDo(t, m, r, machine.Applied)
			wantBatches(t, allBatches(t, m), batch(r, epoch, c.start...))
			wantValue(t, m, nodePower, statekey.Main, "during the reset")
			seq := m.View().Seq()
			clk.Advance(c.took - time.Nanosecond)
			if b := since(t, m, seq); len(b) != 0 {
				t.Fatalf("the reset ended early: %+v", b)
			}
			clk.Advance(time.Nanosecond)
			wantBatches(t, since(t, m, seq), batch(resetEnds(c.class), epoch.Add(c.took), c.end...))
			if v := read(m.View(), hostPower, hostBoot); v[hostPower] != valid(statekey.PowerOn) ||
				v[hostBoot] != valid(statekey.BootNone) {
				t.Errorf("after the reset %+v, want the host on at the start of its boot", v)
			}
		})
	}
	t.Run("a reset of a host that is off is moot: applied, with nothing changed or realised", func(t *testing.T) {
		for _, c := range []machine.ResetClass{machine.HostReset, machine.DCCycle} {
			m := build(t, rigOpts{state: standby(), delays: delays})
			applied(t, m, stageImage("bios", "2.0"), reset(bmc, c))
			if b := allBatches(t, m); len(b) != 1 {
				t.Errorf("a %s of an off host published %+v, want only the staged image", c, b[1:])
			}
		}
	})
}

func TestGuardsAndStaging(t *testing.T) {
	t.Run("T-MODEL-217", func(t *testing.T) {
		t.Run("a guard holds while the host is off and releases when it is on", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: dark(), delays: map[string]machine.Delays{"host": {On: 2 * time.Second}}})
			mustDo(t, m, feedOn, machine.Applied)
			wantBatches(t, allBatches(t, m), batch(feedOn, epoch, set(nodePower, statekey.Standby),
				set(pw("fan1"), statekey.PowerOn), set(pw("sbcard"), statekey.PowerOn), set(pw("psu1"), statekey.PowerOn)))
			mustDo(t, m, hostOn, machine.Applied)
			wantBatches(t, since(t, m, 4), batch(hostOn, epoch,
				set(nodePower, statekey.Main), set(hostPower, statekey.PoweringOn)))
			seq := m.View().Seq()
			clk.Advance(2 * time.Second)
			oneBatch(t, m, seq, set(hostPower, statekey.PowerOn), set(pw("gpu1"), statekey.PowerOn),
				set(pw("nic1"), statekey.PowerOn), set(pw("nicport"), statekey.PowerOn), set(pw("pex1"), statekey.PowerOn))
		})
		t.Run("a power-on whose guard is false is refused, naming the guard, with nothing changed", func(t *testing.T) {
			for name, state := range map[string]map[statekey.Key]machine.Value{"no AC": dark(), "the PSU off": standby()} {
				if name == "the PSU off" {
					state[pw("psu1")] = valid(statekey.PowerOff)
				}
				m := build(t, rigOpts{state: state})
				mustDo(t, m, stageImage("gpu1", "x"), machine.Applied)
				// The operator's, as a controller's is refused with no AC before any guard is asked.
				got := m.Do(cmd(operator, hostOn.Act))
				if got.Outcome != machine.Refused || got.Constraint != "host.power-on" {
					t.Errorf("power-on with %s = %+v, want refused by host.power-on", name, got)
				}
				nothingPublished(t, m, 1, "a refused power-on")
			}
		})
		t.Run("a staged image waits through weaker and ignored resets, and a stronger one realises it", func(t *testing.T) {
			m, clk := driven(t, rigOpts{})
			applied(t, m, stageImage("gpu1", "2.0"), stageImage("bios", "2.0"))
			wantBatches(t, allBatches(t, m), batch(stageImage("gpu1", "2.0"), epoch, set(gpuStaged, "2.0")),
				batch(stageImage("bios", "2.0"), epoch, set(bioStaged, "2.0")))
			seq := m.View().Seq()
			mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
			oneBatch(t, m, seq, set(bioActive, "2.0"), machine.Change{Key: bioStaged, Gone: true})
			clk.Advance(time.Second)
			mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
			if v := read(m.View(), gpuActive, gpuStaged); v[gpuActive] != valid("1.0") || v[gpuStaged] != valid("2.0") {
				t.Fatalf("after a DC cycle and a host reset the slots are %+v, want 2.0 still pending", v)
			}
			seq = m.View().Seq()
			mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
			oneBatch(t, m, seq, set(gpuActive, "2.0"), machine.Change{Key: gpuStaged, Gone: true})
		})
		t.Run("AC off and on realises an image an AC cycle would", func(t *testing.T) {
			m := build(t, rigOpts{})
			applied(t, m, stageImage("gpu1", "2.0"), feedOff, feedOn)
			v := read(m.View(), gpuActive, gpuStaged)
			if v[gpuActive] != valid("2.0") || len(v) != 1 {
				t.Errorf("slots %+v, want 2.0 active and nothing pending", v)
			}
		})
	})
}

// unchanged requires a refused request to have left the machine exactly as it was.
func unchanged(t testing.TB, m *machine.Core, before []byte, seq uint64) {
	t.Helper()
	if after := saved(t, m); !bytes.Equal(after, before) || m.View().Seq() != seq {
		t.Errorf("a refused request changed the machine:\n%s\n%s", before, after)
	}
}

func TestMootResets(t *testing.T) {
	delays := map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{machine.ACCycle: 3 * time.Second}}}
	t.Run("an AC cycle of a host that is off realises what it would, and leaves the host off", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: delays})
		applied(t, m, stageImage("gpu1", "2.0"), reset(operator, machine.ACCycle))
		clk.Advance(3 * time.Second)
		v := read(m.View(), gpuActive, gpuStaged, hostPower)
		if v[gpuActive] != valid("2.0") || len(v) != 2 || v[hostPower] != valid(statekey.PowerOff) {
			t.Errorf("after an AC cycle of an off host %+v, want the image realised and the host off", v)
		}
	})
	t.Run("a command's batch holds one event per key it changed, and none for a key it put back", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
		wantBatches(t, allBatches(t, m), batch(reset(bmc, machine.DCCycle), epoch, set(hostBoot, statekey.BootNone),
			set(hostSince, stampAt(epoch)), set(hostResets, "2"), firstBoot))
	})
}

// A part may take a reset as an event of its own, apart from following the host's power.
func TestResetTransform(t *testing.T) {
	hw := rigHardware()
	sb := hw.Statechart["sbcard"]
	sb.ParentEvents["dc-cycle"] = "power-off"
	hw.Statechart["sbcard"] = sb
	for _, c := range []struct {
		class machine.ResetClass
		want  string
	}{{machine.HostReset, statekey.PowerOn}, {machine.DCCycle, statekey.PowerOff}} {
		m := build(t, rigOpts{hw: hw})
		mustDo(t, m, reset(bmc, c.class), machine.Applied)
		if v := read(m.View(), pw("sbcard")); v[pw("sbcard")] != valid(c.want) {
			t.Errorf("after a %s the standby card is %+v, want %s", c.class, v, c.want)
		}
	}
}

// The count of a computer's resets moves as its power goes and as it is reset, and not by what a computer that is off already
// goes through.
func TestResetsAreOfWhatRuns(t *testing.T) {
	acOff := with(standby(), hostResets, "5")
	for _, c := range []struct {
		name  string
		state map[statekey.Key]machine.Value
		acts  []machine.Command
		want  string
	}{
		{"a loss of AC under a computer that runs", with(powered(), hostResets, "5"), []machine.Command{feedOff}, "6"},
		{"a loss of AC under one that is off", acOff, []machine.Command{feedOff, feedOn}, "5"},
		{"a loss of AC while a cycle has it off", with(powered(), hostResets, "5"),
			[]machine.Command{reset(bmc, machine.DCCycle), feedOff}, "7"},
		{"an AC cycle of one that is off", acOff, []machine.Command{reset(operator, machine.ACCycle)}, "5"},
		{"an AC cycle of one that is to come back from a reset", with(powered(), hostResets, "5"),
			[]machine.Command{reset(bmc, machine.DCCycle), reset(operator, machine.ACCycle)}, "8"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := build(t, rigOpts{state: c.state, delays: map[string]machine.Delays{"host": {
				Resets: map[machine.ResetClass]time.Duration{machine.DCCycle: time.Second}}}})
			applied(t, m, c.acts...)
			wantValue(t, m, hostResets, c.want, c.name)
		})
	}
	t.Run("a chart that has the loss turn the computer off", func(t *testing.T) {
		for power, want := range map[string]string{statekey.PowerOn: "6", statekey.PowerOff: "5"} {
			hw := rigHardware()
			hw.Statechart["host"].ParentEvents["ac-loss"] = "power-off"
			m := build(t, rigOpts{hw: hw, state: with(with(powered(), hostResets, "5"), hostPower, power)})
			applied(t, m, feedOff)
			wantValue(t, m, hostResets, want, "a loss of AC under a computer that is "+power)
		}
	})
}
