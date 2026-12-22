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
	onReset       func()       // a reset has been taken off the monitor and handed on
	onRebuilt     func()       // a reset to factory is over: the storage built, and the emulator started where it ran
	onConfirm     func()       // a read of the clock differs, and the wait for the read that confirms it is armed
	onTimeSet     func()       // a set by the firmware has been handed to TimeSet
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

func (c *Controller) hookReset() {
	if f := c.cfg.onReset; f != nil {
		f()
	}
}

func (c *Controller) hookRebuilt() {
	if f := c.cfg.onRebuilt; f != nil {
		f()
	}
}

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

// OnConfirm sets what is called once the wait for a confirming read of the clock is armed, for a test in another package,
// which cannot tell that wait's timer from others as long.
func (c *Controller) OnConfirm(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.onConfirm = f
}

func (c *Controller) hookConfirm() {
	c.mu.Lock()
	f := c.cfg.onConfirm
	c.mu.Unlock()
	if f != nil {
		f()
	}
}

// OnTimeSet sets what is called once a set by the firmware has been handed to TimeSet, for a test in another package.
func (c *Controller) OnTimeSet(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.onTimeSet = f
}

func (c *Controller) hookTimeSet() {
	c.mu.Lock()
	f := c.cfg.onTimeSet
	c.mu.Unlock()
	if f != nil {
		f()
	}
}
