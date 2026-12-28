// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"slices"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// lineStates are the inputs of the firmware as the computer the BMC powers shows them: each is asserted while the computer's
// power region is in one of the states listed, and post-complete besides while it has reached the end of its boot.
var lineStates = map[string][]string{
	"power-good":     {statekey.PowerOn, statekey.PoweringOff},
	"sio-power-good": {statekey.PowerOn, statekey.PoweringOff},
	"sio-on-control": {statekey.PowerOn, statekey.PoweringOff},
	"host-ready":     {statekey.PowerOn, statekey.PoweringOff},
	"sio-s5":         {statekey.PowerOff},
}

// pushLines gives the controller what the firmware's input lines are to read, from the machine as it is now.
func (e *Controller) pushLines(mo Machine, view machine.Instant) {
	if mo.Computer == "" {
		return
	}
	power, _ := view.Value(statekey.Region(mo.Computer, statekey.PowerRegion))
	levels := map[string]bool{}
	for key, states := range lineStates {
		levels[key] = power.Validity == machine.Valid && slices.Contains(states, power.Text)
	}
	boot, hasBoot := view.Value(statekey.Region(mo.Computer, statekey.BootProgress))
	levels["post-complete"] = power.Validity == machine.Valid && power.Text == statekey.PowerOn &&
		(!hasBoot || boot.Text == mo.Host.Complete)
	e.c.Set(levels)
}

// Pressed shows the operator's act on the firmware's button lines, as a hand on the front panel does, whatever the machine
// does with it. The act is carried out by the machine as before: the firmware only sees it. It requires the operator's lock held.
func (e *Controller) Pressed(a machine.Act) {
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
	if key != "" && computer == e.node.Machine().Computer {
		e.c.Press(key, d)
	}
}

// HoldsPower says whether the firmware holds its power line, false for a level line and where the emulator does not say.
func (e *Controller) HoldsPower() bool {
	if l, ok := e.recipe.Lines["power-out"]; !ok || l.Mode == platform.LineLevel {
		return false
	}
	on, err := e.c.LineLevel("power-out")
	return err == nil && on
}

// line is the machine's part in an order the firmware gave on a line, from the BMC and on the machine as it is now: the act it
// ordered, nil for none. A press of its power line acts at its start; where it started the computer, a hold of the line is no
// forced off. The machine may refuse an order. An order of a level line is owed while the computer is in a transition, and
// given at its end; only one the machine refused for a transition is given again besides. It requires the operator's lock held.
func (e *Controller) line(w emulated.Word) machine.Act {
	mo := e.node.Machine()
	if w.Run != e.run || mo.Computer == "" {
		return nil
	}
	var a machine.Act
	switch w.Kind {
	case emulated.PowerOut, emulated.PowerOutHeld:
		return e.press(mo, w.Kind == emulated.PowerOutHeld)
	case emulated.PowerRaised, emulated.PowerDropped:
		e.level = w.Kind == emulated.PowerRaised
		return e.follow(mo)
	case emulated.ResetOut:
		a = machine.Reset{Target: mo.Computer, Class: machine.HostReset}
	case emulated.NMIOut:
		a = machine.Power{Computer: mo.Computer, Op: machine.NMI}
	}
	if a != nil {
		mo.Do(byBMC(a))
	}
	return a
}

func byBMC(a machine.Act) machine.Command {
	return machine.Command{From: machine.Source{Kind: machine.Controller, ID: string(answerer.BMC)}, Act: a}
}

// seenPasses bounds the reads of the computer's power for one order: each that the machine refuses as moved was read just
// before a transition's end, and the next shows that end.
const seenPasses = 3

// seen is the computer's power as the node reads it to decide an order.
func seen(mo Machine) string {
	power, _ := mo.View().Value(statekey.Region(mo.Computer, statekey.PowerRegion))
	powerRead()
	return power.Text
}

// press orders what a press of the firmware's power line, or its hold, does to the computer as its power is at the press,
// and returns the act, nil for none.
func (e *Controller) press(mo Machine, held bool) machine.Act {
	for range seenPasses {
		power := seen(mo)
		var a machine.Act
		switch {
		case !held:
			e.started = power == statekey.PowerOff
			a = e.powering(mo, power, machine.Button)
		case !e.started && (power == statekey.PowerOn || power == statekey.PoweringOn):
			a = machine.Power{Computer: mo.Computer, Op: machine.ButtonHold}
		default:
			return nil
		}
		if mo.DoSeen(byBMC(a), mo.Computer, power).Constraint != machine.Moved {
			return a
		}
	}
	return nil
}

// follow orders what the level of the firmware's power line says of the computer, and returns the act, nil for none. Where
// the computer goes on or off nothing is ordered, and the order is owed until the machine takes one of the line as it
// stands then. It requires the operator's lock held.
func (e *Controller) follow(mo Machine) machine.Act {
	e.owed.Store(true) // before the power is read, so that the feed that sees the transition's end sees it owed
	for range seenPasses {
		power := seen(mo)
		// The transition's end publishes a batch, and the feed's settle orders it then.
		if power == statekey.PoweringOn || power == statekey.PoweringOff {
			return nil
		}
		var a machine.Act = machine.Power{Computer: mo.Computer, Op: machine.Off}
		if e.level {
			a = e.powering(mo, power, machine.On)
		}
		switch mo.DoSeen(byBMC(a), mo.Computer, power).Constraint {
		case machine.Moved:
			continue
		case machine.InTransition:
		default:
			e.owed.Store(false)
		}
		return a
	}
	return nil
}

// settle gives an owed order of the level line again, which the machine takes once its transition has ended.
func (e *Controller) settle() {
	if !e.owed.Load() {
		return
	}
	e.node.Acting(func() {
		if e.owed.Load() {
			e.follow(e.node.Machine())
		}
	})
}

// powering is the order op that powers the computer on. Where it finds the computer off and the machine would take it, what
// the computer's flashes hold is told first, as a computer whose host has no interface to the controller has no Ask to tell it.
func (e *Controller) powering(mo Machine, power string, op machine.PowerOp) machine.Act {
	a := machine.Power{Computer: mo.Computer, Op: op}
	if power == statekey.PowerOff && mo.Takes(byBMC(a)) {
		e.takeImages(mo)
	}
	return a
}

// takeImages tells the machine what the flashes that hold the firmware of parts of the computer hold, as the computer takes
// its images at each start. A flash that cannot be read changes nothing, and is logged at the first start it fails, not again
// until a start reads them all. It requires the operator's lock held.
func (e *Controller) takeImages(mo Machine) {
	unread := false
	for _, h := range e.c.ReadHeld(func(part string) bool { return mo.PartOf(mo.Computer, part) }) {
		if h.Err != nil {
			unread = true
			continue
		}
		mo.Do(byBMC(machine.Found{Component: h.Component, Firmware: h.Firmware, Version: h.Version, Valid: h.Valid,
			Rewritten: h.Rewritten}))
	}
	if unread && !e.unread {
		e.node.Log("a flash that holds a part's firmware could not be read at the host's start: the machine keeps what it had")
	}
	e.unread = unread
}
