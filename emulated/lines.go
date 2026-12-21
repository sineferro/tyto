// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/machine/vm/qmp"
)

const (
	linesEvery = 20 * time.Millisecond // how often the firmware's outputs are read
	// holdLimit is how long the firmware holds its power line before the computer is turned off at once.
	holdLimit = 4 * time.Second
	gpioPath  = "/machine/soc/gpio"
	resetName = "RESET"

	// Tap and Held are how long a press of a button is shown on its line: a press, and a hold of the power button.
	Tap  = 250 * time.Millisecond
	Held = 5 * time.Second
)

// outputs are the lines the firmware drives, and the word that tells of each one's assertion.
var outputs = map[string]Kind{"power-out": PowerOut, "reset-out": ResetOut, "nmi-out": NMIOut}

// wire is the lines of one run. Its rest is made before the firmware runs and then by the run's own goroutine, which alone
// holds a command of the monitor for them.
type wire struct {
	c       *Controller
	r       *run
	keys    []string        // the lines the recipe names, in order of their names
	rested  uint64          // the resets read when the last rest began
	level   map[string]bool // for each input and button, whether it was last set asserted
	was     map[string]bool // for each output, whether it was last read asserted
	hold    clock.Timer     // the power line's, while it is held and could yet turn the computer off
	refused map[string]bool
}

// newWire is the wire of r, nil where the recipe names no line.
func (c *Controller) newWire(r *run) *wire {
	if len(c.cfg.Recipe.Lines) == 0 {
		return nil
	}
	return &wire{c: c, r: r, keys: slices.Sorted(maps.Keys(c.cfg.Recipe.Lines)), level: map[string]bool{},
		was: map[string]bool{}, refused: map[string]bool{}}
}

// Set says whether the input of the firmware that the line key names is asserted. It never waits for the emulator, and is
// applied to the line the file gives, where it names one, once the run's goroutine gets to it.
func (c *Controller) Set(key string, asserted bool) {
	c.lm.Lock()
	changed := c.inputs[key] != asserted
	c.inputs[key] = asserted
	c.lm.Unlock()
	if changed {
		c.nudgeLines()
	}
}

// press is a press that is shown on a line.
type press struct{ timer clock.Timer }

// Press shows a press of the button that the line key names for d on the controller's clock. It never waits for the emulator.
// A press while no firmware runs is never shown: a line is at rest when the firmware starts.
func (c *Controller) Press(key string, d time.Duration) {
	c.mu.Lock()
	running := c.cur != nil
	c.mu.Unlock()
	if !running {
		return
	}
	p := new(press)
	c.lm.Lock()
	if old := c.shown[key]; old != nil {
		old.timer.Stop()
	}
	c.shown[key] = p
	p.timer = c.cfg.Clock.AfterFunc(d, func() {
		c.lm.Lock()
		if c.shown[key] == p {
			delete(c.shown, key)
		}
		c.lm.Unlock()
		c.nudgeLines()
	})
	c.lm.Unlock()
	c.nudgeLines()
}

func (c *Controller) nudgeLines() {
	select {
	case c.nudge <- struct{}{}:
	default:
	}
}

// want is whether the line key is asserted as it is to be set: a button while a press is shown, an input as it was last set.
func (w *wire) want(key string) bool {
	switch key {
	case "standby-good":
		return true
	case "power-button", "reset-button", "nmi-button":
		w.c.lm.Lock()
		defer w.c.lm.Unlock()
		return w.c.shown[key] != nil
	case "id-button":
		return false
	}
	w.c.lm.Lock()
	defer w.c.lm.Unlock()
	return w.c.inputs[key]
}

// note takes the answer of a command about a pin: a refusal is told once, by the line's key, and is no failure.
func (w *wire) note(key string, err error) error {
	if errors.Is(err, qmp.ErrRefused) {
		if !w.refused[key] {
			w.refused[key] = true
			w.c.logLine("the emulator refused the pin of the line " + key)
		}
		return nil
	}
	return err
}

func (w *wire) put(key string, asserted bool) error {
	l := w.c.cfg.Recipe.Lines[key]
	return w.note(key, w.r.client.Run("qom-set",
		map[string]any{"path": gpioPath, "property": l.Pin, "value": asserted == (l.Active == "high")}))
}

