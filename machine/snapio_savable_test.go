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

// A state is refused unless a save could hold it.
func TestCoherentStates(t *testing.T) {
	_, dc := cycling(t, machine.DCCycle)
	tryRestore(t, dc)
	tryRestore(t, saved(t, build(t, rigOpts{state: dark()})))
	tryRestore(t, saved(t, build(t, rigOpts{state: standby()})))
	for name, s := range map[string]map[statekey.Key]machine.Value{
		"AC off with the host on":     with(dark(), hostPower, statekey.PowerOn),
		"AC off with a part on":       with(dark(), pw("fan1"), statekey.PowerOn),
		"standby with the host on":    with(standby(), hostPower, statekey.PowerOn),
		"a region not valid":          withValue(powered(), pw("nic1"), machine.Unpowered),
		"a slot not valid":            withValue(powered(), gpuActive, machine.Absent),
		"the node's region not valid": withValue(powered(), nodePower, machine.Failed),
		"boot progress not valid":     withValue(powered(), hostBoot, machine.NotSampled),
	} {
		t.Run(name, func(t *testing.T) {
			tryNew(t, name, machine.Config{SKU: "rig", Hardware: rigHardware(), State: s}, false)
			blob := mutate(t, calmBlob(t), func(v map[string]any) {
				for k, x := range s {
					stateOf(v)[k.String()] = map[string]any{"text": x.Text, "validity": string(x.Validity)}
				}
			})
			tryRestore(t, blob, machine.ErrSnapshot)
		})
	}
	t.Run("a quantity may be any validity", func(t *testing.T) {
		build(t, rigOpts{state: withValue(powered(), statekey.Quantity("gpu1.temp0"), machine.Failed)})
	})
	t.Run("without AC nothing is pending", func(t *testing.T) {
		tryRestore(t, mutate(t, dc, func(v map[string]any) {
			for k, x := range stateOf(v) {
				if k == nodePower.String() {
					x.(map[string]any)["text"] = statekey.ACOff
				} else if slices.ContainsFunc(mapPw(rigParts), func(p statekey.Key) bool { return p.String() == k }) {
					x.(map[string]any)["text"] = statekey.PowerOff
				}
			}
		}), machine.ErrSnapshot)
	})
	t.Run("on standby no computer is mid-transition", func(t *testing.T) {
		tryRestore(t, withText(t, dc, nodePower, statekey.Standby),
			machine.ErrSnapshot)
	})
}

func withValue(s map[statekey.Key]machine.Value, key statekey.Key, v machine.Validity) map[statekey.Key]machine.Value {
	x := s[key]
	if x.Text == "" {
		x.Text = "1"
	}
	x.Validity = v
	s[key] = x
	return s
}

// Whatever the machine holds, a save of it restores to the same.
func TestSavesRestore(t *testing.T) {
	t.Run("a version is text a snapshot can hold", func(t *testing.T) {
		defer machine.SetLimits(1<<30, 1<<20, 64)()
		m := build(t, rigOpts{})
		mustDo(t, m, stageImage("gpu1", string(bytes.Repeat([]byte("v"), 64))), machine.Applied)
		mustDo(t, m, stageImage("gpu1", string(bytes.Repeat([]byte("v"), 65))), machine.Invalid)
		mustDo(t, m, stageImage("gpu1", "a\xffb"), machine.Invalid)
		restoresInto(t, m, rigOpts{}, "the save does not restore")
	})
	t.Run("a configuration a snapshot cannot hold is refused", func(t *testing.T) {
		defer machine.SetLimits(1<<30, 1<<20, 64)()
		long := string(bytes.Repeat([]byte("v"), 65))
		for name, c := range map[string]machine.Config{
			"a long text":         {SKU: "rig", State: with(powered(), gpuActive, long)},
			"a text not UTF-8":    {SKU: "rig", State: with(powered(), gpuActive, "a\xffb")},
			"a long key":          {SKU: "rig", State: with(powered(), statekey.Quantity(long), "1")},
			"a key not UTF-8":     {SKU: "rig", State: with(powered(), statekey.Quantity("a\xff"), "1")},
			"a long platform":     {SKU: long, State: powered()},
			"a platform not text": {SKU: "r\xffg", State: powered()},
		} {
			t.Run(name, func(t *testing.T) {
				c.Hardware = rigHardware()
				tryNew(t, name, c, false)
			})
		}
		build(t, rigOpts{state: with(powered(), gpuActive, string(bytes.Repeat([]byte("v"), 64)))})
	})
	t.Run("AC loss takes down a computer whose chart does not list it, and the save restores", func(t *testing.T) {
		hw := rigHardware()
		delete(hw.Statechart["host"].ParentEvents, "ac-loss")
		m, clk := driven(t, rigOpts{hw: hw, delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		applied(t, m, hostOff, feedOff)
		seq := m.View().Seq()
		if c, v := rigClass(m.View()), read(m.View(), hostBoot); c != "dark" || v[hostBoot] != valid(statekey.BootNone) {
			t.Errorf("the rig is %q with boot progress %+v without AC, want dark and at its start", c, v)
		}
		clk.Advance(time.Hour)
		nothingPublished(t, m, seq, "the power-off AC loss ended")
		restoresInto(t, m, rigOpts{hw: hw}, "the save does not restore")
	})
}

// Every key a machine can come to hold is one a snapshot can hold, not only those it starts with.
func TestKeysSavable(t *testing.T) {
	hw := twinHardware()
	const g = "gpu-with-a-long-id"
	hw.Components = map[string]platform.Component{g: {Kind: "gpu", Firmware: []string{"fw"}}}
	hw.FirmwareRules = map[string]platform.FirmwareRule{"gpu.fw": {RealisedBy: string(machine.ACCycle)}}
	state := with(twinOff(), statekey.Slot(g, "fw", statekey.Active), "1")
	cfg := machine.Config{SKU: "t", Hardware: hw, State: state, Clock: clock.NewDriven(epoch), History: 8}
	within := func(t *testing.T, limit int, ok bool) {
		t.Helper()
		defer machine.SetLimits(1<<30, 1<<20, limit)()
		tryNew(t, fmt.Sprintf("keys up to %d bytes", limit), cfg, ok)
	}
	t.Run("an applying slot", func(t *testing.T) {
		within(t, len(statekey.Slot(g, "fw", statekey.Applying)), true)
		within(t, len(statekey.Slot(g, "fw", statekey.Pending)), false)
	})
	t.Run("a computer's mailbox", func(t *testing.T) {
		hw.Components = nil
		cfg.State = twinOff()
		within(t, len(statekey.Region("host", statekey.BootConsumedNext)), true)
		within(t, len(statekey.Region("host", statekey.BootConsumedNext))-1, false)
	})
}
