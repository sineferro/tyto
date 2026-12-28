// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// firmwareOf is the rig's hardware with its GPU's firmware of the kind given, realised by an AC cycle.
func firmwareOf(kind string) *platform.Hardware {
	hw := rigHardware()
	gpu := hw.Components["gpu1"]
	gpu.Firmware = []string{kind}
	hw.Components["gpu1"] = gpu
	hw.FirmwareRules["gpu."+kind] = platform.FirmwareRule{RealisedBy: "ac-cycle"}
	return hw
}

// stateOfKind is the rig's powered state with the GPU's firmware of the kind given.
func stateOfKind(kind string) map[statekey.Key]machine.Value {
	state := powered()
	delete(state, statekey.Slot("gpu1", "fw", statekey.Active))
	delete(state, statekey.Slot("gpu1", "fw", statekey.Pending))
	state[statekey.Slot("gpu1", kind, statekey.Active)] = valid("1")
	return state
}

func TestKeyCollisions(t *testing.T) {
	t.Run("a firmware kind that is no word of the key grammar builds", func(t *testing.T) {
		for _, kind := range []string{"image", "fw", "active", "pending", "power", "Staged"} {
			cfg := machine.Config{SKU: "rig", Hardware: firmwareOf(kind), State: stateOfKind(kind)}
			tryNew(t, "firmware kind "+kind, cfg, true)
		}
	})
	t.Run("a firmware kind that is a word of the key grammar is refused", func(t *testing.T) {
		for _, kind := range statekey.ClassWords {
			cfg := machine.Config{SKU: "rig", Hardware: firmwareOf(kind), State: stateOfKind(kind)}
			tryNew(t, "firmware kind "+kind, cfg, false)
		}
	})
	t.Run("a quantity by the name of the key that tells of the baseline is refused", func(t *testing.T) {
		tryNew(t, "a number held", machine.Config{SKU: "rig", Hardware: rigHardware(),
			State: with(powered(), settledKey, "1")}, false)
		hw := rigHardware()
		hw.Signals = map[string]platform.Signal{"node.baseline": {From: "3"}}
		tryNew(t, "a signal", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
	})
	t.Run("a computer and a component with one id are refused", func(t *testing.T) {
		hw := rigHardware()
		hw.Components["host"] = platform.Component{Kind: "board"}
		tryNew(t, "a computer that is a component", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
		tryNew(t, "the rig", machine.Config{SKU: "rig", Hardware: rigHardware(), State: powered()}, true)
	})
}
