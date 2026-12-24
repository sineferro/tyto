// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine"
)

var (
	card1Link = machine.Region("card1", machine.LinkWidth)
	card2Link = machine.Region("card2", machine.LinkWidth)
	nicLink   = machine.Region("nic1", machine.LinkWidth)
	m2Link    = machine.Region("m2", machine.LinkWidth)
	card1Set  = machine.Region("card1", machine.LinkSet)
	riserMark = machine.Faulted("riser", machine.FaultMisseat)
	accHealth = machine.Region("accel1", machine.HealthRegion)
	accKept   = machine.Region("accel1", machine.KeptHealth)
	psuHealth = machine.Region("psu1", machine.HealthRegion)
	gpuBias   = machine.Biased("gpu1.temp")
)

// seatHardware is one computer with a riser under it carrying two cards, a wide one and a one-lane one, the wide one
// carrying a drive of its own; a NIC on no riser, an accelerator, and a supply the host needs healthy to power on; the
// fault data is f.
func seatHardware(f platform.Faults) *platform.Hardware {
	const p = "propagate"
	return &platform.Hardware{
		SKU:       "seat",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{
			"riser": {Kind: "riser"}, "card1": {Kind: "card", Board: "riser"}, "card2": {Kind: "card", Board: "riser"},
			"m2": {Kind: "drive", Board: "card1"}, "nic1": {Kind: "nic"}, "accel1": {Kind: "accelerator"},
			"psu1": {Kind: "psu"},
		},
		Links: map[string]platform.Link{"card1": {Width: 16}, "card2": {Width: 1}, "m2": {Width: 4},
			"nic1": {Width: 8}},
		Faults: f,
		Power: platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}},
			Constraints: map[string]platform.Constraint{"psu-min": {Require: "count(psu, healthy) >= 1", For: "power-on"}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{machine.PowerRegion, machine.BootProgress},
				map[string]string{"ac-loss": p, "ac-restore": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"riser": chart("host", []string{machine.PowerRegion},
				map[string]string{"ac-loss": p, "power-on": p, "power-off": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"accel1": chart("host", []string{machine.PowerRegion},
				map[string]string{"ac-loss": p, "power-on": p, "power-off": p, "dc-cycle": p, "ac-cycle": p}, nil),
			"psu1": chart("", []string{machine.PowerRegion}, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
		},
	}
}

// seatOn is the seat rig with AC on and the host and every part on it on.
func seatOn() map[machine.Key]machine.Value {
	return map[machine.Key]machine.Value{
		nodePower: valid(machine.Main), hostPower: valid(machine.PowerOn), hostBoot: valid("OSRunning"),
		pw("riser"): valid(machine.PowerOn), pw("accel1"): valid(machine.PowerOn), pw("psu1"): valid(machine.PowerOn),
		machine.Serial("accel1"): valid("SN-1"),
	}
}

// seatOff is the seat rig on standby: the host, the riser and the accelerator off.
func seatOff() map[machine.Key]machine.Value {
	s := seatOn()
	s[nodePower], s[hostPower], s[hostBoot] = valid(machine.Standby), valid(machine.PowerOff), valid(machine.BootNone)
	s[pw("riser")], s[pw("accel1")] = valid(machine.PowerOff), valid(machine.PowerOff)
	return s
}

func seatRig(t testing.TB, f platform.Faults, state map[machine.Key]machine.Value) *machine.Core {
	t.Helper()
	if state == nil {
		state = seatOn()
	}
	return build(t, rigOpts{hw: seatHardware(f), state: state})
}

// wantTexts requires each key to read its text, valid, in m's latest view; why says when.
func wantTexts(t testing.TB, m machine.Machine, why string, want map[machine.Key]string) {
	t.Helper()
	for k, text := range want {
		wantValue(t, m, k, text, why)
	}
}

func TestFreeze(t *testing.T) {
	freeze := cmd(operator, machine.Freeze{Quantity: "gpu1.temp"})
	t.Run("a frozen signal keeps the reading it last had at every tick, valid, and what reads it follows", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		clk.Advance(time.Second)
		was := read(m.View(), gpuTemp)[gpuTemp]
		mustDo(t, m, freeze, machine.Applied)
		for range 5 {
			clk.Advance(time.Second)
			got := read(m.View(), gpuTemp, gpuMargin)
			if got[gpuTemp] != was {
				t.Fatalf("at a tick the frozen signal reads %+v, want the %+v it last had", got[gpuTemp], was)
			}
			if margin := wantReading(t, m.View(), gpuMargin, wholeDegrees, -47, -43); margin != wantReading(t, m.View(),
				gpuTemp, wholeDegrees, 38, 42)-85 {
				t.Fatalf("at a tick the margin reads %v, want it to follow the frozen reading", margin)
			}
		}
	})
	t.Run("a released signal is sampled again from the next tick", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		clk.Advance(time.Second)
		mustDo(t, m, freeze, machine.Applied)
		mustDo(t, m, cmd(operator, machine.SetSignal{Quantity: "gpu1.temp"}), machine.Applied)
		seen := map[float64]bool{}
		for range 20 {
			clk.Advance(time.Second)
			seen[wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)] = true
		}
		if len(seen) < 2 {
			t.Errorf("twenty ticks after the release gave the readings %v, want it moving again", seen)
		}
	})
	t.Run("a frozen signal of a part without power stays without power", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{state: sigOff()})
		mustDo(t, m, freeze, machine.Applied)
		clk.Advance(time.Second)
		if v, _ := m.View().Value(gpuTemp); v.Validity != machine.Unpowered {
			t.Errorf("the frozen signal of an unpowered part reads %+v, want it unpowered", v)
		}
	})
	t.Run("a freeze of a signal the machine lacks, or of one never read, is invalid", func(t *testing.T) {
		unread := sigOn()
		delete(unread, gpuTemp)
		m, _ := sigRig(t, rigOpts{state: unread})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Freeze{Quantity: "gpu9.temp"}), freeze)
	})
}

