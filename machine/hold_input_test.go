// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	gpuLoad      = statekey.Quantity("gpu1.load")
	gpuTotal     = statekey.Quantity("gpu1.total")
	gpuLoadInput = statekey.Input("gpu1.load")
)

// inputHardware is the signal rig with an input on the GPU, of one decimal, and a signal that reads it.
func inputHardware() *platform.Hardware {
	hw := sigHardware()
	hw.Signals["gpu1.load"] = platform.Signal{From: "250.0", Input: true}
	hw.Signals["gpu1.total"] = platform.Signal{From: "sum(gpu1.load, 50)"}
	return hw
}

func inputRig(t testing.TB) (*machine.Core, *clock.Driven) { return inputRigAt(t, epoch) }

func inputRigAt(t testing.TB, at time.Time) (*machine.Core, *clock.Driven) {
	t.Helper()
	s := sigOn()
	s[statekey.Serial("gpu1")] = valid("SN-1")
	clk := clock.NewDriven(at)
	return build(t, rigOpts{hw: inputHardware(), state: s, clk: clk}), clk
}

func gives(text string) machine.Command {
	return cmd(operator, machine.SetInput{Quantity: "gpu1.load", Text: text})
}

func TestSetInput(t *testing.T) {
	loadIs := func(op machine.Act) machine.Command { return cmd(operator, op) }
	t.Run("an input reads its constant until it is given a value, which it and what reads it show from the next tick",
		func(t *testing.T) {
			m, clk := inputRig(t)
			clk.Advance(time.Second)
			wantTexts(t, m, "with nothing given", map[statekey.Key]string{gpuLoad: "250.0", gpuTotal: "300.0"})
			if v, ok := m.View().Value(gpuLoadInput); ok {
				t.Errorf("an input given nothing holds %+v", v)
			}
			seq := m.View().Seq()
			mustDo(t, m, gives("310.5"), machine.Applied)
			wantBatches(t, since(t, m, seq), batch(gives("310.5"), clk.Now(), set(gpuLoadInput, "310.5")))
			for range 3 {
				clk.Advance(time.Second)
				wantTexts(t, m, "at a tick", map[statekey.Key]string{gpuLoad: "310.5", gpuTotal: "360.5"})
			}
			mustDo(t, m, gives("250"), machine.Applied)
			clk.Advance(time.Second)
			wantTexts(t, m, "given its constant", map[statekey.Key]string{gpuLoad: "250.0", gpuTotal: "300.0",
				gpuLoadInput: "250"})
		})
	t.Run("a value is written in the finer of its decimals and the constant's, and a reader keeps its own",
		func(t *testing.T) {
			m, clk := inputRig(t)
			for text, want := range map[string][2]string{"310.26": {"310.26", "360.3"}, "-7": {"-7.0", "43.0"}} {
				mustDo(t, m, gives(text), machine.Applied)
				clk.Advance(time.Second)
				wantTexts(t, m, "given "+text, map[statekey.Key]string{gpuLoad: want[0], gpuTotal: want[1]})
			}
		})
	t.Run("the value it has already changes nothing", func(t *testing.T) {
		m, _ := inputRig(t)
		mustDo(t, m, gives("310.5"), machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, gives("310.5"), machine.Applied)
		nothingPublished(t, m, seq, "the same value again")
	})
	t.Run("one taken back reads its constant again, and one that was given nothing stays so", func(t *testing.T) {
		m, clk := inputRig(t)
		seq := m.View().Seq()
		mustDo(t, m, gives(""), machine.Applied)
		nothingPublished(t, m, seq, "nothing to take back")
		mustDo(t, m, gives("310.5"), machine.Applied)
		clk.Advance(time.Second)
		mustDo(t, m, gives(""), machine.Applied)
		if v, ok := m.View().Value(gpuLoadInput); ok {
			t.Errorf("an input taken back holds %+v", v)
		}
		clk.Advance(time.Second)
		wantTexts(t, m, "taken back", map[statekey.Key]string{gpuLoad: "250.0", gpuTotal: "300.0"})
	})
	t.Run("one that an offset would drive past the range without its value is not taken back", func(t *testing.T) {
		m, _ := inputRig(t)
		applied(t, m, gives("0.5"), loadIs(machine.Offset{Quantity: "gpu1.load", By: "999999999"}))
		refusedAll(t, m, machine.Invalid, gives(""))
	})
	t.Run("a hold wins over the value, and its release shows the value given meanwhile", func(t *testing.T) {
		m, clk := inputRig(t)
		applied(t, m, gives("310.5"), loadIs(machine.SetSignal{Quantity: "gpu1.load", Text: "99"}), gives("320.5"))
		clk.Advance(time.Second)
		wantTexts(t, m, "held", map[statekey.Key]string{gpuLoad: "99", gpuTotal: "149.0"})
		mustDo(t, m, loadIs(machine.SetSignal{Quantity: "gpu1.load"}), machine.Applied)
		clk.Advance(time.Second)
		wantTexts(t, m, "released", map[statekey.Key]string{gpuLoad: "320.5", gpuTotal: "370.5"})
	})
	t.Run("a freeze keeps the reading of the value it last had", func(t *testing.T) {
		m, clk := inputRig(t)
		mustDo(t, m, gives("310.5"), machine.Applied)
		clk.Advance(time.Second)
		applied(t, m, loadIs(machine.Freeze{Quantity: "gpu1.load"}), gives("320.5"))
		clk.Advance(time.Second)
		wantValue(t, m, gpuLoad, "310.5", "a tick after a freeze and another value")
	})
	t.Run("an offset is added to the value, written in the finer of their decimals", func(t *testing.T) {
		m, clk := inputRig(t)
		applied(t, m, gives("310.5"), loadIs(machine.Offset{Quantity: "gpu1.load", By: "-0.25"}))
		clk.Advance(time.Second)
		wantTexts(t, m, "offset", map[statekey.Key]string{gpuLoad: "310.25", gpuTotal: "360.3"})
	})
	t.Run("it outlasts what its part goes through, and reads again once the part can be read", func(t *testing.T) {
		for what, c := range map[string]struct {
			lost, back []machine.Command
			while      machine.Validity
		}{
			"a loss of AC":  {[]machine.Command{feedOff}, []machine.Command{feedOn, hostOn}, machine.Unpowered},
			"a power cycle": {[]machine.Command{hostOff}, []machine.Command{hostOn}, machine.Unpowered},
			"a removal":     {[]machine.Command{gpuGone}, []machine.Command{gpuBack}, machine.Absent},
			"a reseat":      {nil, []machine.Command{loadIs(machine.Reseat{Component: "gpu1"})}, machine.Valid},
			"a replacement": {nil, []machine.Command{loadIs(machine.Replace{Component: "gpu1", Serial: "SN-2"})}, machine.Valid},
			"a controller's reset": {nil, []machine.Command{cmd(bmc, machine.Reset{Target: "bmc",
				Class: machine.ControllerReset})}, machine.Valid},
		} {
			m, clk := inputRig(t)
			mustDo(t, m, gives("310.5"), machine.Applied)
			clk.Advance(time.Second)
			applied(t, m, c.lost...)
			clk.Advance(time.Second)
			if v, _ := m.View().Value(gpuLoad); v.Validity != c.while {
				t.Errorf("%s: meanwhile it reads %+v, want it %s", what, v, c.while)
			}
			applied(t, m, c.back...)
			clk.Advance(time.Second)
			wantTexts(t, m, "after "+what, map[statekey.Key]string{gpuLoad: "310.5", gpuTotal: "360.5"})
		}
	})
	t.Run("a signal that a value drives past the range a number is written in is not sampled", func(t *testing.T) {
		m, clk := inputRig(t)
		mustDo(t, m, gives("999999999"), machine.Applied)
		clk.Advance(time.Second)
		wantValue(t, m, gpuLoad, "999999999.0", "the largest value")
		if v, _ := m.View().Value(gpuTotal); v.Validity != machine.NotSampled {
			t.Errorf("the sum past the range reads %+v, want it not sampled", v)
		}
	})
	t.Run("of an offset and a value, the one that with the other would drive the signal past the range is refused",
		func(t *testing.T) {
			offsets := func(by string) machine.Command { return loadIs(machine.Offset{Quantity: "gpu1.load", By: by}) }
			m, _ := inputRig(t)
			mustDo(t, m, offsets("999999000"), machine.Applied)
			refusedAll(t, m, machine.Invalid, gives("1000"), gives("-1000"))
			mustDo(t, m, gives("999.5"), machine.Applied)
			m, clk := inputRig(t)
			mustDo(t, m, gives("999999999"), machine.Applied)
			refusedAll(t, m, machine.Invalid, offsets("1"), offsets("-1"))
			mustDo(t, m, offsets("0.5"), machine.Applied)
			clk.Advance(time.Second)
			wantValue(t, m, gpuLoad, "999999999.5", "the largest value offset within the range")
		})
	t.Run("no input, no number, or another source is refused", func(t *testing.T) {
		m, _ := inputRig(t)
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.SetInput{Quantity: "gpu9.load", Text: "1"}),
			cmd(operator, machine.SetInput{Quantity: "psu1.rating", Text: "1"}),
			cmd(operator, machine.SetInput{Quantity: "psu1.rating"}), gives("hot"), gives("2.5e-9"),
			gives("1.1234567"), gives("1234567890"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.SetInput{Quantity: "gpu1.load", Text: "1"}))
	})
}

