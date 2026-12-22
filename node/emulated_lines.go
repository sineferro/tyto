// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"slices"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/answerer"
)

// lineStates are the inputs of the firmware as the computer the BMC powers shows them: each is asserted while the computer's
// power region is in one of the states listed, and post-complete besides while it has reached the end of its boot.
var lineStates = map[string][]string{
	"power-good":     {machine.PowerOn, machine.PoweringOff},
	"sio-power-good": {machine.PowerOn, machine.PoweringOff},
	"sio-on-control": {machine.PowerOn, machine.PoweringOff},
	"host-ready":     {machine.PowerOn, machine.PoweringOff},
	"sio-s5":         {machine.PowerOff},
}

// pushLines gives the controller what the firmware's input lines are to read, from the machine as it is now.
func (e *emulatedBMC) pushLines(mo *model, view machine.Instant) {
	if mo.computer == "" {
		return
	}
	power, _ := view.Value(machine.Region(mo.computer, machine.PowerRegion))
	levels := map[string]bool{}
	for key, states := range lineStates {
		levels[key] = power.Validity == machine.Valid && slices.Contains(states, power.Text)
	}
	boot, hasBoot := view.Value(machine.Region(mo.computer, machine.BootProgress))
	levels["post-complete"] = power.Validity == machine.Valid && power.Text == machine.PowerOn &&
		(!hasBoot || boot.Text == mo.host.Complete)
	e.c.Set(levels)
}

// pressed shows the operator's act on the firmware's button lines, as a hand on the front panel does, whatever the machine
// does with it. The act is carried out by the machine as before: the firmware only sees it. It requires opmu held.
func (e *emulatedBMC) pressed(a machine.Act) {
	var key string
	d := emulated.Tap
	var computer string
	switch a := a.(type) {
	case machine.Power:
		computer = a.Computer
		switch a.Op {
		case machine.Button:
			key = "power-button"
		case machine.ButtonHold:
			key, d = "power-button", emulated.Held
		case machine.NMI:
			key = "nmi-button"
		}
	case machine.Reset:
		if a.Class == machine.HostReset {
			key, computer = "reset-button", a.Target
		}
	}
	if key != "" && computer == e.n.model.computer {
		e.c.Press(key, d)
	}
}

// line is the machine's part in an order the firmware gave on a line, from the BMC and on the machine as it is now: the act it
// ordered, nil for none. A press of its power line acts at its start; where it started the computer, a hold of the line is no
// forced off. The machine may refuse an order, and no order is given again. It requires opmu held.
func (e *emulatedBMC) line(w emulated.Word) machine.Act {
	n := e.n
	mo := n.modelNow()
	if w.Run != e.run || mo == nil || mo.computer == "" {
		return nil
	}
	power, _ := mo.m.View().Value(machine.Region(mo.computer, machine.PowerRegion))
	var a machine.Act
	switch w.Kind {
	case emulated.PowerOut:
		e.started = power.Text == machine.PowerOff
		a = machine.Power{Computer: mo.computer, Op: machine.Button}
	case emulated.PowerOutHeld:
		if !e.started && (power.Text == machine.PowerOn || power.Text == machine.PoweringOn) {
			a = machine.Power{Computer: mo.computer, Op: machine.ButtonHold}
		}
	case emulated.ResetOut:
		a = machine.Reset{Target: mo.computer, Class: machine.HostReset}
	case emulated.NMIOut:
		a = machine.Power{Computer: mo.computer, Op: machine.NMI}
	}
	if a != nil {
		mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(answerer.BMC)}, Act: a})
	}
	return a
}
