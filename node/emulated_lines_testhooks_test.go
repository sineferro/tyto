// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

// The pins of the lines the file names: the firmware's three outputs, every input that follows the machine, and the three
// buttons. Pin G6 is named by no line, and is never touched.
const (
	pinPowerOut, pinResetOut, pinNMIOut = "gpioG0", "gpioG1", "gpioG2"
	pinPowerGood, pinS5, pinUnnamed     = "gpioG4", "gpioG5", "gpioG6"
	pinHostReady, pinSIOGood, pinSIOOn  = "gpioG7", "gpioH4", "gpioH5"
	pinPost, pinPowerBtn                = "gpioH0", "gpioH1"
	pinResetBtn, pinNMIBtn              = "gpioH2", "gpioH3"

	linesFile = "    lines:\n" +
		"      power-out: {pin: gpioG0, active: low}\n      reset-out: {pin: gpioG1, active: low}\n" +
		"      nmi-out: {pin: gpioG2, active: high}\n      power-good: {pin: gpioG4, active: high}\n" +
		"      sio-s5: {pin: gpioG5, active: low}\n      host-ready: {pin: gpioG7, active: high}\n" +
		"      sio-power-good: {pin: gpioH4, active: high}\n      sio-on-control: {pin: gpioH5, active: low}\n" +
		"      post-complete: {pin: gpioH0, active: low}\n" +
		"      power-button: {pin: gpioH1, active: low}\n      reset-button: {pin: gpioH2, active: low}\n" +
		"      nmi-button: {pin: gpioH3, active: high}\n"
)

// linesRig is a node of the platform that runs the emulator of its BMC, whose file names the lines above, and the process it
// ran, once the lines are at rest.
func linesRig(t *testing.T, platform, machine string, changes ...machines.Change) (*emuNode, *qemutest.Proc) {
	t.Helper()
	return linesRigWith(t, platform, machine, "", changes...)
}

// linesRigWith is linesRig with more keys at the end of the recipe.
func linesRigWith(t *testing.T, platform, machine, extra string, changes ...machines.Change) (*emuNode, *qemutest.Proc) {
	t.Helper()
	return linesRigOf(t, platform, machine, linesFile+extra, changes...)
}

// linesRigOf is linesRig whose recipe ends with tail, which names the lines.
func linesRigOf(t *testing.T, platform, machine, tail string, changes ...machines.Change) (*emuNode, *qemutest.Proc) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) + tail
	cfg := levelRig(t, machine, append(changes, machines.Write("platforms/"+platform+"/emulation/bmc.yaml", file))...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, f := emuUp(t, cfg, p)
	e.clk.AwaitArms(t, 20*time.Millisecond, 1) // the lines are being read, from the first tick on
	return e, f
}

// until returns once want holds of the machine, which it looks at again at each batch the machine publishes.
func until(t *testing.T, e *emuNode, what string, want func(machine.Instant) bool) {
	t.Helper()
	m := e.n.Machine()
	failed := time.After(failsafe)
	for {
		view := m.View()
		if want(view) {
			return
		}
		_, more, _ := m.Events(view.Seq())
		if m.View().Seq() != view.Seq() {
			continue
		}
		select {
		case <-more:
		case <-failed:
			t.Fatalf("the machine never showed %s", what)
		}
	}
}

func powerIs(state string) func(machine.Instant) bool {
	return func(v machine.Instant) bool {
		x, _ := v.Value(machine.Region("host", machine.PowerRegion))
		return x.Text == state
	}
}

func bootIs(state string) func(machine.Instant) bool {
	return func(v machine.Instant) bool {
		x, _ := v.Value(machine.Region("host", machine.BootProgress))
		return x.Text == state
	}
}

// ordersOf counts what the controller told the machine to do, by the act.
func ordersOf(e *emuNode, act machine.Act) int {
	batches, _, _ := e.n.Machine().Events(0)
	n := 0
	for _, b := range batches {
		if b.Cause.From.Kind == machine.Controller && b.Cause.Act == act {
			n++
		}
	}
	return n
}

