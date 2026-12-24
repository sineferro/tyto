// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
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
func stateOfKind(kind string) map[machine.Key]machine.Value {
	state := powered()
	delete(state, machine.Slot("gpu1", "fw", machine.Active))
	delete(state, machine.Slot("gpu1", "fw", machine.Pending))
	state[machine.Slot("gpu1", kind, machine.Active)] = valid("1")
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
		for _, kind := range machine.Classes {
			cfg := machine.Config{SKU: "rig", Hardware: firmwareOf(kind), State: stateOfKind(kind)}
			tryNew(t, "firmware kind "+kind, cfg, false)
		}
	})
	t.Run("a computer and a component with one id are refused", func(t *testing.T) {
		hw := rigHardware()
		hw.Components["host"] = platform.Component{Kind: "board"}
		tryNew(t, "a computer that is a component", machine.Config{SKU: "rig", Hardware: hw, State: powered()}, false)
		tryNew(t, "the rig", machine.Config{SKU: "rig", Hardware: rigHardware(), State: powered()}, true)
	})
}
