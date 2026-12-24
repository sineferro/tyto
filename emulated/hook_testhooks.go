// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"cmp"
	"sync/atomic"
	"time"
)

// seams are what a test of the package may set in a Config: each is called, where set, at the step its name gives, so that
// a test waits on that step and not on time.
type seams struct {
	onQueued      func(Word)   // a word was queued for the teller
	onConsole     func([]byte) // the console's ring took text: what it holds now
	onLosing      func()       // a loss has taken its run off the controller and not yet ended its process
	onClosing     func()       // Close has closed the controller and waits for its goroutines
	onTellerGone  func()       // the teller has returned
	onAwaitTeller func()       // Close has waited for every goroutine but the teller, and waits for the teller
	onDraining    func()       // a loss has ended its process and waits for the console's end
	onHeld        func()       // the lines' goroutine has taken the power line's hold reaching its limit
	onTurn        func()       // a request of the host waits for its turn at the interface
	onReset       func()       // a reset has been taken off the monitor and handed on
	onRebuilt     func()       // a reset to factory is over: the storage built, and the emulator started where it ran
	onConfirm     func()       // a read of the clock differs, and the wait for the read that confirms it is armed
	onTimeSet     func()       // a set by the firmware has been handed to TimeSet
	onPollWait    func()       // the readiness poll has armed the wait for its next try
}

func (c *Controller) hookQueued(w Word) {
	if f := c.cfg.onQueued; f != nil {
		f(w)
	}
}

func (c *Controller) hookConsole(r *ring) {
	if f := c.cfg.onConsole; f != nil {
		f(r.text())
	}
}

func call(f func()) {
	if f != nil {
		f()
	}
}

func (c *Controller) hookLosing()      { call(c.cfg.onLosing) }
func (c *Controller) hookClosing()     { call(c.cfg.onClosing) }
func (c *Controller) hookTellerGone()  { call(c.cfg.onTellerGone) }
func (c *Controller) hookAwaitTeller() { call(c.cfg.onAwaitTeller) }
func (c *Controller) hookDraining()    { call(c.cfg.onDraining) }
func (c *Controller) hookHeld()        { call(c.cfg.onHeld) }
func (c *Controller) hookTurn()        { call(c.cfg.onTurn) }
func (c *Controller) hookReset()       { call(c.cfg.onReset) }
func (c *Controller) hookRebuilt()     { call(c.cfg.onRebuilt) }

// ConsoleText is what the firmware's console holds of the run there is now, empty where there is none.
func (c *Controller) ConsoleText() string {
	c.mu.Lock()
	r := c.cur
	c.mu.Unlock()
	if r == nil {
		return ""
	}
	return string(r.ring.text())
}

// Directory is where the controller keeps its storage and sockets.
func (c *Controller) Directory() string { return c.cfg.Directory }

// set and callSet set and call a hook that another package may set while the controller runs.
func (c *Controller) set(hook *func(), f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*hook = f
}

func (c *Controller) callSet(hook *func()) {
	c.mu.Lock()
	f := *hook
	c.mu.Unlock()
	call(f)
}

// OnConfirm sets what is called once the wait for a confirming read of the clock is armed, for a test in another package,
// which cannot tell that wait's timer from others as long.
func (c *Controller) OnConfirm(f func()) { c.set(&c.cfg.onConfirm, f) }

func (c *Controller) hookConfirm() { c.callSet(&c.cfg.onConfirm) }

// OnTimeSet sets what is called once a set by the firmware has been handed to TimeSet, for a test in another package.
func (c *Controller) OnTimeSet(f func()) { c.set(&c.cfg.onTimeSet, f) }

func (c *Controller) hookTimeSet() { c.callSet(&c.cfg.onTimeSet) }

// OnPollWait sets what is called each time the readiness poll has armed the wait for its next try, for a test in another
// package, which cannot tell that wait's timer from others as long.
func (c *Controller) OnPollWait(f func()) { c.set(&c.cfg.onPollWait, f) }

func (c *Controller) hookPollWait() { c.callSet(&c.cfg.onPollWait) }

// A test lowers the message's bound so that it need not advance the clock by all of it, which would time out the monitor's
// own commands.
var lowered atomic.Int64

func messageBound() time.Duration { return cmp.Or(time.Duration(lowered.Load()), fullBound) }