// riserOff is the seat rig with the host on and the riser off.
func riserOff() map[machine.Key]machine.Value {
	s := seatOn()
	s[pw("riser")] = valid(machine.PowerOff)
	return s
}

func TestOffset(t *testing.T) {
	offset := func(by string) machine.Command { return cmd(operator, machine.Offset{Quantity: "gpu1.temp", By: by}) }
	t.Run("an offset signal reads the model's reading and the offset from the next tick, and what reads it follows",
		func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			mustDo(t, m, offset("50"), machine.Applied)
			for range 5 {
				clk.Advance(time.Second)
				temp := wantReading(t, m.View(), gpuTemp, wholeDegrees, 88, 92)
				if margin := wantReading(t, m.View(), gpuMargin, wholeDegrees, 3, 7); margin != temp-85 {
					t.Fatalf("at a tick the margin reads %v of a reading of %v, want it to follow", margin, temp)
				}
			}
		})
	t.Run("an offset finer than the signal is written in its own decimals", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, cmd(operator, machine.Offset{Quantity: "psu1.rating", By: "-2999.5"}), machine.Applied)
		clk.Advance(time.Second)
		wantValue(t, m, psuRating, "0.5", "a tick after an offset of a constant")
	})
	t.Run("a release ends the offset from the next tick", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, offset("50"), machine.Applied)
		clk.Advance(time.Second)
		seq := m.View().Seq()
		release := cmd(operator, machine.SetSignal{Quantity: "gpu1.temp"})
		mustDo(t, m, release, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(release, clk.Now(), machine.Change{Key: gpuBias, Gone: true}))
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
	})
	t.Run("an offset set under a hold shows once a release ends the hold; the next release ends it", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		release := cmd(operator, machine.SetSignal{Quantity: "gpu1.temp"})
		applied(t, m, cmd(operator, machine.SetSignal{Quantity: "gpu1.temp", Text: "60"}), offset("50"))
		clk.Advance(time.Second)
		wantValue(t, m, gpuTemp, "60", "a tick under the hold")
		mustDo(t, m, release, machine.Applied)
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 88, 92)
		mustDo(t, m, release, machine.Applied)
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
	})
	t.Run("a replace ends the holds, freezes and offsets of the part's signals only", func(t *testing.T) {
		s := sigOn()
		s[machine.Serial("gpu1")] = valid("SN-1")
		m, clk := sigRig(t, rigOpts{state: s})
		applied(t, m, offset("50"), cmd(operator, machine.Freeze{Quantity: "gpu1.margin"}),
			cmd(operator, machine.Offset{Quantity: "psu1.rating", By: "1"}),
			cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"}))
		for _, k := range []machine.Key{gpuBias, machine.Held("gpu1.margin")} {
			if _, ok := m.View().Value(k); ok {
				t.Errorf("%s stands after a replace of its part", k)
			}
		}
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
		wantValue(t, m, psuRating, "3001", "a tick after a replace of another part")
	})
	t.Run("an offset survives a snapshot, and a restore refuses one that is not a number", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, offset("50"), machine.Applied)
		again, clk := sigRig(t, rigOpts{})
		mustRestore(t, again, saved(t, m))
		clk.Advance(time.Second)
		wantReading(t, again.View(), gpuTemp, wholeDegrees, 88, 92)
		bad := regexp.MustCompile(`("f:gpu1\.temp\.offset":\{"text":)"50"`).ReplaceAll(saved(t, m), []byte(`$1"hot"`))
		if err := again.Restore(bytes.NewReader(bad)); err == nil {
			t.Error("a restore took an offset that is not a number")
		}
	})
	t.Run("an offset of a signal the machine lacks, by what is no number or one written otherwise, of a counter, or past "+
		"the range the signal can be written in is invalid", func(t *testing.T) {
		hw := sigHardware()
		hw.Signals["fan1.hours"] = platform.Signal{From: "counter(1)"}
		m := build(t, rigOpts{hw: hw, state: sigOn()})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Offset{Quantity: "gpu9.temp", By: "1"}), offset(""),
			offset("hot"), cmd(operator, machine.Offset{Quantity: "fan1.hours", By: "1"}), offset("05"), offset("-0"),
			offset("999999999"), offset("-999999999"))
	})
}

