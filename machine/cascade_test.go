// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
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
	return cmd(operator, machine.WriteSlot{Component: component, Firmware: "fw", Slot: machine.Pending, Version: version})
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

func mapPw(parts []string) []machine.Key {
	out := make([]machine.Key, len(parts))
	for i, p := range parts {
		out[i] = pw(p)
	}
	return out
}

// rigClass names which whole state of the rig s holds: "powered", "standby" or "dark"; "" is anything else.
func rigClass(s machine.Instant) string {
	v := read(s, append([]machine.Key{nodePower}, mapPw(rigParts)...)...)
	on := func(parts ...string) bool {
		for _, p := range rigParts {
			if (v[pw(p)] == valid(machine.PowerOn)) != slices.Contains(parts, p) {
				return false
			}
		}
		return true
	}
	switch {
	case v[nodePower] == valid(machine.Main) && on(rigParts...):
		return "powered"
	case v[nodePower] == valid(machine.Standby) && on("fan1", "sbcard", "psu1"):
		return "standby"
	case v[nodePower] == valid(machine.ACOff) && on():
		return "dark"
	}
	return ""
}

// AC loss on the only feed takes every region down in one batch, parent first, then children by id, depth first.
func TestACLoss(t *testing.T) {
	t.Run("T-MODEL-216", func(t *testing.T) {
		t.Run("the whole cascade is one batch with one cause and instant", func(t *testing.T) {
			m := build(t, rigOpts{})
			mustDo(t, m, feedOff, machine.Applied)
			wantBatches(t, allBatches(t, m), batch(feedOff, epoch,
				set(nodePower, machine.ACOff),
				set(pw("fan1"), machine.PowerOff),
				set(hostPower, machine.PowerOff),
				set(hostBoot, machine.BootNone),
				set(hostSince, stampAt(epoch)), set(hostResets, "1"),
				set(pw("gpu1"), machine.PowerOff),
				set(pw("nic1"), machine.PowerOff),
				set(pw("nicport"), machine.PowerOff),
				set(pw("pex1"), machine.PowerOff),
				set(pw("pexport"), machine.PowerOff),
				set(pw("sbcard"), machine.PowerOff),
				set(pw("psu1"), machine.PowerOff)))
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
			if v := read(m.View(), hostPower); v[hostPower] != valid(machine.PoweringOn) {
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
		wantBatches(t, allBatches(t, m), batch(hostOff, epoch, set(hostPower, machine.PoweringOff)))
		seq := m.View().Seq()
		clk.Advance(time.Second)
		wantBatches(t, since(t, m, seq), batch(hostOffEnds, epoch.Add(time.Second),
			set(hostPower, machine.PowerOff),
			set(hostBoot, machine.BootNone),
			set(hostSince, stampAt(epoch.Add(time.Second))), set(hostResets, "1"),
			set(pw("gpu1"), machine.PowerOff),
			set(pw("nic1"), machine.PowerOff),
			set(pw("nicport"), machine.PowerOff),
			set(pw("pex1"), machine.PowerOff),
			set(pw("pexport"), machine.PowerOff),
			set(nodePower, machine.Standby)))
		v := read(m.View(), pw("sbcard"), pw("fan1"), pw("psu1"))
		if len(v) != 3 || v[pw("sbcard")] != valid(machine.PowerOn) ||
			v[pw("fan1")] != valid(machine.PowerOn) || v[pw("psu1")] != valid(machine.PowerOn) {
			t.Errorf("standby parts %+v, want all still on: the card ignores the host's power-off", v)
		}
	})
	t.Run("the node stays on main while any computer is on or changing", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		state := twinOff()
		state[nodePower], state[hostPower], state[armPower] = valid(machine.Main), valid(machine.PowerOn), valid(machine.PowerOn)
		m := build(t, rigOpts{clk: clk, hw: twinHardware(), state: state,
			delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, armOff, machine.Applied)
		wantBatches(t, allBatches(t, m), batch(armOff, epoch, set(armPower, machine.PowerOff),
			set(machine.Region("arm", machine.Resets), "1")))
		seq := m.View().Seq()
		mustDo(t, m, hostOff, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(hostOff, epoch, set(hostPower, machine.PoweringOff)))
		seq = m.View().Seq()
		clk.Advance(time.Second)
		wantBatches(t, since(t, m, seq), batch(cmd(sched, machine.Power{Computer: "host", Op: machine.Off}),
			epoch.Add(time.Second), set(hostPower, machine.PowerOff), set(hostResets, "1"), set(nodePower, machine.Standby)))
		seq = m.View().Seq()
		mustDo(t, m, armOn, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(armOn, epoch.Add(time.Second),
			set(nodePower, machine.Main), set(armPower, machine.PowerOn)))
	})
	t.Run("an event goes down a deep chain in order in one batch, and stops below a part that ignores it", func(t *testing.T) {
		const stop = 7
		hw, state, chain := deep(12, stop)
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, hostOff, machine.Applied)
		want := []machine.Change{set(hostPower, machine.PowerOff), set(hostResets, "1")}
		for _, c := range chain[:stop] {
			want = append(want, set(pw(c), machine.PowerOff))
		}
		want = append(want, set(nodePower, machine.Standby))
		wantBatches(t, allBatches(t, m), batch(hostOff, epoch, want...))
		v := read(m.View(), mapPw(chain)...)
		for _, c := range chain[stop:] {
			if v[pw(c)] != valid(machine.PowerOn) {
				t.Errorf("%s %+v: the event went past the part that ignores it", c, v[pw(c)])
			}
		}
	})
	t.Run("a guard that fails inside a cascade skips its part and everything below it", func(t *testing.T) {
		for _, c := range []struct {
			fan  string
			want string
		}{{machine.PowerOn, machine.PowerOn}, {machine.PowerOff, machine.PowerOff}} {
			hw, state := guarded()
			state[pw("fan1")] = valid(c.fan)
			m := build(t, rigOpts{hw: hw, state: state})
			mustDo(t, m, hostOn, machine.Applied)
			v := read(m.View(), hostPower, pw("riser"), pw("card"))
			if v[hostPower] != valid(machine.PowerOn) || v[pw("riser")] != valid(c.want) || v[pw("card")] != valid(c.want) {
				t.Errorf("with the fan %s: %+v, want the riser and its card %s", c.fan, v, c.want)
			}
		}
	})
}

// deep is a host with a chain of n parts, each the parent of the next; the part at stop ignores power-off,
// and those below it would propagate it.
func deep(n, stop int) (*platform.Hardware, map[machine.Key]machine.Value, []string) {
	hw := &platform.Hardware{
		SKU:        "deep",
		Computers:  map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{},
		Power:      platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{"host": chart("", []string{machine.PowerRegion}, nil, nil)},
	}
	state := map[machine.Key]machine.Value{nodePower: valid(machine.Main), hostPower: valid(machine.PowerOn)}
	var chain []string
	parent := "host"
	for i := range n {
		id := fmt.Sprintf("d%02d", i)
		events := map[string]string{"power-off": "propagate"}
		if i == stop {
			events = nil
		}
		hw.Components[id] = platform.Component{Kind: "riser"}
		hw.Statechart[id] = chart(parent, []string{machine.PowerRegion}, events, nil)
		state[pw(id)] = valid(machine.PowerOn)
		chain = append(chain, id)
		parent = id
	}
	return hw, state, chain
}

// guarded is a host with a riser that powers on with it only while a fan on the standby rail is not off, and a
// card on the riser.
func guarded() (*platform.Hardware, map[machine.Key]machine.Value) {
	const p = "propagate"
	power := []string{machine.PowerRegion}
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
	state := map[machine.Key]machine.Value{nodePower: valid(machine.Standby), hostPower: valid(machine.PowerOff),
		pw("riser"): valid(machine.PowerOff), pw("card"): valid(machine.PowerOff)}
	return hw, state
}

// Each reset is a command and a transition that ends it after the reset class's time. The parts that follow the
// host's power go down and come back with it; the card on the standby rail does not.
func TestResets(t *testing.T) {
	followers := []string{"gpu1", "nic1", "nicport", "pex1", "pexport"}
	outage := []machine.Change{set(hostPower, machine.PowerOff), set(hostBoot, machine.BootNone),
		set(hostSince, stampAt(epoch)), set(hostResets, "2")} // its power goes, and then it is reset
	back := []machine.Change{set(hostPower, machine.PowerOn)}
	for _, p := range followers {
		outage, back = append(outage, set(pw(p), machine.PowerOff)), append(back, set(pw(p), machine.PowerOn))
	}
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
			[]machine.Change{set(hostBoot, machine.BootNone), set(hostSince, stampAt(epoch)), set(hostResets, "1")}, nil},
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
			wantValue(t, m, nodePower, machine.Main, "during the reset")
			seq := m.View().Seq()
			clk.Advance(c.took - time.Nanosecond)
			if b := since(t, m, seq); len(b) != 0 {
				t.Fatalf("the reset ended early: %+v", b)
			}
			clk.Advance(time.Nanosecond)
			var want []machine.Batch
			if c.end != nil {
				want = append(want, batch(resetEnds(c.class), epoch.Add(c.took), c.end...))
			}
			wantBatches(t, since(t, m, seq), want...)
			if v := read(m.View(), hostPower, hostBoot); v[hostPower] != valid(machine.PowerOn) ||
				v[hostBoot] != valid(machine.BootNone) {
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
			wantBatches(t, allBatches(t, m), batch(feedOn, epoch, set(nodePower, machine.Standby),
				set(pw("fan1"), machine.PowerOn), set(pw("sbcard"), machine.PowerOn), set(pw("psu1"), machine.PowerOn)))
			mustDo(t, m, hostOn, machine.Applied)
			wantBatches(t, since(t, m, 4), batch(hostOn, epoch,
				set(nodePower, machine.Main), set(hostPower, machine.PoweringOn)))
			seq := m.View().Seq()
			clk.Advance(2 * time.Second)
			oneBatch(t, m, seq, set(hostPower, machine.PowerOn), set(pw("gpu1"), machine.PowerOn),
				set(pw("nic1"), machine.PowerOn), set(pw("nicport"), machine.PowerOn), set(pw("pex1"), machine.PowerOn))
		})
		t.Run("a power-on whose guard is false is refused, naming the guard, with nothing changed", func(t *testing.T) {
			for name, state := range map[string]map[machine.Key]machine.Value{"no AC": dark(), "the PSU off": standby()} {
				if name == "the PSU off" {
					state[pw("psu1")] = valid(machine.PowerOff)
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

func TestGuards(t *testing.T) {
	t.Run("a refused power-on undoes the node's move to main", func(t *testing.T) {
		state := standby()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{state: state})
		mustDo(t, m, stageImage("gpu1", "x"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		if got := m.Do(hostOn); got.Outcome != machine.Refused || got.Constraint != "host.power-on" {
			t.Errorf("power-on with the PSU off = %+v, want refused by host.power-on", got)
		}
		unchanged(t, m, before, seq)
	})
	t.Run("a guarded reset is refused, naming the guard, with nothing changed", func(t *testing.T) {
		state := powered()
		state[pw("psu1")] = valid(machine.PowerOff)
		m := build(t, rigOpts{state: state})
		mustDo(t, m, stageImage("bios", "2.0"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		if got := m.Do(reset(bmc, machine.DCCycle)); got.Outcome != machine.Refused || got.Constraint != "host.dc-cycle" {
			t.Errorf("a DC cycle with the PSU off = %+v, want refused by host.dc-cycle", got)
		}
		unchanged(t, m, before, seq)
		mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
		wantValue(t, m, bioActive, "2.0", "an unguarded reset of the same host applies")
	})
	t.Run("a guard reads a value only while it is valid", func(t *testing.T) {
		const ok = "q:psu1.ok"
		for _, v := range []machine.Validity{machine.Valid, machine.Unpowered, machine.Absent} {
			hw, state := guarded()
			hw.Statechart["riser"] = chart("host", []string{machine.PowerRegion}, map[string]string{"power-on": "propagate"},
				map[string]string{"power-on": "mirror(" + ok + ") == 1"})
			state[ok] = machine.Value{Text: "1", Validity: v}
			m := build(t, rigOpts{hw: hw, state: state})
			mustDo(t, m, hostOn, machine.Applied)
			want := machine.PowerOff
			if v == machine.Valid {
				want = machine.PowerOn
			}
			if got := read(m.View(), pw("riser")); got[pw("riser")] != valid(want) {
				t.Errorf("with the quantity 1 but %s: riser %+v, want %s", v, got, want)
			}
		}
	})
}

// fwHardware is a host with a CPLD that sees host resets and DC cycles but not AC cycles, holding firmware an
// AC cycle realises, and a BMC whose image a BMC reset realises. The BMC's controller flashes only the CPLD.
func fwHardware() *platform.Hardware {
	const p = "propagate"
	activation := []string{"firmware-activation"}
	return &platform.Hardware{
		SKU:       "fw",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{"cpld1": {Kind: "cpld", Firmware: []string{"fw"}},
			"bmc0": {Kind: "bmc", Firmware: []string{"image"}}},
		Power:  platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"cpld*"}}},
		FirmwareRules: map[string]platform.FirmwareRule{"cpld.fw": {RealisedBy: "ac-cycle"},
			"bmc.image": {RealisedBy: "controller-reset"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{machine.PowerRegion},
				map[string]string{"host-reset": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"cpld1": chart("host", activation, map[string]string{"host-reset": p, "dc-cycle": p}, nil),
			"bmc0":  chart("host", activation, map[string]string{"host-reset": p, "dc-cycle": p, "ac-cycle": p}, nil),
		},
	}
}

var (
	cpldStaged = machine.Slot("cpld1", "fw", machine.Pending)
	bmcStaged  = machine.Slot("bmc0", "image", machine.Pending)
	bmcActive  = machine.Slot("bmc0", "image", machine.Active)
)

func fwState() map[machine.Key]machine.Value {
	return map[machine.Key]machine.Value{nodePower: valid(machine.Main), hostPower: valid(machine.PowerOn),
		machine.Slot("cpld1", "fw", machine.Active): valid("1.0"), bmcActive: valid("1.0")}
}

func TestRealising(t *testing.T) {
	t.Run("an image waits through weaker resets; an AC cycle realises it, though its part ignores it", func(t *testing.T) {
		m := build(t, rigOpts{hw: fwHardware(), state: fwState()})
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "cpld1", Firmware: "fw", Slot: machine.Pending, Version: "2"}),
			machine.Applied)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "bmc0", Firmware: "image", Slot: machine.Pending, Version: "2"}),
			machine.Applied)
		for _, c := range []machine.ResetClass{machine.HostReset, machine.DCCycle} {
			mustDo(t, m, reset(bmc, c), machine.Applied)
			if v := read(m.View(), cpldStaged, bmcStaged); len(v) != 2 {
				t.Fatalf("after a %s the pending slots are %+v, want both still pending", c, v)
			}
		}
		mustDo(t, m, reset(operator, machine.ACCycle), machine.Applied)
		cpldActive := machine.Slot("cpld1", "fw", machine.Active)
		v := read(m.View(), cpldStaged, bmcStaged, bmcActive, cpldActive)
		if v[bmcActive] != valid("2") || v[cpldActive] != valid("2") || len(v) != 2 {
			t.Errorf("after an AC cycle %+v: want both images realised", v)
		}
	})
	t.Run("a controller writes only the pending slot of what it flashes", func(t *testing.T) {
		m := build(t, rigOpts{hw: fwHardware(), state: fwState()})
		write := func(component, firmware, slot string) machine.Command {
			return cmd(bmc, machine.WriteSlot{Component: component, Firmware: firmware, Slot: slot, Version: "2"})
		}
		mustDo(t, m, write("cpld1", "fw", machine.Pending), machine.Applied)
		mustDo(t, m, write("cpld1", "fw", machine.Active), machine.Refused)
		mustDo(t, m, write("bmc0", "image", machine.Pending), machine.Unreachable)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "cpld1", Firmware: "oprom", Slot: machine.Pending,
			Version: "2"}), machine.Invalid)
		if b := allBatches(t, m); len(b) != 1 {
			t.Errorf("batches %+v, want only the controller's pending write", b)
		}
	})
}

