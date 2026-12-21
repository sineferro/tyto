// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/vm/vmtest"
	"github.com/sineferro/tyto/platform"
)

// lineFile names every line of the file once: pins G0 to G7 and H0 to H3 of the board's GPIO device.
var lineFile = map[string]platform.Line{
	"power-out":      {Pin: "gpioG0", Active: "low"},
	"reset-out":      {Pin: "gpioG1", Active: "low"},
	"nmi-out":        {Pin: "gpioG2", Active: "high"},
	"id-button":      {Pin: "gpioG3", Active: "low"},
	"power-good":     {Pin: "gpioG4", Active: "high"},
	"sio-s5":         {Pin: "gpioG5", Active: "low"},
	"standby-good":   {Pin: "gpioG6", Active: "high"},
	"post-complete":  {Pin: "gpioH0", Active: "low"},
	"power-button":   {Pin: "gpioH1", Active: "low"},
	"reset-button":   {Pin: "gpioH2", Active: "low"},
	"nmi-button":     {Pin: "gpioH3", Active: "high"},
	"sio-on-control": {Pin: "gpioH4", Active: "low"},
}

func withLines(keys ...string) *platform.Recipe {
	rec := recipe(time.Hour)
	rec.Lines = map[string]platform.Line{}
	for _, k := range keys {
		rec.Lines[k] = lineFile[k]
	}
	return rec
}

func allLines() *platform.Recipe {
	keys := make([]string, 0, len(lineFile))
	for k := range lineFile {
		keys = append(keys, k)
	}
	return withLines(keys...)
}

// started starts c and returns its process with the commands it was given up to the one that let it run, which is the last.
func (r *rig) started(c *Controller) (*vmtest.Proc, []string) {
	r.t.Helper()
	c.Start()
	f := r.prog.Next()
	f.Await("cont")
	return f, f.Sync()
}

// armed is the controller's goroutine of lines having read the outputs once, after the clock's first tick.
func (r *rig) armed() { r.clk.AwaitArms(r.t, linesEvery, 1) }

// tick moves the clock on by a poll's period, and returns once the poll that follows is done: the next is armed by then.
func (r *rig) tick() {
	r.t.Helper()
	n := r.clk.Armed(linesEvery)
	r.clk.Advance(linesEvery)
	r.clk.AwaitArms(r.t, linesEvery, n+1)
}

func TestLinesAtRest(t *testing.T) {
	t.Run("T-EMUC-020", func(t *testing.T) {
		t.Run("every line is set before the firmware runs, the outputs inactive", func(t *testing.T) {
			r := newRig(t)
			c := r.open(allLines())
			c.Set("power-good", true)
			c.Set("sio-s5", true)
			c.Set("id-button", true) // never shown whatever it is set to
			f, saw := r.started(c)
			if want := len(lineFile) + 2; len(saw) != want || saw[0] != "qmp_capabilities" || saw[len(saw)-1] != "cont" ||
				slices.ContainsFunc(saw[1:len(saw)-1], func(s string) bool { return s != "qom-set" }) {
				t.Fatalf("the firmware was asked %v, want its greeting, %d sets and then cont", saw, len(lineFile))
			}
			for key, want := range map[string]bool{"power-out": true, "reset-out": true, "nmi-out": false, "standby-good": true,
				"power-good": true, "sio-s5": false, "post-complete": true, "power-button": true, "reset-button": true,
				"nmi-button": false, "id-button": true, "sio-on-control": true} {
				if got := f.Pin(lineFile[key].Pin); got != want {
					t.Errorf("line %s reads %t at rest, want %t", key, got, want)
				}
			}
		})
		t.Run("each reset puts them at rest again, the firmware's own and tyto's", func(t *testing.T) {
			r := newRig(t)
			c := r.open(allLines())
			c.Set("power-good", true)
			f, _ := r.started(c)
			r.armed()
			for name, reset := range map[string]func(){"firmware's": f.FirmwareReset, "tyto's": c.Reset} {
				f.SetPin("gpioG0", false) // the firmware holds its power line
				f.Sync()
				reset()
				f.AwaitN("qom-set", len(lineFile))
				f.Sync()
				if !f.Pin("gpioG0") || !f.Pin("gpioG4") || f.Pin("gpioG2") {
					t.Errorf("after the %s reset the power out reads %t, power good %t, NMI out %t, want true, true, false", name,
						f.Pin("gpioG0"), f.Pin("gpioG4"), f.Pin("gpioG2"))
				}
			}
		})
		t.Run("a reset during a rest has every line put at rest again after it", func(t *testing.T) {
			r := newRig(t)
			c := r.open(allLines())
			f, _ := r.started(c)
			r.armed()
			f.ResetAtSet(lineFile["standby-good"].Pin) // the last line a rest sets
			f.Sync()
			f.FirmwareReset()
			f.AwaitN("qom-set", 2*len(lineFile))
			r.tick()
			r.noWord()
			if !f.Pin("gpioG0") || !f.Pin("gpioH1") {
				t.Errorf("after the reset in the rest the power out reads %t and the power button %t, want both released",
					f.Pin("gpioG0"), f.Pin("gpioH1"))
			}
		})
		t.Run("a line the file does not name is never touched", func(t *testing.T) {
			r := newRig(t)
			c := r.open(withLines("power-out", "power-good"))
			c.Set("sio-s5", true)
			c.Press("reset-button", Tap)
			f, saw := r.started(c)
			c.Set("post-complete", true)
			c.Set("power-good", true)
			f.AwaitPin(lineFile["power-good"].Pin, true)
			if len(saw) != 4 || f.Pin("gpioG5") || f.Pin("gpioH0") || f.Pin("gpioH2") {
				t.Errorf("the firmware was asked %v and its unnamed pins read %t %t %t", saw, f.Pin("gpioG5"), f.Pin("gpioH0"),
					f.Pin("gpioH2"))
			}
		})
	})
	t.Run("a pin the emulator refuses is logged once by its line's name, and the run goes on", func(t *testing.T) {
		r := newRig(t)
		r.prog.Configure(r.prog.Path, vmtest.Conf{RefusePin: "gpioG0"})
		c := r.open(withLines("power-out", "reset-out"))
		f, _ := r.started(c)
		r.armed()
		r.tick()
		r.tick()
		f.SetPin("gpioG1", false)
		r.tick()
		if w := r.word(); w.Kind != ResetOut {
			t.Fatalf("told %+v, want the reset line", w.Word)
		}
		if log := r.log.String(); strings.Count(log, "power-out") != 1 || strings.Contains(log, "gpioG0") ||
			strings.Contains(log, "refused\"") {
			t.Errorf("the log %q does not name the refused line once and no more", log)
		}
	})
}