// A signal fixed in exponent form freezes at its own text; a snapshot that offsets one, or holds another signal at such a
// text, is no state the machine could have saved.
func TestFixedSignal(t *testing.T) {
	const lit = "1.5e-254"
	rate := machine.Quantity("psu1.rate")
	rig := func(from string) (*machine.Core, *clock.Driven) {
		hw, state := sigHardware(), sigOn()
		hw.Signals["psu1.rate"] = platform.Signal{From: from}
		state[rate] = valid(from)
		return driven(t, rigOpts{hw: hw, state: state})
	}
	m, clk := rig(lit)
	mustDo(t, m, cmd(operator, machine.Freeze{Quantity: "psu1.rate"}), machine.Applied)
	clk.Advance(2 * time.Second)
	wantValue(t, m, rate, lit, "two ticks after a freeze")
	blob := saved(t, m)
	again, clk := rig(lit)
	mustRestore(t, again, blob)
	clk.Advance(2 * time.Second)
	wantValue(t, again, rate, lit, "two ticks after a restore")
	offset := bytes.Replace(blob, []byte(`"f:psu1.rate.hold":{"text":"`+lit+`"`), []byte(`"f:psu1.rate.offset":{"text":"1"`), 1)
	if bytes.Equal(offset, blob) {
		t.Fatal("the snapshot holds no freeze to make an offset of")
	}
	if err := again.Restore(bytes.NewReader(offset)); !errors.Is(err, machine.ErrSnapshot) {
		t.Errorf("Restore of an offset of it = %v, want ErrSnapshot", err)
	}
	plain, _ := rig("2")
	mustRestore(t, plain, offset)
	if err := plain.Restore(bytes.NewReader(blob)); !errors.Is(err, machine.ErrSnapshot) {
		t.Errorf("Restore of a plain signal held at %s = %v, want ErrSnapshot", lit, err)
	}
}

func TestLinks(t *testing.T) {
	link := func(part string, width int) machine.Command {
		return cmd(operator, machine.Link{Component: part, Width: width})
	}
	t.Run("a link starts set at its width and shows it, and the operator sets the width it trains at, none for down",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			wantTexts(t, m, "at the start", map[machine.Key]string{card1Link: "16", card1Set: "16", card2Link: "1",
				m2Link: "4", nicLink: "8"})
			applied(t, m, link("card1", 4), link("nic1", 0))
			wantTexts(t, m, "set", map[machine.Key]string{card1Set: "4", card1Link: "4", card2Link: "1", nicLink: "0"})
		})
	t.Run("a start may give a link a width up to the one it trains at seated well, which it takes as set", func(t *testing.T) {
		at := func(text string) machine.Config {
			s := seatOn()
			s[card1Link] = valid(text)
			return machine.Config{SKU: "seat", Hardware: seatHardware(platform.Faults{}), State: s}
		}
		tryNew(t, "a narrower link", at("8"), true)
		s := seatOn()
		s[card1Link] = valid("8")
		m := build(t, rigOpts{hw: seatHardware(platform.Faults{}), state: s})
		wantValue(t, m, card1Set, "8", "a start that shows a narrower link")
		tryNew(t, "a wider link", at("32"), false)
		tryNew(t, "a width that is no whole number", at("8.5"), false)
		tryNew(t, "a width led by a zero", at("08"), false)
	})
	t.Run("a width over the link's, below none, or of a part with no link is invalid, and only the operator sets one",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			refusedAll(t, m, machine.Invalid, link("card1", 17), link("card1", -1), link("accel1", 1), link("card9", 1))
			refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Link{Component: "card1", Width: 1}))
		})
	t.Run("a width set survives a snapshot, and a restore refuses one over the link's, none, or one shown otherwise",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			mustDo(t, m, link("card1", 4), machine.Applied)
			again := seatRig(t, platform.Faults{}, nil)
			mustRestore(t, again, saved(t, m))
			wantTexts(t, again, "restored", map[machine.Key]string{card1Set: "4", card1Link: "4"})
			for what, bad := range map[string][]byte{
				"a set width over the link's": regexp.MustCompile(`("card1\.link-set":\{"text":)"4"`).ReplaceAll(saved(t, m),
					[]byte(`$1"17"`)),
				"no set width":   regexp.MustCompile(`"card1\.link-set":\{[^}]*\},`).ReplaceAll(saved(t, m), nil),
				"no width shown": regexp.MustCompile(`"card1\.link-width":\{[^}]*\},`).ReplaceAll(saved(t, m), nil),
				"a width shown that the set width and the faults do not give": regexp.MustCompile(
					`("card1\.link-width":\{"text":)"4"`).ReplaceAll(saved(t, m), []byte(`$1"2"`)),
			} {
				if err := again.Restore(bytes.NewReader(bad)); err == nil {
					t.Errorf("a restore took %s", what)
				}
			}
		})
	links := func(of ...machine.Link) machine.Command { return cmd(operator, machine.Links{Links: of}) }
	t.Run("the links of one act are set at one instant, in one batch", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		seq := m.View().Seq()
		c := links(machine.Link{Component: "card1", Width: 4}, machine.Link{Component: "nic1"})
		applied(t, m, c)
		wantTexts(t, m, "set", map[machine.Key]string{card1Set: "4", card1Link: "4", card2Link: "1", nicLink: "0"})
		bs, _, _ := m.Events(seq)
		if len(bs) != 1 || len(bs[0].Events) != 4 || !reflect.DeepEqual(bs[0].Cause, c) {
			t.Errorf("batches %+v, want the one act's, with two links set and shown", bs)
		}
	})
	t.Run("one link that is refused leaves every link of its act as it was", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		good := machine.Link{Component: "nic1", Width: 4}
		refusedAll(t, m, machine.Invalid, links(), links(good, machine.Link{Component: "card1", Width: 17}),
			links(good, machine.Link{Component: "card9"}), links(good, machine.Link{Component: "nic1", Width: 2}))
		mustDo(t, m, cmd(operator, machine.Fault{Target: "riser", Name: machine.FaultAbsent}), machine.Applied)
		refusedBy(t, m, links(good, machine.Link{Component: "card1", Width: 4}), machine.FaultAbsent)
		wantValue(t, m, nicLink, "8", "after the refusals")
	})
	t.Run("a reseat trains a link set narrower at its width again", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, seatOff())
		applied(t, m, link("card1", 0), cmd(operator, machine.Reseat{Component: "riser"}))
		wantTexts(t, m, "a reseat of the riser", map[machine.Key]string{card1Set: "16", card1Link: "16"})
	})
}