// takenLine is a word of a line that the node took, and the act it ordered of the machine for it, nil for none.
type takenLine struct {
	emulated.Word
	act machine.Act
}

// lineLog is the words of lines that the node takes, from its making to the end of the test.
type lineLog struct {
	mu    sync.Mutex
	taken []takenLine
	more  chan struct{} // closed, and made anew, at each word taken
}

func logLines(t *testing.T) *lineLog {
	l := &lineLog{more: make(chan struct{})}
	onLineTaken(func(w emulated.Word, a machine.Act) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.taken = append(l.taken, takenLine{w, a})
		close(l.more)
		l.more = make(chan struct{})
	})
	t.Cleanup(func() { onLineTaken(nil) })
	return l
}

// await is the first word of kind k that the node took, once it has.
func (l *lineLog) await(t *testing.T, k emulated.Kind) takenLine { return l.awaitPast(t, k, 0) }

// awaitPast is the first word of kind k that the node took after the first n of them, once it has.
func (l *lineLog) awaitPast(t *testing.T, k emulated.Kind, n int) takenLine {
	t.Helper()
	failed := time.After(failsafe)
	for {
		l.mu.Lock()
		var of []takenLine
		for _, x := range l.taken {
			if x.Kind == k {
				of = append(of, x)
			}
		}
		more := l.more
		l.mu.Unlock()
		if len(of) > n {
			return of[n]
		}
		select {
		case <-more:
		case <-failed:
			t.Fatalf("the node never took a word of kind %d", k)
		}
	}
}

// count is how many words of kind k the node has taken.
func (l *lineLog) count(k emulated.Kind) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, x := range l.taken {
		if x.Kind == k {
			n++
		}
	}
	return n
}

// tookOf is a hook on the machine that counts the commands of the controller it took by their act, those that changed
// nothing and so published no batch included.
type tookOf struct {
	mu sync.Mutex
	n  map[machine.Act]int
}

func countTaken(e *emuNode) *tookOf {
	h := &tookOf{n: map[machine.Act]int{}}
	e.n.Machine().Hook("lines-test", h)
	return h
}

func (*tookOf) Take(machine.Command, []machine.Change, []machine.Key, time.Time) bool { return true }
func (*tookOf) Shown()                                                                {}

func (h *tookOf) Took(c machine.Command, _ time.Time, _ []machine.Key, _ machine.Instant,
	_ func(machine.Command) machine.Result) {
	if c.From.Kind == machine.Controller && reflect.TypeOf(c.Act).Comparable() { // the BIOS's answer holds a slice
		h.mu.Lock()
		h.n[c.Act]++
		h.mu.Unlock()
	}
}

func (h *tookOf) of(a machine.Act) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n[a]
}

// failedPower is a view of the machine in which the host's power region reads on but is not valid.
type failedPower struct{ machine.Instant }

func (v failedPower) Value(k machine.Key) (machine.Value, bool) {
	if k == machine.Region("host", machine.PowerRegion) {
		return machine.Value{Text: machine.PowerOn, Validity: machine.Failed}, true
	}
	return v.Instant.Value(k)
}

// poll moves the clock on by a poll of the lines, which the controller has armed by the time the node serves.
func poll(t *testing.T, e *emuNode) {
	t.Helper()
	n := e.clk.Armed(20 * time.Millisecond)
	e.clk.Advance(20 * time.Millisecond)
	e.clk.AwaitArms(t, 20*time.Millisecond, n+1)
}

// pressUntilHeld presses the power button and polls the lines until the controller has armed the timer of a press held to
// its limit: a poll that began before the pin was set, or one a nudge brought on, may not have seen the press. It returns once
// the node has taken this press, which words logs: a clock moved on before then would time the hold from a press the machine
// has not had.
func pressUntilHeld(t *testing.T, e *emuNode, f *qemutest.Proc, words *lineLog) {
	t.Helper()
	before := words.count(emulated.PowerOut)
	f.SetPin(pinPowerOut, false)
	for range 50 {
		poll(t, e)
		if e.clk.Armed(4*time.Second) > 0 {
			words.awaitPast(t, emulated.PowerOut, before)
			return
		}
	}
	t.Fatal("the press was never seen")
}