func TestLinesPoll(t *testing.T) {
	t.Run("T-EMUC-029", func(t *testing.T) {
		for _, held := range []bool{false, true} {
			name := "a reading answered after a reset and before the rest is thrown away, the host off"
			if held {
				name = "a reading answered after a reset and before the rest is thrown away, the host on"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				c := r.open(allLines())
				c.Set("power-good", held)
				c.Set("sio-s5", !held)
				f, _ := r.started(c)
				r.armed()
				f.Sync()
				f.Glitch()
				f.Sync()
				r.tick() // the first read is answered after the reset, and reads 0 in the three outputs
				f.AwaitN("qom-set", len(lineFile))
				f.Sync()
				r.tick()
				r.tick()
				r.noWord()
				if !f.Pin("gpioG0") || !f.Pin("gpioG1") {
					t.Error("the lines are not at rest after the reset")
				}
			})
		}
	})
	t.Run("a reading answered before a reset is taken", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withLines("power-out"))
		f, _ := r.started(c)
		r.armed()
		f.SetPin("gpioG0", false)
		r.tick()
		f.FirmwareReset()
		if w := r.word(); w.Kind != PowerOut {
			t.Errorf("told %+v", w.Word)
		}
	})
}

func TestPulses(t *testing.T) {
	t.Run("T-EMUC-023", func(t *testing.T) {
		line := func(r *rig) (*Controller, *vmtest.Proc) {
			c := r.open(allLines())
			f, _ := r.started(c)
			r.armed()
			return c, f
		}
		for _, pulse := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond} {
			t.Run("a pulse of "+pulse.String()+" is one press, which is no hold", func(t *testing.T) {
				r := newRig(t)
				_, f := line(r)
				f.SetPin("gpioG0", false)
				for held := time.Duration(0); held < pulse; held += linesEvery {
					r.tick()
				}
				f.SetPin("gpioG0", true)
				r.tick()
				if w := r.word(); w.Kind != PowerOut || w.Run != 1 {
					t.Fatalf("told %+v, want one press of run 1", w.Word)
				}
				r.clk.Advance(holdLimit)
				r.tick()
				r.noWord()
			})
		}
		t.Run("a press that spans two polls is one", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG0", false)
			r.tick()
			r.tick()
			r.tick()
			if w := r.word(); w.Kind != PowerOut {
				t.Fatalf("told %+v", w.Word)
			}
			r.noWord()
		})
		t.Run("a press that lasts is a press and then a hold, once each", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG0", false)
			r.tick()
			if w := r.word(); w.Kind != PowerOut {
				t.Fatalf("told %+v", w.Word)
			}
			r.clk.AwaitArms(t, holdLimit, 1)
			r.clk.Advance(holdLimit)
			if w := r.word(); w.Kind != PowerOutHeld || w.Run != 1 {
				t.Fatalf("told %+v, want the hold", w.Word)
			}
			r.tick()
			r.tick()
			r.noWord()
			f.SetPin("gpioG0", true)
			r.tick()
			f.SetPin("gpioG0", false)
			r.tick()
			if w := r.word(); w.Kind != PowerOut {
				t.Errorf("a second press is told %+v", w.Word)
			}
		})
		t.Run("a press released before the limit is no hold", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG0", false)
			r.tick()
			r.word()
			r.clk.AwaitArms(t, holdLimit, 1)
			r.clk.Advance(holdLimit - linesEvery)
			f.SetPin("gpioG0", true)
			r.tick()
			r.clk.Advance(holdLimit)
			r.tick()
			r.noWord()
		})
		t.Run("a press that a reset ends is no hold, and the pulse that ended between it and a poll is none", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG0", false)
			r.tick()
			r.word()
			r.clk.AwaitArms(t, holdLimit, 1)
			f.Sync()
			f.FirmwareReset()
			f.AwaitN("qom-set", len(lineFile))
			r.tick()
			r.clk.Advance(2 * holdLimit)
			r.tick()
			r.noWord()
		})
		t.Run("a press told before a reset and made again before the next poll is told again", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG0", false)
			r.tick()
			r.word()
			f.Sync()
			f.FirmwareReset()
			f.AwaitN("qom-set", len(lineFile))
			f.SetPin("gpioG0", false)
			r.tick()
			if w := r.word(); w.Kind != PowerOut {
				t.Errorf("the press after the reset is told %+v", w.Word)
			}
		})
		t.Run("a press released after the last poll before the limit is no hold", func(t *testing.T) {
			r := newRig(t)
			held := make(chan struct{}, 1)
			cfg := r.config(allLines())
			cfg.onHeld = func() { held <- struct{}{} }
			c := r.openWith(cfg)
			f, _ := r.started(c)
			r.armed()
			f.SetPin("gpioG0", false)
			r.tick()
			r.word()
			n := r.clk.Armed(linesEvery)
			r.clk.Advance(holdLimit - linesEvery/2) // the poll due runs then, and the next falls due after the limit
			r.clk.AwaitArms(t, linesEvery, n+1)
			f.SetPin("gpioG0", true)
			r.clk.Advance(linesEvery / 2)
			select {
			case <-held:
			case <-time.After(failsafe):
				t.Fatal("the hold never reached its limit")
			}
			r.tick()
			r.noWord()
		})
		t.Run("the reset line and the NMI line are each told once per assertion", func(t *testing.T) {
			r := newRig(t)
			_, f := line(r)
			f.SetPin("gpioG1", false)
			f.SetPin("gpioG2", true)
			r.tick()
			r.tick()
			got := []Kind{r.word().Kind, r.word().Kind}
			slices.Sort(got)
			if !slices.Equal(got, []Kind{ResetOut, NMIOut}) {
				t.Errorf("told %v, want the reset line and the NMI line", got)
			}
			r.noWord()
			f.SetPin("gpioG1", true)
			f.SetPin("gpioG2", false)
			r.tick()
			f.SetPin("gpioG1", false)
			r.tick()
			if w := r.word(); w.Kind != ResetOut {
				t.Errorf("a second reset is told %+v", w.Word)
			}
		})
	})
}

