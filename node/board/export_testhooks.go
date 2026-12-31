// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package board

import (
	"context"
	"time"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/cpld"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/machine"
)

// What the tests of a whole node ask of the controller on its board: its bounds and commands as the node meets them, the
// emulator behind it, and the words and views that no firmware of a test gives.
const (
	AskBound   = askBound
	AskMaxBody = askMaxBody
	MaxDelayed = maxDelayed
	MaxRelayed = maxRelayed

	CmdSetBootOptions = cmdSetBootOptions
	CmdGetBootOptions = cmdGetBootOptions
)

// Emulator is the emulator that runs the firmware.
func (e *Controller) Emulator() *emulated.Controller { return e.c }

// Run is the number of the run the node started last. It requires the operator's lock held.
func (e *Controller) Run() uint64 { return e.run }

// Word gives the controller w as the emulator's.
func (e *Controller) Word(w emulated.Word) { e.word(w) }

// AskWith has f answer the controller's in-band requests in the firmware's place.
func (e *Controller) AskWith(f func(context.Context, emulated.Request) (emulated.Reply, error)) {
	e.ask = f
}

// Date is the time the firmware's clock is to read now.
func (e *Controller) Date() time.Time { return e.date() }

// Carried are the connections carried to the firmware.
func (e *Controller) Carried() *forward.Table { return e.fw.conns }

// Flows are the flows of datagrams to the firmware.
func (e *Controller) Flows() *forward.Flows { return e.fw.flows }

// Packet takes in to the firmware.
func (e *Controller) Packet(in Packet) { e.packet(in) }

// HeldBack is how many datagrams a latency holds back.
func (e *Controller) HeldBack() int {
	e.fw.delayed.mu.Lock()
	defer e.fw.delayed.mu.Unlock()
	return len(e.fw.delayed.timers)
}

// HoldBack holds back a datagram that is nothing for d.
func (e *Controller) HoldBack(d time.Duration) { e.fw.delayed.after(e.node.Clock, d, func() {}) }

// DropHeld drops the datagrams held back.
func (e *Controller) DropHeld() { e.fw.delayed.stop() }

// ShowLast sets the firmware's input lines from view, and has nothing of the machine's set them, or a part, again.
func (e *Controller) ShowLast(view machine.Instant) {
	e.stopFeed()
	e.fed.Wait()
	e.pushLines(e.node.Machine(), view)
}

// Designs gives what each batch of the machine's does to part, the i-th of the recipe's I2C parts, with view as the machine.
func (e *Controller) Designs(i int, part *cpld.Port, view machine.Instant) func() {
	was := &image{}
	return func() { e.pushDesign(part, e.recipe.I2C[i], view, was) }
}

// Device is the part of the firmware device x on a bus of the controller id of node.
func Device(node Node, id answerer.ID, x platform.RecipeI2C) pldm.Part {
	return devicePart{node, id, x}
}

// PowerOf is what a PMBus part shows of the component it is.
func PowerOf(x platform.RecipeI2C, view machine.Instant) (i2c.PMBusState, bool) {
	return powerOf(x, view)
}