func TestMisseat(t *testing.T) {
	misseat := cmd(operator, machine.Misseat{Component: "riser"})
	reseat := func(part string) machine.Command { return cmd(operator, machine.Reseat{Component: part}) }
	link := func(part string, width int) machine.Command {
		return cmd(operator, machine.Link{Component: part, Width: width})
	}
	t.Run("a misseat caps the link of every part the part carries, at any depth, at half its width", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		seq := m.View().Seq()
		mustDo(t, m, misseat, machine.Applied)
		oneBatch(t, m, seq, set(riserMark, ""), set(card1Link, "8"), set(card2Link, "0"), set(m2Link, "2"))
		wantTexts(t, m, "a misseat", map[machine.Key]string{card1Set: "16", nicLink: "8"})
	})
	t.Run("the platform may state the width a link trains at seated badly", func(t *testing.T) {
		hw, two := seatHardware(platform.Faults{}), 2
		hw.Links["card1"] = platform.Link{Width: 16, Misseated: &two}
		m := build(t, rigOpts{hw: hw, state: seatOn()})
		mustDo(t, m, misseat, machine.Applied)
		wantValue(t, m, card1Link, "2", "a misseat where the platform states two lanes")
		for _, bad := range []int{-1, 16} {
			hw.Links["card1"] = platform.Link{Width: 16, Misseated: &bad}
			tryNew(t, fmt.Sprintf("a width seated badly of %d", bad), machine.Config{SKU: "seat", Hardware: hw,
				State: seatOn()}, false)
		}
	})
	t.Run("a misseat never widens a link set narrower, and a width set never hides a misseat", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, link("card1", 2), misseat)
		wantTexts(t, m, "a misseat of a link set to two lanes", map[machine.Key]string{card1Set: "2", card1Link: "2"})
		mustDo(t, m, link("card1", 16), machine.Applied)
		wantTexts(t, m, "a link set wide under a misseat", map[machine.Key]string{card1Set: "16", card1Link: "8"})
	})
	t.Run("a misseat of a part that has no link and carries none is invalid, and only the operator misseats",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			refusedAll(t, m, machine.Invalid, cmd(operator, machine.Misseat{Component: "accel1"}),
				cmd(operator, machine.Misseat{Component: "riser9"}))
			refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Misseat{Component: "riser"}))
		})
	t.Run("a host's power cycle and a reseat of a part the riser carries leave the riser's misseat", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, misseat, cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}), reseat("card1"))
		wantTexts(t, m, "after a power cycle and a reseat of a card", map[machine.Key]string{card1Link: "8", card2Link: "0"})
	})
	t.Run("a misseat survives a snapshot", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, seatOff())
		mustDo(t, m, misseat, machine.Applied)
		again := seatRig(t, platform.Faults{}, seatOff())
		mustRestore(t, again, saved(t, m))
		mustDo(t, again, reseat("card1"), machine.Applied)
		wantValue(t, again, card1Link, "8", "a card reseated on a riser restored misseated")
	})
	// A reseat seats a part well without power, and with power as the platform states, well where it states nothing.
	for _, c := range []struct {
		name, outcome   string
		powered, before bool // the host's power, and whether the riser sits badly before the reseat
		want            string
	}{
		{"without power", platform.ReseatMisseats, false, true, "16"},
		{"with power, the platform stating nothing", "", true, true, "16"},
		{"with power, the platform stating a clear", platform.ReseatClears, true, true, "16"},
		{"with power, the platform stating a misseat", platform.ReseatMisseats, true, true, "8"},
		{"of a riser seated well, with power, the platform stating a misseat", platform.ReseatMisseats, true, false, "8"},
		{"with power, the platform stating no change", platform.ReseatUnchanged, true, true, "8"},
		{"of a riser seated well, with power, the platform stating no change", platform.ReseatUnchanged, true, false, "16"},
	} {
		t.Run("a reseat "+c.name+" leaves the card's link at "+c.want, func(t *testing.T) {
			state := seatOff()
			if c.powered {
				state = seatOn()
			}
			m := seatRig(t, platform.Faults{PoweredReseat: c.outcome}, state)
			if c.before {
				mustDo(t, m, misseat, machine.Applied)
			}
			mustDo(t, m, reseat("riser"), machine.Applied)
			wantValue(t, m, card1Link, c.want, "after the reseat")
			if _, marked := m.View().Value(riserMark); marked != (c.want == "8") {
				t.Errorf("after the reseat the riser is marked misseated %v, want %v", marked, c.want == "8")
			}
		})
	}
	t.Run("a reseat with power on a platform stating a misseat marks no part a misseat would show nowhere on",
		func(t *testing.T) {
			for _, act := range []machine.Command{reseat("accel1"),
				cmd(operator, machine.Replace{Component: "accel1", Serial: "SN-2"})} {
				m := seatRig(t, platform.Faults{PoweredReseat: platform.ReseatMisseats}, nil)
				mustDo(t, m, act, machine.Applied)
				if _, marked := m.View().Value(machine.Faulted("accel1", machine.FaultMisseat)); marked {
					t.Errorf("after %T a part with no link that carries none is marked misseated", act.Act)
				}
			}
		})
	t.Run("a part with no power region has the power of the nearest part carrying it that has one, else its host's",
		func(t *testing.T) {
			for _, c := range []struct {
				part  string
				state map[machine.Key]machine.Value
				want  string
			}{{"m2", seatOff(), "4"}, {"m2", seatOn(), "2"}, {"m2", riserOff(), "4"}, {"nic1", seatOff(), "8"},
				{"nic1", seatOn(), "4"}} {
				m := seatRig(t, platform.Faults{PoweredReseat: platform.ReseatMisseats}, c.state)
				mustDo(t, m, reseat(c.part), machine.Applied)
				wantValue(t, m, machine.Region(c.part, machine.LinkWidth), c.want,
					"a reseat with the host "+c.state[hostPower].Text)
			}
		})
	t.Run("a replace seats the new part well and trains its link at its width, whatever the platform states",
		func(t *testing.T) {
			s := seatOn()
			s[machine.Serial("card1")] = valid("SN-2")
			m := seatRig(t, platform.Faults{PoweredReseat: platform.ReseatUnchanged}, s)
			applied(t, m, cmd(operator, machine.Misseat{Component: "card1"}), link("card1", 2),
				cmd(operator, machine.Replace{Component: "card1", Serial: "SN-3"}))
			wantTexts(t, m, "a replace", map[machine.Key]string{card1Set: "16", card1Link: "16"})
			if _, marked := m.View().Value(machine.Faulted("card1", machine.FaultMisseat)); marked {
				t.Error("a replaced card is still marked misseated")
			}
		})
}