func TestButtons(t *testing.T) {
	t.Run("T-EMUC-025", func(t *testing.T) {
		t.Run("a press while the firmware does not run is never shown, and the line is at rest when it runs", func(t *testing.T) {
			r := newRig(t)
			c := r.open(allLines())
			c.Press("power-button", Tap)
			c.Press("reset-button", Tap)
			f, _ := r.started(c)
			if !f.Pin("gpioH1") || !f.Pin("gpioH2") {
				t.Error("a button line is asserted at the start for a press made before it")
			}
			r.clk.Advance(Tap)
			c.Set("power-good", true)
			f.AwaitPin("gpioG4", true)
			shownPress := func(s string) bool { return strings.Contains(s, "gpioH") && strings.Contains(s, "false") }
			if saw := f.SyncFull(); slices.ContainsFunc(saw, shownPress) {
				t.Errorf("the firmware was asked %v: a button was asserted", saw)
			}
		})
		t.Run("a press is shown for its time, and a reset ends it", func(t *testing.T) {
			r := newRig(t)
			c := r.open(allLines())
			f, _ := r.started(c)
			r.armed()
			c.Press("power-button", Tap)
			f.AwaitPin("gpioH1", false)
			if on, err := c.LineLevel("power-button"); err != nil || !on {
				t.Errorf("the power button shown reads asserted = %t, %v", on, err)
			}
			c.Press("nmi-button", Held)
			f.AwaitPin("gpioH3", true)
			r.clk.Advance(Tap)
			f.AwaitPin("gpioH1", true)
			if on, err := c.LineLevel("power-button"); err != nil || on {
				t.Errorf("the power button released reads asserted = %t, %v", on, err)
			}
			f.Sync()
			f.FirmwareReset()
			f.AwaitN("qom-set", len(lineFile))
			f.Sync()
			if f.Pin("gpioH3") {
				t.Error("a press across a reset is still shown")
			}
			r.clk.Advance(Held)
			c.Set("power-good", true)
			f.AwaitPin("gpioG4", true)
			if saw := f.Sync(); len(slices.DeleteFunc(slices.Clone(saw), func(s string) bool { return s != "qom-set" })) != 1 {
				t.Errorf("after the reset the firmware was asked %v, want only the input set", saw)
			}
		})
	})
}
