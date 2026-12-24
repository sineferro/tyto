// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
)

// activationMethods is the bit a PLDM firmware device tells for each reset class that realises an image.
var activationMethods = map[string]uint16{fw.None: 1 << 0, fw.ControllerReset: 1 << 2, fw.HostReset: 1 << 3,
	fw.DCCycle: 1 << 4, fw.ACCycle: 1 << 5}

// devicePart is the part of a firmware device as the machine the node runs holds it, at whatever level that is. The image
// the device takes is written by the own flash of the part of id, the controller whose bus the device is on.
type devicePart struct {
	n  *Node
	id answerer.ID
	x  platform.RecipeI2C
}

// State is what the machine holds of the part now.
func (d devicePart) State() endpoint.State {
	mo := d.n.modelNow()
	if mo == nil {
		return endpoint.State{Gone: true}
	}
	view := mo.m.View()
	held := func(k machine.Key) (string, bool) {
		v, ok := view.Value(k)
		return v.Text, ok && v.Validity == machine.Valid
	}
	s := endpoint.State{Methods: activationMethods[fw.Class(&mo.pl.Hardware, d.x.Of, d.x.Firmware)]}
	s.Active, _ = held(machine.Slot(d.x.Of, d.x.Firmware, machine.Active))
	s.Pending, _ = held(machine.Slot(d.x.Of, d.x.Firmware, machine.Pending))
	_, s.Applying = view.Value(machine.Slot(d.x.Of, d.x.Firmware, machine.Applying))
	_, s.FellBack = view.Value(machine.Faulted(d.x.Of, machine.FaultFallback))
	_, absent := view.Value(machine.Faulted(d.x.Of, machine.FaultAbsent))
	_, dark := view.Value(machine.Faulted(d.x.Of, machine.FaultDark))
	s.Gone = absent || dark
	return s
}

// Allowed reports whether the platform's firmware steps let the part take the version.
func (d devicePart) Allowed(version string) bool {
	mo := d.n.modelNow()
	if mo == nil {
		return false
	}
	hw := &mo.pl.Hardware
	active, after := capability.Held(hw, mo.m.View(), []machine.WriteSlot{{Component: d.x.Of, Firmware: d.x.Firmware,
		Version: version}})
	return fw.Allowed(hw, mo.pl.Steps, mo.pl.Bundles, mo.bundle, active, after)
}

// Flash has the machine write the version into the part, as the part's firmware rule says.
func (d devicePart) Flash(version string, wanted func() bool) bool {
	// Held so that a level move or a restore cannot take the state between the machine's being read and written.
	d.n.opmu.Lock()
	defer d.n.opmu.Unlock()
	mo := d.n.modelNow()
	if mo == nil || !wanted() {
		return false
	}
	rule := fw.Rule(&mo.pl.Hardware, d.x.Of, d.x.Firmware)
	return mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(d.id)},
		Act: machine.Flash{Images: []machine.FlashImage{{Component: d.x.Of, Firmware: d.x.Firmware, Version: version,
			For: rule.ApplyFor}}}}).Outcome == machine.Applied
}