func TestRemove(t *testing.T) {
	remove := func(part string) machine.Command {
		return cmd(operator, machine.Fault{Target: part, Name: machine.FaultAbsent})
	}
	absent := func(m machine.Machine, part string) bool {
		_, out := m.View().Value(machine.Faulted(part, machine.FaultAbsent))
		return out
	}
	t.Run("a part taken out takes out every part it carries, at any depth, and their links show none", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		mustDo(t, m, remove("riser"), machine.Applied)
		for _, p := range []string{"riser", "card1", "card2", "m2"} {
			if !absent(m, p) {
				t.Errorf("%s is in after its riser was taken out", p)
			}
		}
		wantTexts(t, m, "a riser taken out", map[machine.Key]string{card1Link: "0", card2Link: "0", m2Link: "0",
			card1Set: "16", nicLink: "8"})
		if absent(m, "nic1") {
			t.Error("a part on no riser went out with the riser")
		}
	})
	t.Run("a part put back shows the width its link was set to; a reseat trains it at its width", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, cmd(operator, machine.Link{Component: "card1", Width: 4}), remove("riser"),
			cmd(operator, machine.Fault{Target: "riser", Name: machine.FaultAbsent, Clear: true}))
		wantValue(t, m, card1Link, "4", "a riser put back")
		applied(t, m, remove("riser"), cmd(operator, machine.Reseat{Component: "riser"}))
		wantValue(t, m, card1Link, "16", "a riser reseated")
		if absent(m, "card1") || absent(m, "m2") {
			t.Error("a part a reseated riser carries is still out")
		}
	})
	t.Run("a part that is out, or carried by one that is, refuses a width and a misseat", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		mustDo(t, m, remove("riser"), machine.Applied)
		for _, c := range []machine.Command{cmd(operator, machine.Link{Component: "card1", Width: 4}),
			cmd(operator, machine.Misseat{Component: "riser"}), cmd(operator, machine.Misseat{Component: "card1"})} {
			refusedBy(t, m, c, machine.FaultAbsent)
		}
		mustDo(t, m, cmd(operator, machine.Link{Component: "nic1", Width: 4}), machine.Applied)
	})
	t.Run("a part taken out on its own stays out when the part carrying it is put back or reseated", func(t *testing.T) {
		for _, back := range []machine.Command{cmd(operator, machine.Reseat{Component: "riser"}),
			cmd(operator, machine.Fault{Target: "riser", Name: machine.FaultAbsent, Clear: true})} {
			m := seatRig(t, platform.Faults{}, nil)
			applied(t, m, remove("card1"), remove("riser"), back)
			if !absent(m, "card1") || !absent(m, "m2") || absent(m, "card2") || absent(m, "riser") {
				t.Errorf("after %v the card taken out on its own, or its drive, is in, or the riser or the other card out",
					back.Act)
			}
			mustDo(t, m, cmd(operator, machine.Reseat{Component: "card1"}), machine.Applied)
			if absent(m, "card1") || absent(m, "m2") {
				t.Error("a card reseated, or the drive it carries, is out")
			}
		}
	})
	t.Run("a restore refuses a part marked out by a part that does not carry it", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		mustDo(t, m, remove("riser"), machine.Applied)
		bad := regexp.MustCompile(`("f:card1\.absent":\{"text":)"riser"`).ReplaceAll(saved(t, m), []byte(`$1"nic1"`))
		if string(bad) == string(saved(t, m)) {
			t.Fatal("the snapshot holds no mark of the card taken out by the riser")
		}
		if err := seatRig(t, platform.Faults{}, nil).Restore(bytes.NewReader(bad)); err == nil {
			t.Error("a restore took a card marked out by a part on no riser")
		}
	})
	t.Run("a part reseated on a part that is out stays out", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, remove("riser"), cmd(operator, machine.Reseat{Component: "card1"}),
			cmd(operator, machine.Fault{Target: "card1", Name: machine.FaultAbsent, Clear: true}))
		if !absent(m, "card1") || !absent(m, "m2") {
			t.Error("a card was put back on a riser that is out")
		}
	})
	t.Run("a part put back, reseated or replaced on a part that is out comes back with it; reseated, trained at its width",
		func(t *testing.T) {
			s := seatOn()
			s[machine.Serial("card1")] = valid("SN-2")
			replace := cmd(operator, machine.Replace{Component: "card1", Serial: "SN-3"})
			narrow := cmd(operator, machine.Link{Component: "card1", Width: 4})
			back := func(part string) machine.Command {
				return cmd(operator, machine.Fault{Target: part, Name: machine.FaultAbsent, Clear: true})
			}
			for _, c := range []struct {
				name string
				acts []machine.Command
				set  string
			}{
				{"put back", []machine.Command{remove("card1"), remove("riser"), back("card1")}, "16"},
				{"replaced", []machine.Command{remove("card1"), remove("riser"), replace}, "16"},
				{"replaced, set narrower", []machine.Command{narrow, remove("riser"), replace}, "16"},
				{"put back, set narrower", []machine.Command{narrow, remove("card1"), remove("riser"), back("card1")}, "4"},
				{"reseated, with the host on and the platform stating a misseat", []machine.Command{remove("riser"),
					cmd(operator, machine.Reseat{Component: "card1"})}, "16"},
			} {
				m := seatRig(t, platform.Faults{PoweredReseat: platform.ReseatMisseats}, s)
				applied(t, m, c.acts...)
				if !absent(m, "card1") || !absent(m, "m2") {
					t.Errorf("%s: a card or its drive is in on a riser that is out", c.name)
				}
				applied(t, m, back("riser"))
				if absent(m, "card1") || absent(m, "m2") {
					t.Errorf("%s: a card or its drive is still out after its riser came back", c.name)
				}
				wantTexts(t, m, c.name, map[machine.Key]string{card1Set: c.set, card1Link: c.set})
			}
		})
}