func TestMootResets(t *testing.T) {
	delays := map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{machine.ACCycle: 3 * time.Second}}}
	t.Run("an AC cycle of a host that is off realises what it would, and leaves the host off", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: delays})
		applied(t, m, stageImage("gpu1", "2.0"), reset(operator, machine.ACCycle))
		clk.Advance(3 * time.Second)
		v := read(m.View(), gpuActive, gpuStaged, hostPower)
		if v[gpuActive] != valid("2.0") || len(v) != 2 || v[hostPower] != valid(machine.PowerOff) {
			t.Errorf("after an AC cycle of an off host %+v, want the image realised and the host off", v)
		}
	})
	t.Run("a command's batch holds one event per key it changed, and none for a key it put back", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
		wantBatches(t, allBatches(t, m), batch(reset(bmc, machine.DCCycle), epoch, set(hostBoot, machine.BootNone),
			set(hostSince, stampAt(epoch)), set(hostResets, "2")))
	})
}

// psuHardware is the rig with a second PSU on the standby rail, and the constraints given.
func psuHardware(constraints map[string]platform.Constraint) *platform.Hardware {
	hw := rigHardware()
	hw.Components["psu2"] = platform.Component{Kind: "psu"}
	hw.Statechart["psu2"] = chart("", []string{machine.PowerRegion},
		map[string]string{"ac-loss": "propagate", "ac-restore": "power-on"}, nil)
	hw.Power.Constraints = constraints
	return hw
}

