// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

func TestSetSignal(t *testing.T) {
	hold := func(text string) machine.Command {
		return cmd(operator, machine.SetSignal{Quantity: "gpu1.temp", Text: text})
	}
	t.Run("a set signal reads its value at once and holds it at every tick; a signal reading it follows at the tick",
		func(t *testing.T) {
			m, clk := sigRig(t, rigOpts{})
			clk.Advance(time.Second)
			ticked := read(m.View(), gpuMargin)
			seq := m.View().Seq()
			mustDo(t, m, hold("91"), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(hold("91"), clk.Now(), set(gpuHold, "91"), set(gpuTemp, "91")))
			if got := read(m.View(), gpuMargin); got[gpuMargin] != ticked[gpuMargin] {
				t.Errorf("the margin moved between ticks to %+v", got)
			}
			for range 3 {
				clk.Advance(time.Second)
				got := read(m.View(), gpuTemp, gpuMargin)
				if got[gpuTemp] != valid("91") || got[gpuMargin] != valid("6") {
					t.Fatalf("at a tick %+v, want 91 held and its margin 6", got)
				}
			}
		})
	t.Run("a signal a held value drives past the range a number is written in is not sampled", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, hold("999999999"), machine.Applied)
		clk.Advance(time.Second)
		got := read(m.View(), gpuMargin, psuDraw)
		if got[gpuMargin] != valid("999999914") || got[psuDraw] != (machine.Value{Text: "240",
			Validity: machine.NotSampled}) {
			t.Errorf("at the tick %+v, want the margin in range and the draw past it not sampled", got)
		}
	})
	t.Run("a released signal keeps its value to the next tick and is then sampled again", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91"), machine.Applied)
		clk.Advance(time.Second)
		seq := m.View().Seq()
		mustDo(t, m, hold(""), machine.Applied)
		wantBatches(t, since(t, m, seq), batch(hold(""), clk.Now(), machine.Change{Key: gpuHold, Gone: true}))
		clk.Advance(time.Second)
		wantReading(t, m.View(), gpuTemp, wholeDegrees, 38, 42)
	})
	t.Run("releasing a signal not held changes nothing", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold(""), machine.Applied)
		nothingPublished(t, m, 0, "a release of nothing held")
	})
	t.Run("a held signal of a part that is not powered takes the value and stays unpowered", func(t *testing.T) {
		m, clk := sigRig(t, rigOpts{state: sigOff()})
		mustDo(t, m, hold("91"), machine.Applied)
		clk.Advance(time.Second)
		if v, _ := m.View().Value(gpuTemp); v != (machine.Value{Text: "91", Validity: machine.Unpowered}) {
			t.Errorf("the held signal of an unpowered part reads %+v", v)
		}
	})
	t.Run("a hold survives a snapshot", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91.5"), machine.Applied)
		again, clk := sigRig(t, rigOpts{})
		mustRestore(t, again, saved(t, m))
		clk.Advance(2 * time.Second)
		if v, _ := again.View().Value(gpuTemp); v != valid("91.5") {
			t.Errorf("after a restore and two ticks the signal reads %+v, want 91.5 held", v)
		}
	})
	t.Run("a restore refuses a hold that is not a number", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		mustDo(t, m, hold("91"), machine.Applied)
		bad := regexp.MustCompile(`("f:gpu1\.temp\.hold":\{"text":)"91"`).ReplaceAll(saved(t, m), []byte(`$1"hot"`))
		again, _ := sigRig(t, rigOpts{})
		if err := again.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore of a hold of no number = %v, want ErrSnapshot", err)
		}
	})
	t.Run("no signal, no number, or another source is refused", func(t *testing.T) {
		m, _ := sigRig(t, rigOpts{})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.SetSignal{Quantity: "gpu9.temp", Text: "1"}),
			cmd(operator, machine.SetSignal{Quantity: "host.power", Text: "1"}), hold("hot"), hold("4e1"),
			hold("1.1234567"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.SetSignal{Quantity: "gpu1.temp", Text: "1"}))
	})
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
		unread := sigOff()
		delete(unread, gpuTemp)
		m, _ := sigRig(t, rigOpts{state: unread})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Freeze{Quantity: "gpu9.temp"}), freeze)
	})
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
		s[statekey.Serial("gpu1")] = valid("SN-1")
		m, clk := sigRig(t, rigOpts{state: s})
		applied(t, m, offset("50"), cmd(operator, machine.Freeze{Quantity: "gpu1.margin"}),
			cmd(operator, machine.Offset{Quantity: "psu1.rating", By: "1"}),
			cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"}))
		for _, k := range []statekey.Key{gpuBias, statekey.Held("gpu1.margin")} {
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
	rate := statekey.Quantity("psu1.rate")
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
