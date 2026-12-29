// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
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

// inOrder is a recipe that names the lines keys in that order, each with its delay in delays.
func inOrder(delays map[string]platform.LineDelay, keys ...string) *platform.Recipe {
	rec := withLines(keys...)
	rec.LineOrder = keys
	for k, d := range delays {
		l := rec.Lines[k]
		l.Delay = d
		rec.Lines[k] = l
	}
	return rec
}

// setPins is the pins the fake was set, in order, since the last Sync.
func setPins(f *qemutest.Proc) []string {
	var pins []string
	for _, s := range f.SyncFull() {
		name, args, _ := strings.Cut(s, " ")
		var a struct{ Property string }
		if name == "qom-set" && json.Unmarshal([]byte(args), &a) == nil {
			pins = append(pins, a.Property)
		}
	}
	return pins
}

// started starts c and returns its process with the commands it was given up to the one that let it run, which is the last.
func (r *rig) started(c *Controller) (*qemutest.Proc, []string) {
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
			c.Set(map[string]bool{"power-good": true, "sio-s5": true, "id-button": true}) // the ID button is never shown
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
			c.Set(map[string]bool{"power-good": true})
			f, _ := r.started(c)
			r.armed()
			for name, reset := range map[string]func(){"firmware's": f.FirmwareReset, "tyto's": func() { c.Reset() }} {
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
			c.Set(map[string]bool{"sio-s5": true})
			c.Press("reset-button", Tap)
			f, saw := r.started(c)
			c.Set(map[string]bool{"post-complete": true, "power-good": true})
			f.AwaitPin(lineFile["power-good"].Pin, true)
			if len(saw) != 4 || f.Pin("gpioG5") || f.Pin("gpioH0") || f.Pin("gpioH2") {
				t.Errorf("the firmware was asked %v and its unnamed pins read %t %t %t", saw, f.Pin("gpioG5"), f.Pin("gpioH0"),
					f.Pin("gpioH2"))
			}
		})
	})
	t.Run("a pin the emulator refuses is logged once by its line's name, and the run goes on", func(t *testing.T) {
		r := newRig(t)
		r.prog.Configure(r.prog.Path, qemutest.Conf{RefusePin: "gpioG0"})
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
				c.Set(map[string]bool{"power-good": held, "sio-s5": !held})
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
		line := func(r *rig) (*Controller, *qemutest.Proc) {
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
		t.Run("a power line that is a level is told as it rises and as it falls, and no hold", func(t *testing.T) {
			r := newRig(t)
			rec := withLines("power-out")
			l := rec.Lines["power-out"]
			l.Mode = platform.LineLevel
			rec.Lines["power-out"] = l
			c := r.open(rec)
			f, _ := r.started(c)
			r.armed()
			r.tick()
			if w := r.word(); w.Kind != PowerDropped || w.Run != 1 {
				t.Fatalf("told %+v at the first read, want the level dropped", w.Word)
			}
			f.SetPin("gpioG0", false)
			r.tick()
			if w := r.word(); w.Kind != PowerRaised || w.Run != 1 {
				t.Fatalf("told %+v, want the level raised", w.Word)
			}
			r.tick()
			if n := r.clk.Armed(holdLimit); n != 0 {
				t.Errorf("%d holds are timed of a level", n)
			}
			r.clk.Advance(2 * holdLimit)
			r.tick()
			r.noWord()
			f.SetPin("gpioG0", true)
			r.tick()
			if w := r.word(); w.Kind != PowerDropped || w.Run != 1 {
				t.Fatalf("told %+v, want the level dropped", w.Word)
			}
			r.tick()
			r.noWord()
			f.Sync()
			f.FirmwareReset()
			f.AwaitN("qom-set", 1)
			f.Sync()
			r.tick()
			r.noWord()
			f.SetPin("gpioG0", false)
			r.tick()
			if w := r.word(); w.Kind != PowerRaised {
				t.Fatalf("told %+v after a reset, want only the move", w.Word)
			}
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
	t.Run("a press while the controller is down", func(t *testing.T) {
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
			c.Set(map[string]bool{"power-good": true})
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
			c.Set(map[string]bool{"power-good": true})
			f.Await("qom-set") // the fake holds the level before it records the set
			if !f.Pin("gpioG4") {
				t.Error("after the reset the input set was not held")
			}
			if saw := f.Sync(); len(slices.DeleteFunc(slices.Clone(saw), func(s string) bool { return s != "qom-set" })) != 1 {
				t.Errorf("after the reset the firmware was asked %v, want only the input set", saw)
			}
		})
	})
}

func TestLineChanges(t *testing.T) {
	const d = 50 * time.Millisecond // apart from the poll's period, whose timers the rig counts
	all := func(on bool, keys ...string) map[string]bool {
		m := map[string]bool{}
		for _, k := range keys {
			m[k] = on
		}
		return m
	}
	t.Run("the lines of one change are set one at a time in the file's order, not by their names", func(t *testing.T) {
		order := []string{"sio-s5", "power-good", "sio-on-control", "post-complete"}
		r := newRig(t)
		c := r.open(inOrder(nil, order...))
		f, _ := r.started(c)
		r.armed()
		f.Sync()
		c.Set(all(true, order...))
		f.AwaitN("qom-set", len(order))
		want := []string{"gpioG5", "gpioG4", "gpioH4", "gpioH0"}
		if got := setPins(f); !slices.Equal(got, want) {
			t.Errorf("the pins were set in the order %v, want %v", got, want)
		}
	})
	t.Run("a line waits its edge's delay on the clock, the lines after it too, and not the other edge's", func(t *testing.T) {
		keys := []string{"power-good", "sio-on-control", "post-complete"}
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d, Deassert: 2 * d}}, keys...))
		f, _ := r.started(c)
		r.armed()
		c.Set(all(true, keys...))
		f.AwaitPin("gpioG4", true)
		r.clk.AwaitArms(t, d, 1)
		r.clk.Advance(d - time.Millisecond)
		if !f.Pin("gpioH4") || !f.Pin("gpioH0") {
			t.Fatal("a line was set before the delay of the line it follows had run")
		}
		r.clk.Advance(time.Millisecond)
		f.AwaitPin("gpioH4", false)
		f.AwaitPin("gpioH0", false)
		c.Set(all(false, keys...))
		f.AwaitPin("gpioG4", false)
		r.clk.AwaitArms(t, 2*d, 1)
		r.clk.Advance(2*d - time.Millisecond)
		if f.Pin("gpioH4") || f.Pin("gpioH0") {
			t.Fatal("a line was released before the release delay of the line it follows had run")
		}
		r.clk.Advance(time.Millisecond)
		f.AwaitPin("gpioH4", true)
		f.AwaitPin("gpioH0", true)
		if n := r.clk.Armed(d); n != 1 {
			t.Errorf("%d delays of the assertion were started, want one", n)
		}
	})
	t.Run("a line changing alone waits its delay, a change waits with it, and a line gone back is not set", func(t *testing.T) {
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d}}, "power-good", "sio-on-control"))
		f, _ := r.started(c)
		r.armed()
		c.Set(map[string]bool{"sio-on-control": true})
		r.clk.AwaitArms(t, d, 1)
		c.Set(map[string]bool{"sio-on-control": false})
		c.Set(map[string]bool{"power-good": true})
		f.Sync()
		r.clk.Advance(d)
		f.Await("qom-set")
		r.tick()
		if got := setPins(f); !slices.Equal(got, []string{"gpioG4"}) {
			t.Errorf("the pins %v were set, want power good's alone", got)
		}
		c.Set(map[string]bool{"sio-on-control": true})
		r.clk.AwaitArms(t, d, 2)
		r.clk.Advance(d)
		f.AwaitPin("gpioH4", false)
	})
	t.Run("a line set as a delay ends has the delayed line wait its delay again from it", func(t *testing.T) {
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d}}, "power-good", "sio-on-control"))
		f, _ := r.started(c)
		r.armed()
		c.Set(map[string]bool{"sio-on-control": true})
		r.clk.AwaitArms(t, d, 1)
		c.Set(map[string]bool{"power-good": true})
		r.clk.Advance(d)
		f.AwaitPin("gpioG4", true)
		r.clk.AwaitArms(t, d, 2)
		r.clk.Advance(d - time.Millisecond)
		if !f.Pin("gpioH4") {
			t.Fatal("the delayed line was set before its delay had run from the line set before it")
		}
		r.clk.Advance(time.Millisecond)
		f.AwaitPin("gpioH4", false)
	})
	t.Run("a reset of the firmware ends a delay's wait", func(t *testing.T) {
		keys := []string{"power-good", "sio-on-control"}
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d}}, keys...))
		f, _ := r.started(c)
		r.armed()
		c.Set(map[string]bool{"sio-on-control": true})
		r.clk.AwaitArms(t, d, 1)
		f.Sync()
		f.FirmwareReset()
		f.AwaitN("qom-set", len(keys))
		c.Set(map[string]bool{"power-good": true})
		f.AwaitPin("gpioG4", true)
	})
	t.Run("a press of a button is shown while a delay runs", func(t *testing.T) {
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d}}, "sio-on-control", "power-button"))
		f, _ := r.started(c)
		r.armed()
		c.Set(map[string]bool{"sio-on-control": true})
		r.clk.AwaitArms(t, d, 1)
		c.Press("power-button", Tap)
		f.AwaitPin("gpioH1", false)
		if !f.Pin("gpioH4") {
			t.Error("the delayed line was set with the press")
		}
	})
	t.Run("a line is set only once the set of the line before it is answered", func(t *testing.T) {
		r := newRig(t)
		c := r.open(inOrder(map[string]platform.LineDelay{"sio-on-control": {Assert: d}}, "power-good", "sio-on-control"))
		f, _ := r.started(c)
		r.armed()
		f.HoldSet("gpioG4")
		c.Set(all(true, "power-good", "sio-on-control"))
		f.Await("qom-set")
		if n := r.clk.Armed(d); n != 0 {
			t.Fatal("the next line's delay started before the set before it was answered")
		}
		f.Release()
		r.clk.AwaitArms(t, d, 1)
		r.clk.Advance(d)
		f.AwaitPin("gpioH4", false)
	})
}