// railsGone is the counted machine with a supply, and a constraint that the host's power-on needs a healthy one.
var railsGone = []machines.Change{
	machines.Replace("platforms/counted/hardware.yaml", "  chassis: {kind: chassis}\n",
		"  chassis: {kind: chassis}\n  psu1: {kind: psu}\n"),
	machines.Replace("platforms/counted/hardware.yaml", "  graph: {feed-a: []}\n", "  graph: {feed-a: [psu1]}\n"+
		"  constraints:\n    psu-min: {when: \"has(psu1)\", require: \"count(psu, healthy) >= 1\", for: power-on}\n"),
	machines.Replace("platforms/counted/hardware.yaml", "hosts:\n",
		"  psu1: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}\nhosts:\n"),
}

// the machine's delays are a second to turn the host on or off and a second for each of two POST states, and two for its OS
// to stop; no step of the clock is more than a second, so that no command of the emulator's monitor times out in one.
const step = time.Second

func TestEmulatedLines(t *testing.T) {
	press := machine.Power{Computer: "host", Op: machine.Button}
	hold := machine.Power{Computer: "host", Op: machine.ButtonHold}
	t.Run("T-EMUC-026", func(t *testing.T) {
		e, f := linesRig(t, "host", "host")
		// host ready and the SIO's power good and on control follow power good; on control is active low
		goodFollows := func(on bool) {
			f.AwaitPin(pinHostReady, on)
			f.AwaitPin(pinSIOGood, on)
			f.AwaitPin(pinSIOOn, !on)
		}
		f.AwaitPin(pinS5, false)
		f.AwaitPin(pinPowerGood, false)
		goodFollows(false)
		f.AwaitPin(pinPost, true)
		adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
		f.AwaitPin(pinS5, true)
		if f.Pin(pinPowerGood) || f.Pin(pinHostReady) {
			t.Error("power good or host ready is asserted while the host powers on")
		}
		e.clk.Advance(step)
		f.AwaitPin(pinPowerGood, true)
		goodFollows(true)
		if !f.Pin(pinPost) {
			t.Error("POST is complete as the host comes on")
		}
		e.clk.Advance(step)
		e.clk.Advance(step)
		f.AwaitPin(pinPost, false)
		adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button-hold", hostBody)
		f.AwaitPin(pinPost, true)
		if !f.Pin(pinPowerGood) {
			t.Error("power good is released while the host powers off")
		}
		e.clk.Advance(step)
		f.AwaitPin(pinPowerGood, false)
		goodFollows(false)
		f.AwaitPin(pinS5, false)
		if f.Pin(pinUnnamed) {
			t.Error("a line the file does not name was set")
		}
	})
	t.Run("the operator's buttons are shown on their lines for their time, and also act on the machine", func(t *testing.T) {
		e, f := linesRig(t, "host", "host")
		for _, c := range []struct {
			act, pin string
			shown    time.Duration
			asserted bool // the level of the pin while the press is shown
		}{
			{"button", pinPowerBtn, emulated.Tap, false},
			{"reset-button", pinResetBtn, emulated.Tap, false},
			{"nmi-button", pinNMIBtn, emulated.Tap, true},
			{"button-hold", pinPowerBtn, emulated.Held, false},
		} {
			adminWant(t, e.n, 204, "POST", "/admin/v1/machine/"+c.act, hostBody)
			f.AwaitPin(c.pin, c.asserted)
			e.clk.Advance(c.shown - time.Millisecond)
			if f.Pin(c.pin) != c.asserted {
				t.Errorf("%s: the line was released before its time", c.act)
			}
			e.clk.Advance(time.Millisecond)
			f.AwaitPin(c.pin, !c.asserted)
		}
	})
	t.Run("T-EMUC-025", func(t *testing.T) {
		e, f := linesRig(t, "host", "host")
		f.Die()
		awaitFailures(t, e.n, 1)
		adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
		adminWant(t, e.n, 204, "POST", "/admin/v1/machine/reset-button", hostBody)
		if !e.n.Machine().Powered("host") {
			t.Fatal("the machine did not act on a press while the controller was down")
		}
		adminWant(t, e.n, 204, "POST", "/admin/v1/machine/ac-cycle", hostBody)
		g := e.run(t)
		for _, pin := range []string{pinPowerBtn, pinResetBtn} {
			if !g.Pin(pin) {
				t.Errorf("the line %s is asserted at the start of the firmware that the press came before", pin)
			}
		}
	})
	t.Run("the node says whether the firmware holds its power line", func(t *testing.T) {
		e, f := linesRig(t, "host", "host")
		if e.n.HoldsPower() {
			t.Error("a line at rest reads as held")
		}
		f.SetPin("gpioG0", false) // active low
		if !e.n.HoldsPower() {
			t.Error("an asserted line does not read as held")
		}
		f.SetPin("gpioG0", true)
		if e.n.HoldsPower() {
			t.Error("a released line reads as held")
		}
		plain, err := levelRig(t, "host").New(t, clock.Real())
		testkit.Must(t, err)
		if plain.HoldsPower() {
			t.Error("a node with no emulated controller holds a line")
		}
		lv, g := linesRigOf(t, "host", "host", levelled(linesFile))
		g.SetPin("gpioG0", false)
		if lv.n.HoldsPower() {
			t.Error("an asserted level line, the computer to be on, reads as held")
		}
	})
	t.Run("the firmware's power line", func(t *testing.T) {
		t.Run("by how it is held", func(t *testing.T) {
			t.Run("a press that starts the computer is never a forced off, however long it is held", func(t *testing.T) {
				e, f := linesRig(t, "host", "host")
				words := logLines(t)
				pressUntilHeld(t, e, f, words)
				until(t, e, "the host powering on", powerIs(machine.PoweringOn))
				for range 5 {
					e.clk.Advance(step)
				}
				until(t, e, "the host on", powerIs(machine.PowerOn))
				if w := words.await(t, emulated.PowerOutHeld); w.act != nil {
					t.Errorf("the hold of the press that started the host ordered %+v", w.act)
				}
				f.SetPin(pinPowerOut, true)
				poll(t, e)
				if ordersOf(e, press) != 1 || ordersOf(e, hold) != 0 {
					t.Errorf("the controller pressed %d times and held %d, want once and never", ordersOf(e, press),
						ordersOf(e, hold))
				}
			})
			t.Run("a press of a computer that runs is a hold past the limit, which turns it off at once", func(t *testing.T) {
				e, f := linesRig(t, "host", "host")
				words := logLines(t)
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				e.clk.Advance(step)
				until(t, e, "the host on", powerIs(machine.PowerOn))
				e.n.Machine().Do(machine.Command{From: byOperator(),
					Act: machine.OS{Computer: "host", Response: machine.OSIgnores}})
				f.AwaitPin(pinPowerGood, true)
				pressUntilHeld(t, e, f, words)
				if powerIs(machine.PowerOn)(e.n.Machine().View()) != true {
					t.Fatal("the press at its start turned the computer off")
				}
				for range 4 {
					e.clk.Advance(step)
				}
				until(t, e, "the host off", powerIs(machine.PoweringOff))
				e.clk.Advance(step)
				until(t, e, "the host off", powerIs(machine.PowerOff))
				if n := ordersOf(e, hold); n != 1 {
					t.Errorf("the controller held the button %d times, want once", n)
				}
			})
			t.Run("a press released before the limit is no forced off", func(t *testing.T) {
				e, f := linesRig(t, "host", "host")
				words := logLines(t)
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				e.clk.Advance(step)
				until(t, e, "the host on", powerIs(machine.PowerOn))
				// the press is to reach a booted host whose OS would not turn it off, so that only a hold could
				e.n.Machine().Do(machine.Command{From: byOperator(),
					Act: machine.OS{Computer: "host", Response: machine.OSIgnores}})
				for range 2 {
					e.clk.Advance(step)
				}
				until(t, e, "the host booted", bootIs("OSRunning"))
				f.AwaitPin(pinPowerGood, true)
				pressUntilHeld(t, e, f, words)
				e.clk.Advance(3 * step)
				f.SetPin(pinPowerOut, true)
				poll(t, e)
				for range 4 {
					e.clk.Advance(step)
				}
				poll(t, e)
				if n := ordersOf(e, hold); n != 0 || !e.n.Machine().Powered("host") {
					t.Errorf("the controller held the button %d times, and the host runs = %t", n, e.n.Machine().Powered("host"))
				}
			})
			t.Run("the reset line is a host reset and the NMI line an NMI, each once", func(t *testing.T) {
				e, f := linesRig(t, "host", "host")
				words, took := logLines(t), countTaken(e)
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				e.clk.Advance(step)
				until(t, e, "the host on", powerIs(machine.PowerOn))
				f.SetPin(pinResetOut, false)
				f.SetPin(pinNMIOut, true)
				for range 3 {
					poll(t, e)
				}
				words.await(t, emulated.NMIOut)
				words.await(t, emulated.ResetOut)
				reset := machine.Reset{Target: "host", Class: machine.HostReset}
				nmi := machine.Power{Computer: "host", Op: machine.NMI}
				if took.of(reset) != 1 || took.of(nmi) != 1 || ordersOf(e, reset) != 1 {
					t.Errorf("the machine took %d resets (%d published) and %d NMIs, want one each", took.of(reset),
						ordersOf(e, reset), took.of(nmi))
				}
			})
			t.Run("a hold of a press made while the computer powers on is ordered of the machine", func(t *testing.T) {
				e, _ := linesRig(t, "host", "host")
				words := logLines(t)
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				until(t, e, "the host powering on", powerIs(machine.PoweringOn))
				b, run := e.n.bmc.(*emulatedBMC), e.startedRun()
				b.word(emulated.Word{Kind: emulated.PowerOut, Run: run})
				b.word(emulated.Word{Kind: emulated.PowerOutHeld, Run: run})
				hold := machine.Power{Computer: "host", Op: machine.ButtonHold}
				if w := words.await(t, emulated.PowerOutHeld); w.act != hold {
					t.Errorf("the hold ordered %+v, want the button held", w.act)
				}
			})
		})
		t.Run("a word of a run that is not the node's orders nothing", func(t *testing.T) {
			for name, c := range map[string]struct {
				stop bool   // AC goes before the word is taken, which stops the run
				next uint64 // the word's run, past the one the node started
			}{
				"a run the node did not start":        {next: 1},
				"the run the node stopped as AC went": {stop: true},
			} {
				t.Run(name, func(t *testing.T) {
					e, _ := linesRig(t, "host", "host")
					words := logLines(t)
					b, run := e.n.bmc.(*emulatedBMC), e.startedRun()
					if c.stop {
						operated(t, e.n, "ac-loss", feedA)
					}
					b.word(emulated.Word{Kind: emulated.NMIOut, Run: run + c.next})
					b.word(emulated.Word{Kind: emulated.Ready, Run: run + c.next})
					if w := words.await(t, emulated.NMIOut); w.act != nil {
						t.Errorf("the word ordered %+v", w.act)
					}
					if c.stop && b.sf.Status().State == surf.Up {
						t.Error("the stopped run's answer set the node's sockets up")
					}
				})
			}
		})
		t.Run("an input of a power that is not valid reads released", func(t *testing.T) {
			e, f := linesRig(t, "host", "host")
			adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
			for range 3 {
				e.clk.Advance(step)
			}
			f.AwaitPin(pinPowerGood, true)
			f.AwaitPin(pinPost, false)
			b, mo := e.n.bmc.(*emulatedBMC), e.n.modelNow()
			b.stopFeed() // so that no push of the machine's own view comes after the one below
			b.fed.Wait()
			b.pushLines(mo, failedPower{mo.m.View()})
			f.AwaitPin(pinPowerGood, false)
			f.AwaitPin(pinPost, true)
		})
		t.Run("T-EMUC-028", func(t *testing.T) {
			t.Run("rails that never come are served as the machine has them, and no order is repeated", func(t *testing.T) {
				e, f := linesRig(t, "counted", "counted", railsGone...)
				words := logLines(t)
				e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
				for range 5 {
					e.clk.Advance(step)
				}
				f.AwaitPin(pinS5, false)
				e.n.Machine().Do(machine.Command{From: byOperator(),
					Act: machine.Condition{Component: "psu1", Health: machine.HealthCritical}})
				pressUntilHeld(t, e, f, words)
				for range 6 {
					e.clk.Advance(step)
				}
				poll(t, e)
				if f.Pin(pinS5) || f.Pin(pinPowerGood) || !f.Pin(pinPost) {
					t.Error("the lines do not show a host that is off")
				}
				if e.n.Machine().Powered("host") || ordersOf(e, hold) != 0 {
					t.Error("the host went on, or was held, though a rail would not come")
				}
			})
			t.Run("a power good lost under a running host is served as it is", func(t *testing.T) {
				e, f := linesRig(t, "host", "host")
				adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
				e.clk.Advance(step)
				f.AwaitPin(pinPowerGood, true)
				e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
				e.clk.Advance(step)
				f.AwaitPin(pinPowerGood, false)
				f.AwaitPin(pinS5, false)
				if n := ordersOf(e, press) + ordersOf(e, hold); n != 0 {
					t.Errorf("the controller gave %d orders for a power good it only watched", n)
				}
			})
		})
	})
}

