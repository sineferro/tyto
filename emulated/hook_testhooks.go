// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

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
	onAwaitRun    func()       // a start waits for the run before it, and for that run's goroutines, to end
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

func (c *Controller) hookLosing() {
	if f := c.cfg.onLosing; f != nil {
		f()
	}
}

func (c *Controller) hookClosing() {
	if f := c.cfg.onClosing; f != nil {
		f()
	}
}

func (c *Controller) hookTellerGone() {
	if f := c.cfg.onTellerGone; f != nil {
		f()
	}
}

func (c *Controller) hookAwaitTeller() {
	if f := c.cfg.onAwaitTeller; f != nil {
		f()
	}
}

func (c *Controller) hookDraining() {
	if f := c.cfg.onDraining; f != nil {
		f()
	}
}

func (c *Controller) hookAwaitRun() {
	if f := c.cfg.onAwaitRun; f != nil {
		f()
	}
}
