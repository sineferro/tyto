// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"encoding/json"
	"errors"

	"github.com/sineferro/tyto/machine/vm/qmp"
)

var errNoRun = errors.New("emulated: no emulator runs")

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
	onHeld        func()       // the lines' goroutine has taken the power line's hold reaching its limit
	onTurn        func()       // a request of the host waits for its turn at the interface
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

func (c *Controller) hookHeld() {
	if f := c.cfg.onHeld; f != nil {
		f()
	}
}

func (c *Controller) hookTurn() {
	if f := c.cfg.onTurn; f != nil {
		f()
	}
}

// LineLevel is whether the line key reads asserted on the emulator that runs now, so that a test can wait on a line.
func (c *Controller) LineLevel(key string) (bool, error) {
	c.mu.Lock()
	var client *qmp.Client
	if c.cur != nil {
		client = c.cur.client
	}
	c.mu.Unlock()
	if client == nil {
		return false, errNoRun
	}
	l := c.cfg.Recipe.Lines[key]
	v, _, err := client.Query("qom-get", map[string]any{"path": gpioPath, "property": l.Pin}, "")
	var level bool
	if err == nil {
		err = json.Unmarshal(v, &level)
	}
	return level == (l.Active == "high"), err
}
