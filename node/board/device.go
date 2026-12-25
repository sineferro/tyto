// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

// activationMethods is the bit a PLDM firmware device tells for each reset class that realises an image.
var activationMethods = map[string]uint16{fw.None: 1 << 0, fw.ControllerReset: 1 << 2, fw.HostReset: 1 << 3,
	fw.DCCycle: 1 << 4, fw.ACCycle: 1 << 5}

// devicePart is the part of a firmware device as the machine the node runs holds it, at whatever level that is. The image
// the device takes is written by the own flash of the part of id, the controller whose bus the device is on.
type devicePart struct {
	node Node
	id   answerer.ID
	x    platform.RecipeI2C
}

// State is what the machine holds of the part now.
func (d devicePart) State() endpoint.State {
	mo := d.node.Machine()
	view := mo.View()
	held := func(k statekey.Key) (string, bool) {
		v, ok := view.Value(k)
		return v.Text, ok && v.Validity == machine.Valid
	}
	s := endpoint.State{Methods: activationMethods[fw.Class(&mo.Platform.Hardware, d.x.Of, d.x.Firmware)]}
	s.Active, _ = held(statekey.Slot(d.x.Of, d.x.Firmware, statekey.Active))
	s.Pending, _ = held(statekey.Slot(d.x.Of, d.x.Firmware, statekey.Pending))
	_, s.Applying = view.Value(statekey.Slot(d.x.Of, d.x.Firmware, statekey.Applying))
	_, s.FellBack = view.Value(statekey.Faulted(d.x.Of, statekey.FaultFallback))
	s.Gone = absentOrDark(view, d.x.Of)
	return s
}

// Allowed reports whether the platform's firmware steps let the part take the version.
func (d devicePart) Allowed(version string) bool {
	mo := d.node.Machine()
	hw := &mo.Platform.Hardware
	active, after := capability.Held(hw, mo.View(), []machine.WriteSlot{{Component: d.x.Of, Firmware: d.x.Firmware,
		Version: version}})
	return fw.Allowed(hw, mo.Platform.Steps, mo.Platform.Bundles, mo.Bundle, active, after)
}

// Flash has the machine write the version into the part, as the part's firmware rule says.
func (d devicePart) Flash(version string, wanted func() bool) (taken bool) {
	// An act, so that a level move cannot take the state between the machine's being read and written.
	d.node.Acting(func() {
		if !wanted() {
			return
		}
		mo := d.node.Machine()
		rule, _ := mo.Platform.Hardware.FirmwareRule(d.x.Of, d.x.Firmware)
		taken = mo.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(d.id)},
			Act: machine.Flash{Images: []machine.FlashImage{{Component: d.x.Of, Firmware: d.x.Firmware, Version: version,
				For: rule.ApplyFor}}}}).Outcome == machine.Applied
	})
	return taken
}