// Many inputs change at one instant, in one batch, or none does.
func TestSetInputs(t *testing.T) {
	hw := inputHardware()
	hw.Signals["psu1.load0"] = platform.Signal{From: "100", Input: true}
	m, clk := driven(t, rigOpts{hw: hw, state: sigOn()})
	of := func(all ...machine.SetInput) machine.Command { return cmd(operator, machine.SetInputs{Inputs: all}) }
	gpu, psu := machine.SetInput{Quantity: "gpu1.load", Text: "310.5"}, machine.SetInput{Quantity: "psu1.load0", Text: "7"}
	psuInput := statekey.Input("psu1.load0")

	seq, both := m.View().Seq(), of(gpu, psu)
	mustDo(t, m, both, machine.Applied)
	wantBatches(t, since(t, m, seq), batch(both, clk.Now(), set(gpuLoadInput, "310.5"), set(psuInput, "7")))
	both.Act.(machine.SetInputs).Inputs[0].Text = "9"
	if got := since(t, m, seq)[0].Cause.Act.(machine.SetInputs).Inputs[0]; got.Text != "310.5" {
		t.Errorf("a change of what was given shows in the history as %+v", got)
	}
	clk.Advance(time.Second)
	wantTexts(t, m, "given both", map[statekey.Key]string{gpuLoad: "310.5", statekey.Quantity("psu1.load0"): "7"})

	seq = m.View().Seq()
	other := machine.SetInput{Quantity: "gpu1.load", Text: "1"}
	refusedAll(t, m, machine.Invalid, of(), of(other, machine.SetInput{Quantity: "psu1.rating", Text: "1"}),
		of(other, machine.SetInput{Quantity: "psu1.load0", Text: "hot"}), of(other, psu, other))
	refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.SetInputs{Inputs: []machine.SetInput{other}}))
	nothingPublished(t, m, seq, "what is refused")

	mustDo(t, m, of(other, machine.SetInput{Quantity: "psu1.load0"}), machine.Applied)
	if v, ok := m.View().Value(psuInput); ok {
		t.Errorf("an input taken back beside one that is given holds %+v", v)
	}
	wantTexts(t, m, "the other one", map[statekey.Key]string{gpuLoadInput: "1"})
}