var psuMin = platform.Constraint{When: "has(gpu1)", Require: "count(psu, healthy) >= 2", For: "power-on"}

// A request made of the hardware is refused, naming the constraint, when the hardware would not carry it out;
// the operator's hands are never refused.
func TestPowerConstraints(t *testing.T) {
	psu2 := pw("psu2")
	t.Run("a power-on with too few healthy PSUs", func(t *testing.T) {
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min")
		nothingPublished(t, m, 0, "a refused power-on")
		mustDo(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Button}), machine.Applied)
		nothingPublished(t, m, 0, "a button press the PSUs cannot carry")
	})
	t.Run("a PSU with no chart is healthy while the node has AC", func(t *testing.T) {
		hw := psuHardware(map[string]platform.Constraint{"psu-min": psuMin})
		hw.Components["psu3"] = platform.Component{Kind: "psu"}
		m := build(t, rigOpts{hw: hw, state: with(standby(), psu2, machine.PowerOff)})
		mustDo(t, m, hostOn, machine.Applied)
	})
	t.Run("an absent part is not healthy, and a condition on an absent part does not hold", func(t *testing.T) {
		absent := func(part string) machine.Command {
			return cmd(operator, machine.Fault{Target: part, Name: machine.FaultAbsent})
		}
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOn)})
		mustDo(t, m, absent("psu2"), machine.Applied)
		refusedBy(t, m, hostOn, "psu-min")
		applied(t, m, cmd(operator, machine.Fault{Target: "psu2", Name: machine.FaultAbsent, Clear: true}), hostOn)
		m = build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		applied(t, m, absent("gpu1"), hostOn)
	})
	t.Run("a constraint with no condition applies all the same", func(t *testing.T) {
		c := psuMin
		c.When = ""
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min": c}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min")
	})
	t.Run("a constraint gates only the request it is for", func(t *testing.T) {
		c := psuMin
		c.For = string(machine.DCCycle)
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"dc-min": c}),
			state: with(powered(), psu2, machine.PowerOff)})
		refusedBy(t, m, reset(bmc, machine.DCCycle), "dc-min")
		nothingPublished(t, m, 0, "a refused DC cycle")
		applied(t, m, hostOff, reset(operator, machine.ACCycle))
	})
	t.Run("a constraint on AC cycles refuses a controller's, never the operator's", func(t *testing.T) {
		c := psuMin
		c.For = string(machine.ACCycle)
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"ac-min": c}),
			state: with(powered(), psu2, machine.PowerOff)})
		refusedBy(t, m, reset(bmc, machine.ACCycle), "ac-min")
		nothingPublished(t, m, 0, "a refused AC cycle")
		stageImage := cmd(operator, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: machine.Pending, Version: "2"})
		applied(t, m, stageImage, reset(operator, machine.ACCycle))
		wantValue(t, m, gpuActive, "2", "after the operator's AC cycle")
	})
	t.Run("of several that fail, the first by id names the refusal", func(t *testing.T) {
		m := build(t, rigOpts{hw: psuHardware(map[string]platform.Constraint{"psu-min-b": psuMin, "psu-min-a": psuMin}),
			state: with(standby(), psu2, machine.PowerOff)})
		refusedBy(t, m, hostOn, "psu-min-a")
	})
	t.Run("a transition, a guard and AC loss are named before a constraint", func(t *testing.T) {
		cs := map[string]platform.Constraint{"psu-min": psuMin}
		m := build(t, rigOpts{hw: psuHardware(cs), state: with(with(standby(), psu2, machine.PowerOff), pw("psu1"),
			machine.PowerOff)})
		refusedBy(t, m, hostOn, "host.power-on")
		hw := twinHardware()
		hw.Components = map[string]platform.Component{"gpu1": {Kind: "gpu"}, "psu1": {Kind: "psu"}, "psu2": {Kind: "psu"}}
		hw.Power.Constraints = cs
		m = build(t, rigOpts{hw: hw, state: twinOff()})
		mustDo(t, m, feedOff, machine.Applied)
		refusedBy(t, m, hostOn, "ac-off")
		m = build(t, rigOpts{hw: psuHardware(cs), state: with(powered(), psu2, machine.PowerOff),
			delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		mustDo(t, m, hostOff, machine.Applied)
		refusedBy(t, m, hostOn, "transition")
	})
	t.Run("the synthetic platform powers on under its own constraint", func(t *testing.T) {
		hw, state := modelledPlatform(t)
		if len(hw.Power.Constraints) == 0 {
			t.Fatal("the synthetic platform has no constraint, so this proves nothing")
		}
		m := build(t, rigOpts{hw: hw, state: state})
		mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Power{Computer: "host",
			Op: machine.Off}), machine.Applied)
		mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: "bmc"}, machine.Power{Computer: "host",
			Op: machine.On}), machine.Applied)
	})
}