func TestBoards(t *testing.T) {
	t.Run("a part carried, at any depth, by itself is no machine", func(t *testing.T) {
		for _, boards := range []map[string]string{{"riser": "riser"}, {"riser": "m2"}} {
			hw := seatHardware(platform.Faults{})
			for part, board := range boards {
				c := hw.Components[part]
				c.Board = board
				hw.Components[part] = c
			}
			tryNew(t, fmt.Sprint(boards), machine.Config{SKU: "seat", Hardware: hw, State: seatOn()}, false)
		}
	})
}

func TestCondition(t *testing.T) {
	condition := func(part, health string) machine.Command {
		return cmd(operator, machine.Condition{Component: part, Health: health})
	}
	critical, ended := condition("accel1", machine.HealthCritical), condition("accel1", machine.HealthOK)
	acCycle := cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle})
	t.Run("a condition gives its part its health and the health kept; its end returns the part's and leaves the kept",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			mustDo(t, m, critical, machine.Applied)
			wantTexts(t, m, "set", map[machine.Key]string{accHealth: machine.HealthCritical, accKept: machine.HealthCritical})
			mustDo(t, m, ended, machine.Applied)
			wantTexts(t, m, "ended", map[machine.Key]string{accHealth: machine.HealthOK, accKept: machine.HealthCritical})
		})
	t.Run("the health kept is the worst a condition gave", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, critical, condition("accel1", machine.HealthWarning))
		wantTexts(t, m, "a warning after a critical",
			map[machine.Key]string{accHealth: machine.HealthWarning, accKept: machine.HealthCritical})
		m = seatRig(t, platform.Faults{}, nil)
		applied(t, m, condition("accel1", machine.HealthWarning), critical)
		wantValue(t, m, accKept, machine.HealthCritical, "a critical after a warning")
	})
	t.Run("an event the platform names ends a condition as it reaches the part; one it does not name leaves it",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{ConditionClearedOn: []string{"ac-cycle"}}, nil)
			applied(t, m, critical, cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}))
			wantValue(t, m, accHealth, machine.HealthCritical, "a DC cycle the platform does not name")
			mustDo(t, m, acCycle, machine.Applied)
			wantTexts(t, m, "an AC cycle it names", map[machine.Key]string{accHealth: machine.HealthOK,
				accKept: machine.HealthCritical})
		})
	t.Run("an event a part goes through alone ends its own condition only", func(t *testing.T) {
		for ev, act := range map[string]machine.Command{
			"reseat":   cmd(operator, machine.Reseat{Component: "accel1"}),
			"dc-cycle": cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}),
		} {
			m := seatRig(t, platform.Faults{ConditionClearedOn: []string{ev}, KeptClearedOn: []string{ev}}, nil)
			applied(t, m, critical, condition("psu1", machine.HealthCritical), act)
			wantTexts(t, m, "a "+ev, map[machine.Key]string{accHealth: machine.HealthOK, accKept: machine.HealthOK,
				psuHealth: machine.HealthCritical})
		}
	})
	t.Run("a reseat of a part ends the condition of every part it carries, at any depth", func(t *testing.T) {
		m := seatRig(t, platform.Faults{ConditionClearedOn: []string{"reseat"}}, nil)
		m2 := machine.Region("m2", machine.HealthRegion)
		applied(t, m, condition("m2", machine.HealthCritical), cmd(operator, machine.Reseat{Component: "riser"}))
		wantValue(t, m, m2, machine.HealthOK, "a reseat of the riser the drive's card sits on")
	})
	t.Run("a part with no chart goes through what the board carrying it does", func(t *testing.T) {
		m := seatRig(t, platform.Faults{ConditionClearedOn: []string{"dc-cycle"}}, nil)
		applied(t, m, condition("m2", machine.HealthCritical), condition("nic1", machine.HealthCritical),
			cmd(operator, machine.Reset{Target: "host", Class: machine.DCCycle}))
		wantTexts(t, m, "a DC cycle", map[machine.Key]string{machine.Region("m2", machine.HealthRegion): machine.HealthOK,
			machine.Region("nic1", machine.HealthRegion): machine.HealthCritical})
	})
	t.Run("an event that ends a health must reach every part the start gives one, or some part where it gives none",
		func(t *testing.T) {
			withPSU, withCard, withBoth := seatOn(), seatOn(), seatOn()
			withPSU[psuHealth] = valid(machine.HealthOK)
			withCard[machine.Region("card1", machine.HealthRegion)] = valid(machine.HealthOK)
			withBoth[accHealth], withBoth[psuHealth] = valid(machine.HealthOK), valid(machine.HealthOK)
			for _, c := range []struct {
				f     platform.Faults
				state map[machine.Key]machine.Value
				ok    bool
			}{
				{platform.Faults{ConditionClearedOn: []string{"controller-reset"}}, seatOn(), false},
				{platform.Faults{KeptClearedOn: []string{"ac-cycle", "boot"}}, seatOn(), false},
				{platform.Faults{ConditionClearedOn: []string{"dc-cycle"}}, seatOn(), true},
				{platform.Faults{ConditionClearedOn: []string{"dc-cycle"}}, withPSU, false},
				{platform.Faults{KeptClearedOn: []string{"ac-restore"}}, withPSU, true},
				{platform.Faults{ConditionClearedOn: []string{"dc-cycle"}}, withCard, true},
				{platform.Faults{KeptClearedOn: []string{"dc-cycle"}}, withBoth, false},
				{platform.Faults{KeptClearedOn: []string{"reseat"}}, withBoth, true},
			} {
				_, err := machine.New(machine.Config{SKU: "seat", Hardware: seatHardware(c.f), State: c.state,
					Clock: clock.NewDriven(epoch), History: 8})
				refused := errors.Is(err, machine.ErrConfig) && errors.Is(err, machine.ErrNeverCleared)
				if c.ok && err != nil || !c.ok && !refused {
					t.Errorf("%+v: New = %v, want taken %v, or refused with ErrNeverCleared", c.f, err, c.ok)
				}
			}
		})
	t.Run("with no event named, an AC cycle leaves a condition and the health kept", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, critical, acCycle)
		wantTexts(t, m, "an AC cycle", map[machine.Key]string{accHealth: machine.HealthCritical,
			accKept: machine.HealthCritical})
	})
	t.Run("an event the platform names returns the health kept to the part's", func(t *testing.T) {
		f := platform.Faults{KeptClearedOn: []string{"ac-cycle"}}
		m := seatRig(t, f, nil)
		applied(t, m, critical, acCycle)
		wantValue(t, m, accKept, machine.HealthCritical, "an AC cycle while the condition stands")
		applied(t, m, ended, acCycle)
		wantValue(t, m, accKept, machine.HealthOK, "an AC cycle after the condition ended")
	})
	t.Run("a replace ends a condition and the health kept", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		applied(t, m, critical, cmd(operator, machine.Replace{Component: "accel1", Serial: "SN-2"}))
		wantTexts(t, m, "replaced", map[machine.Key]string{accHealth: machine.HealthOK, accKept: machine.HealthOK})
	})
	t.Run("a supply whose condition is critical is not healthy to a power constraint; one with a warning is", func(t *testing.T) {
		on := cmd(bmc, machine.Power{Computer: "host", Op: machine.On})
		m := seatRig(t, platform.Faults{}, seatOff())
		mustDo(t, m, condition("psu1", machine.HealthCritical), machine.Applied)
		refusedBy(t, m, on, "psu-min")
		mustDo(t, m, condition("psu1", machine.HealthWarning), machine.Applied)
		mustDo(t, m, on, machine.Applied)
	})
	t.Run("a condition survives a snapshot, and a restore refuses a health that is no word of the machine's",
		func(t *testing.T) {
			m := seatRig(t, platform.Faults{}, nil)
			applied(t, m, critical, ended)
			again := seatRig(t, platform.Faults{}, nil)
			mustRestore(t, again, saved(t, m))
			wantTexts(t, again, "restored", map[machine.Key]string{accHealth: machine.HealthOK, accKept: machine.HealthCritical})
			bad := regexp.MustCompile(`("accel1\.health-kept":\{"text":)"critical"`).ReplaceAll(saved(t, m),
				[]byte(`$1"Critical"`))
			if err := again.Restore(bytes.NewReader(bad)); err == nil {
				t.Error("a restore took a health in a surface's word")
			}
		})
	t.Run("a start may give a part's health in the machine's words only", func(t *testing.T) {
		at := func(text string) machine.Config {
			s := seatOn()
			s[psuHealth] = valid(text)
			return machine.Config{SKU: "seat", Hardware: seatHardware(platform.Faults{}), State: s}
		}
		tryNew(t, "a warning", at(machine.HealthWarning), true)
		tryNew(t, "a surface's word", at("Warning"), false)
	})
	t.Run("a condition of no part or of no health word is invalid, and only the operator sets one", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		refusedAll(t, m, machine.Invalid, condition("accel9", machine.HealthCritical), condition("accel1", ""),
			condition("accel1", "Critical"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Condition{Component: "accel1", Health: machine.HealthOK}))
	})
}