func TestFrontPanelActs(t *testing.T) {
	cfg := levelRig(t, "host")
	cfg.RedfishAddr = testkit.Loopback()
	clk := emutest.NewSpy(epoch)
	n, err := cfg.New(t, clk)
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	m := n.Machine()
	bmc := machine.Source{Kind: machine.Controller, ID: "bmc"}
	reset := machine.Reset{Target: "host", Class: machine.HostReset}
	t.Run("the reset button is never refused: where a controller's reset would be, nothing happens", func(t *testing.T) {
		adminWant(t, n, 204, "POST", "/admin/v1/machine/button", hostBody)
		seq := m.View().Seq()
		if got := m.Do(machine.Command{From: bmc, Act: reset}); got.Outcome != machine.Refused {
			t.Fatalf("a controller's reset in a power change = %+v, want it refused", got)
		}
		adminWant(t, n, 204, "POST", "/admin/v1/machine/reset-button", hostBody)
		adminWant(t, n, 204, "POST", "/admin/v1/machine/nmi-button", hostBody)
		if m.View().Seq() != seq {
			t.Error("a front panel button changed a host in the middle of a power change")
		}
		clk.Advance(step)
		clk.Advance(step)
	})
	t.Run("the reset button resets a host that runs, and the NMI button reaches it", func(t *testing.T) {
		seq := m.View().Seq()
		adminWant(t, n, 204, "POST", "/admin/v1/machine/reset-button", hostBody)
		batches, _, _ := m.Events(seq)
		if !slices.ContainsFunc(batches, func(b machine.Batch) bool { return b.Cause.Act == reset }) {
			t.Errorf("no reset of the host followed the reset button: %+v", batches)
		}
		adminWant(t, n, 204, "POST", "/admin/v1/machine/nmi-button", hostBody)
	})
	t.Run("a computer that is not there is invalid", func(t *testing.T) {
		adminWant(t, n, 400, "POST", "/admin/v1/machine/reset-button", `{"computer":"nosuch"}`)
		adminWant(t, n, 400, "POST", "/admin/v1/machine/nmi-button", `{"computer":"nosuch"}`)
	})
}