// A constraint the machine cannot read is a configuration it cannot run.
func TestConstraintForms(t *testing.T) {
	for _, c := range []struct {
		name string
		c    platform.Constraint
		ok   bool
	}{
		{"the documented form", psuMin, true},
		{"no condition", platform.Constraint{Require: "count(psu, healthy) >= 0", For: "power-on"}, true},
		{"a condition not a has", platform.Constraint{When: "is(gpu1)", Require: psuMin.Require, For: "power-on"}, false},
		{"a has naming no component", platform.Constraint{When: "has(gpu9)", Require: psuMin.Require, For: "power-on"},
			false},
		{"a count of a kind no component has", platform.Constraint{Require: "count(tpm, healthy) >= 1", For: "power-on"},
			false},
		{"a has unclosed", platform.Constraint{When: "has(gpu1", Require: psuMin.Require, For: "power-on"}, false},
		{"no requirement", platform.Constraint{When: psuMin.When, For: "power-on"}, false},
		{"a count of something but health", platform.Constraint{Require: "count(psu, warm) >= 2", For: "power-on"}, false},
		{"a comparison but at least", platform.Constraint{Require: "count(psu, healthy) > 2", For: "power-on"}, false},
		{"a count not a number", platform.Constraint{Require: "count(psu, healthy) >= two", For: "power-on"}, false},
		{"a count too large to read", platform.Constraint{Require: "count(psu, healthy) >= 99999999999999999999",
			For: "power-on"}, false},
		{"a negative count", platform.Constraint{Require: "count(psu, healthy) >= -1", For: "power-on"}, false},
		{"a request no computer makes", platform.Constraint{Require: psuMin.Require, For: "perst"}, false},
		{"no request", platform.Constraint{Require: psuMin.Require}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: psuHardware(map[string]platform.Constraint{"x": c.c}),
				State: powered()}, c.ok)
		})
	}
}
