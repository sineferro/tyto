// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qmp"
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

// buttons are the lines an operator's press is shown on, which no change of the machine holds back.
var buttons = map[string]bool{"power-button": true, "reset-button": true, "nmi-button": true}

// wire is the lines of one run. Its rest is made before the firmware runs and then by the run's own goroutine, which alone
// holds a command of the monitor for them.
type wire struct {
	c       *Controller
	r       *run
	keys    []string        // the lines the recipe names, in the order the file gives them
	rested  uint64          // the resets read when the last rest began
	powered bool            // no reset has followed the launch that gave the controller its power
	level   map[string]bool // for each input and button, whether it was last set asserted
	was     map[string]bool // for each output read since the last rest, whether it was last read asserted
	hold    clock.Timer     // the power line's, while it is held and could yet turn the computer off
	step    clock.Timer     // the delay of the line next to change, while it runs
	stepFor string          // that line
	refused map[string]bool
}

// newWire is the wire of r, nil where the recipe names no line; powered says that r's launch gave the controller its power.
func (c *Controller) newWire(r *run, powered bool) *wire {
	if len(c.cfg.Recipe.Lines) == 0 {
		return nil
	}
	return &wire{c: c, r: r, powered: powered, keys: c.cfg.Recipe.LineKeys(), level: map[string]bool{},
		was: map[string]bool{}, refused: map[string]bool{}}
}

// Set says, for each input of the firmware that levels names by its line's key, whether it is asserted. It never waits for the
// emulator. The inputs that change are one change: once the run's goroutine gets to it, they are applied to the lines the file
// gives, one after another in the file's order.
func (c *Controller) Set(levels map[string]bool) {
	c.lm.Lock()
	changed := false
	for key, asserted := range levels {
		changed = changed || c.inputs[key] != asserted
		c.inputs[key] = asserted
	}
	c.lm.Unlock()
	if changed {
		c.nudgeLines()
	}
}

var errNoRun = errors.New("emulated: no emulator runs")

// LineLevel is whether the line key reads asserted on the emulator that runs now, by a query of its own, not the last
// poll's reading.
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

func (c *Controller) nudgeLines() { signal(c.nudge) }

// want is whether the line key is asserted as it is to be set: a button while a press is shown, an input as it was last set.
func (w *wire) want(key string) bool {
	switch {
	case key == "standby-good":
		return true
	case buttons[key]:
		w.c.lm.Lock()
		defer w.c.lm.Unlock()
		return w.c.shown[key] != nil
	case key == "id-button":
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
	stopTimer(&w.hold)
	w.c.lm.Lock()
	for _, p := range w.c.shown {
		p.timer.Stop()
	}
	clear(w.c.shown)
	w.c.lm.Unlock()
	stopTimer(&w.step)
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

// apply sets each input and button whose level is not the one it was last set to, one after another in the file's order. An
// input with a delay for its edge is not set yet, save served, whose delay has run with no line set before it since: its
// delay starts, and the inputs after it wait with it. No input is set while a delay runs; a button is set at once.
func (w *wire) apply(served string) error {
	put := false
	for _, key := range w.keys {
		if _, out := outputs[key]; out || w.step != nil && !buttons[key] {
			continue
		}
		asserted := w.want(key)
		if asserted == w.level[key] {
			continue
		}
		if d := w.delay(key, asserted); d > 0 && (key != served || put) {
			w.step, w.stepFor = w.c.cfg.Clock.NewTimer(d), key
			continue
		}
		put = true
		w.level[key] = asserted
		if err := w.put(key, asserted); err != nil {
			return err
		}
	}
	return nil
}

func (w *wire) delay(key string, asserted bool) time.Duration {
	d := w.c.cfg.Recipe.Lines[key].Delay
	if asserted {
		return d.Assert
	}
	return d.Deassert
}

// stopTimer stops the timer at t, if one is armed there, and leaves none.
func stopTimer(t *clock.Timer) {
	if *t != nil {
		(*t).Stop()
		*t = nil
	}
}

// firing is the channel of t, one that never fires for none.
func firing(t clock.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C()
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
	// Without its controller's power a computer of a level line cannot run, so the line is then told as first read too. A
	// reset leaves a running computer running: only a move of the firmware's orders anything after it.
	level := key == "power-out" && w.c.cfg.Recipe.Lines[key].Mode == platform.LineLevel
	was, read := w.was[key]
	w.was[key] = asserted
	if asserted == was && (read || !level || !w.powered) {
		return
	}
	if level {
		kind := PowerDropped
		if asserted {
			kind = PowerRaised
		}
		w.c.tell(Word{Kind: kind, Run: w.r.number})
		return
	}
	switch {
	case !asserted && key == "power-out":
		stopTimer(&w.hold)
	case asserted && key == "power-out":
		w.hold = w.c.cfg.Clock.NewTimer(holdLimit)
	}
	if asserted {
		w.c.tell(Word{Kind: outputs[key], Run: w.r.number})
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
		stopTimer(&tick)
		stopTimer(&w.hold)
		stopTimer(&w.step)
	}()
	for {
		if r.client.Seen(resetName) > w.rested {
			w.powered = false
			if w.rest() != nil {
				return
			}
		}
		if tick == nil { // armed once the poll before it is done, so that the clock's next tick is not before it
			tick = c.cfg.Clock.NewTimer(linesEvery)
		}
		var err error
		select {
		case <-r.ctx.Done():
			return
		case <-c.nudge:
			err = w.apply("")
		case <-tick.C():
			tick = nil
			if err = w.apply(""); err == nil {
				err = w.poll()
			}
		case <-firing(w.step):
			w.step = nil
			err = w.apply(w.stepFor)
		case <-firing(w.hold):
			err = w.held()
			c.hookHeld()
		}
		if err != nil {
			return
		}
	}
}