// rest sets every line the recipe names: the outputs to their inactive level, as the pull-ups of a board would hold them
// where the firmware drives none, the inputs to what the machine holds now, and the buttons released. What a press shown and
// a hold under way were is over. Every output counts as released from here, and a reading answered after a reset that this
// rest did not follow is thrown away.
func (w *wire) rest() error {
	w.rested = w.r.client.Seen(resetName)
	w.stopHold()
	w.c.lm.Lock()
	for _, p := range w.c.shown {
		p.timer.Stop()
	}
	clear(w.c.shown)
	w.c.lm.Unlock()
	clear(w.level)
	clear(w.was)
	for _, key := range w.keys {
		asserted := false
		if _, out := outputs[key]; !out {
			asserted = w.want(key)
			w.level[key] = asserted
		}
		if err := w.put(key, asserted); err != nil {
			return err
		}
	}
	return nil
}

// apply sets each input and button whose level is not the one it was last set to.
func (w *wire) apply() error {
	for _, key := range w.keys {
		if _, out := outputs[key]; out {
			continue
		}
		if asserted := w.want(key); asserted != w.level[key] {
			w.level[key] = asserted
			if err := w.put(key, asserted); err != nil {
				return err
			}
		}
	}
	return nil
}

// reading is what a read of an output gave: a level to go by, none because the emulator would not say, or a level that a
// reset came before and which is thrown away.
type reading int

const (
	readLevel reading = iota
	readNone
	readStale
)

// read is whether the output key is asserted now.
func (w *wire) read(key string) (asserted bool, got reading, err error) {
	l := w.c.cfg.Recipe.Lines[key]
	v, seen, err := w.r.client.Query("qom-get", map[string]any{"path": gpioPath, "property": l.Pin}, resetName)
	if err != nil {
		return false, readNone, w.note(key, err)
	}
	var level bool
	switch {
	case json.Unmarshal(v, &level) != nil:
		return false, readNone, w.note(key, qmp.ErrRefused)
	case seen > w.rested:
		return false, readStale, nil
	}
	return level == (l.Active == "high"), readLevel, nil
}

// poll reads the outputs, and tells of each that became asserted.
func (w *wire) poll() error {
	for _, key := range w.keys {
		if _, out := outputs[key]; !out {
			continue
		}
		asserted, got, err := w.read(key)
		switch {
		case err != nil:
			return err
		case got == readStale:
			return nil
		case got == readLevel:
			w.edge(key, asserted)
		}
	}
	return nil
}

func (w *wire) edge(key string, asserted bool) {
	if asserted == w.was[key] {
		return
	}
	w.was[key] = asserted
	switch {
	case !asserted && key == "power-out":
		w.stopHold()
	case asserted && key == "power-out":
		w.hold = w.c.cfg.Clock.NewTimer(holdLimit)
	}
	if asserted {
		w.c.tell(Word{Kind: outputs[key], Run: w.r.number})
	}
}

func (w *wire) stopHold() {
	if w.hold != nil {
		w.hold.Stop()
		w.hold = nil
	}
}

// held is the power line's hold reaching its limit: it is told where the line is still held.
func (w *wire) held() error {
	w.hold = nil
	asserted, got, err := w.read("power-out")
	if err != nil || got != readLevel {
		return err
	}
	w.edge("power-out", asserted)
	if asserted {
		w.c.tell(Word{Kind: PowerOutHeld, Run: w.r.number})
	}
	return nil
}

// watch keeps the lines of r until it ends: a rest after each reset the monitor tells of, the inputs and buttons as they are
// set, the outputs read each linesEvery.
func (c *Controller) watch(r *run, w *wire) {
	var tick clock.Timer
	defer func() {
		if tick != nil {
			tick.Stop()
		}
		w.stopHold()
	}()
	for {
		if r.client.Seen(resetName) > w.rested && w.rest() != nil {
			return
		}
		if tick == nil { // armed once the poll before it is done, so that the clock's next tick is not before it
			tick = c.cfg.Clock.NewTimer(linesEvery)
		}
		var hold <-chan time.Time
		if w.hold != nil {
			hold = w.hold.C()
		}
		var err error
		select {
		case <-r.ctx.Done():
			return
		case <-c.nudge:
			err = w.apply()
		case <-tick.C():
			tick = nil
			if err = w.apply(); err == nil {
				err = w.poll()
			}
		case <-hold:
			err = w.held()
			c.hookHeld()
		}
		if err != nil {
			return
		}
	}
}