// FuzzRestoreSeat holds that a restore of the seat rig, whatever its links, seating and health say, is refused with one of
// the machine's errors or gives a machine whose misseats, reseats and conditions leave a state that restores again.
func FuzzRestoreSeat(f *testing.F) {
	f.Add([]byte{})
	m := seatRig(f, platform.Faults{PoweredReseat: platform.ReseatMisseats, ConditionClearedOn: []string{"reseat"}}, nil)
	applied(f, m, cmd(operator, machine.Misseat{Component: "riser"}), cmd(operator, machine.Link{Component: "nic1", Width: 2}),
		cmd(operator, machine.Condition{Component: "accel1", Health: machine.HealthWarning}))
	blob := saved(f, m)
	f.Add(blob)
	for k, texts := range map[machine.Key][]string{card1Link: {"16", "17", "-1", "08", "", "8 "}, card1Set: {"17", "08"},
		riserMark: {"x"},
		accHealth: {"Warning", "fine", ""}, accKept: {"critical", "OK"}} {
		for _, text := range texts {
			f.Add(mutate(f, blob, func(v map[string]any) { entry(v, k)["text"] = text }))
		}
	}
	f.Add(mutate(f, blob, func(v map[string]any) { delete(stateOf(v), card2Link.String()) }))
	f.Fuzz(func(t *testing.T, data []byte) {
		faults := platform.Faults{PoweredReseat: platform.ReseatMisseats, ConditionClearedOn: []string{"reseat"}}
		m := seatRig(t, faults, nil)
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			if !slices.ContainsFunc(sentinels, func(e error) bool { return errors.Is(err, e) }) {
				t.Fatalf("Restore refused with %v, wrapping none of its errors", err)
			}
			return
		}
		for _, a := range []machine.Act{machine.Reseat{Component: "riser"}, machine.Misseat{Component: "card1"},
			machine.Condition{Component: "accel1", Health: machine.HealthCritical}, machine.Reseat{Component: "accel1"},
			machine.Link{Component: "card2", Width: 0}, machine.Reseat{Component: "card2"}} {
			m.Do(cmd(operator, a))
		}
		again := seatRig(t, faults, nil)
		if err := again.Restore(bytes.NewReader(saved(t, m))); err != nil {
			t.Fatalf("the state the machine's faults left does not restore: %v", err)
		}
	})
}