func TestInputSnapshot(t *testing.T) {
	t.Run("a restore gives the value saved, not one given since", func(t *testing.T) {
		m, clk := inputRig(t)
		mustDo(t, m, gives("310.5"), machine.Applied)
		clk.Advance(time.Second)
		blob := saved(t, m)
		mustDo(t, m, gives("320.5"), machine.Applied)
		clk.Advance(time.Second)
		mustRestore(t, m, blob)
		clk.Advance(time.Second)
		wantValue(t, m, gpuLoad, "310.5", "a tick after the restore")
	})
	t.Run("a snapshot of the machine from before its signal was an input restores, dropping the value given since",
		func(t *testing.T) {
			hw := inputHardware()
			hw.Signals["gpu1.load"] = platform.Signal{From: "250.0"}
			was, _ := driven(t, rigOpts{hw: hw, state: sigOn()})
			m, clk := inputRig(t)
			mustDo(t, m, gives("310.5"), machine.Applied)
			mustRestore(t, m, saved(t, was))
			if v, ok := m.View().Value(gpuLoadInput); ok {
				t.Errorf("after the restore the input holds %+v", v)
			}
			clk.Advance(time.Second)
			wantValue(t, m, gpuLoad, "250.0", "a tick after the restore")
		})
	t.Run("a value of a signal that is no input, or one no input can be given, is refused", func(t *testing.T) {
		m, _ := inputRig(t)
		mustDo(t, m, gives("310.5"), machine.Applied)
		blob := saved(t, m)
		for what, edit := range map[string]func(state map[string]any){
			"of another signal": func(s map[string]any) { s["i:psu1.rating"] = s[gpuLoadInput.String()] },
			"of no signal":      func(s map[string]any) { s["i:gpu9.load"] = s[gpuLoadInput.String()] },
			"of no number":      func(s map[string]any) { s[gpuLoadInput.String()].(map[string]any)["text"] = "hot" },
			"in exponent form":  func(s map[string]any) { s[gpuLoadInput.String()].(map[string]any)["text"] = "1e3" },
			"not valid":         func(s map[string]any) { s[gpuLoadInput.String()].(map[string]any)["validity"] = "absent" },
			"an offset would drive past the range": func(s map[string]any) {
				offset := maps.Clone(s[gpuLoadInput.String()].(map[string]any))
				offset["text"] = "999999700"
				s[statekey.Biased("gpu1.load").String()] = offset
			},
		} {
			bad := mutate(t, blob, func(v map[string]any) { edit(stateOf(v)) })
			if err := m.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("Restore of a value %s = %v, want ErrSnapshot", what, err)
			}
		}
	})
}

// A machine may start with a value given, as one whose outside world was set before it.
func TestInputStart(t *testing.T) {
	for text, ok := range map[string]bool{"310.5": true, "hot": false} {
		s := sigOn()
		s[gpuLoadInput] = valid(text)
		tryNew(t, "a start given "+text, machine.Config{SKU: "sig", Hardware: inputHardware(), State: s}, ok)
	}
	s := sigOn()
	s[gpuLoadInput] = valid("310.5")
	clk := clock.NewDriven(epoch)
	m := build(t, rigOpts{hw: inputHardware(), state: s, clk: clk})
	clk.Advance(time.Second)
	wantTexts(t, m, "a tick after a start given 310.5", map[statekey.Key]string{gpuLoad: "310.5", gpuTotal: "360.5"})
}

func TestInputDefinition(t *testing.T) {
	for from, ok := range map[string]bool{"250": true, "-2.5": true, "noise(40, 2)": false, "fan1.rpm": false,
		"counter(1)": false, "2.5e-9": false} {
		hw := sigHardware()
		hw.Signals["gpu1.load"] = platform.Signal{From: from, Input: true}
		tryNew(t, "an input from "+from, machine.Config{SKU: "sig", Hardware: hw, State: sigOn()}, ok)
	}
}
