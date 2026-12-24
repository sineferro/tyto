// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

const heldBytes = 16 * kib

// levelled is the lines' file with the power line a level.
func levelled(file string) string {
	return strings.Replace(file, "gpioG0, active: low}", "gpioG0, active: low, mode: level}", 1)
}

// heldRig is linesRig on the machine whose BMC flashes a BIOS of a stated version, with a flash of the host's in its
// emulation file, which edit may change, and the place of that flash.
func heldRig(t *testing.T, edit func(string) string, changes ...machines.Change) (*emuNode, *qemutest.Proc, string) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	const second = "      - {as: flash, index: 2, size: 8KiB}\n"
	file := strings.Replace(emutest.Recipe(hex.EncodeToString(sum[:])), second, second+
		"      - {as: flash, index: 3, size: 16KiB, holds: {component: bios, firmware: fw, format: ffs}}\n", 1) + linesFile
	if edit != nil {
		file = edit(file)
	}
	cfg := levelRig(t, "stepped", append(changes, machines.Write("platforms/stepped/emulation/bmc.yaml", file))...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, f := emuUp(t, cfg, p)
	e.clk.AwaitArms(t, 20*time.Millisecond, 1)
	return e, f, filepath.Join(e.n.bmc.(*emulatedBMC).c.Directory(), "flash2.img")
}

func TestEmulatedHeldFlash(t *testing.T) {
	slot := machine.Slot("bios", "fw", machine.Active)
	press := machine.Power{Computer: "host", Op: machine.Button}
	active := func(e *emuNode) machine.Value {
		v, _ := e.n.Machine().View().Value(slot)
		return v
	}
	// found is the places in the history of what was found and of the presses that the controller made.
	found := func(e *emuNode) (at, presses []int) {
		batches, _, _ := e.n.Machine().Events(0)
		for i, b := range batches {
			if _, ok := b.Cause.Act.(machine.Found); ok {
				at = append(at, i)
			}
			if b.Cause.From.Kind == machine.Controller && b.Cause.Act == press {
				presses = append(presses, i)
			}
		}
		return at, presses
	}
	// pass moves the clock on by d and returns once the lines are being read again, so that no run of steps outruns a
	// command of the emulator's monitor.
	pass := func(t *testing.T, e *emuNode, d time.Duration) {
		t.Helper()
		n := e.clk.Armed(20 * time.Millisecond)
		e.clk.Advance(d)
		e.clk.AwaitArms(t, 20*time.Millisecond, n+1)
	}
	// seconds lets the machine's own delays pass.
	seconds := func(t *testing.T, e *emuNode) {
		t.Helper()
		for range 5 {
			pass(t, e, step)
		}
	}
	// set sets the firmware's power line, and returns once it has been read: the first poll may end one begun before.
	set := func(t *testing.T, e *emuNode, f *qemutest.Proc, level bool) {
		t.Helper()
		f.SetPin(pinPowerOut, level)
		for range 2 {
			pass(t, e, 20*time.Millisecond)
		}
	}
	off := func(t *testing.T, e *emuNode) {
		t.Helper()
		seconds(t, e) // a host that is coming on takes no off until it is on
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
		seconds(t, e)
		until(t, e, "the host off", powerIs(machine.PowerOff))
	}
	// started has the poll read the released level line of a controller that was just powered, and returns once the
	// computer that ran is off for it.
	started := func(t *testing.T, e *emuNode, words *lineLog) {
		t.Helper()
		pass(t, e, 20*time.Millisecond)
		words.await(t, emulated.PowerDropped)
		until(t, e, "the host powering off", powerIs(machine.PoweringOff))
		seconds(t, e)
		until(t, e, "the host off", powerIs(machine.PowerOff))
	}
	// pressed has the firmware assert its power line and release it, and returns once the node has taken the press.
	pressed := func(t *testing.T, e *emuNode, f *qemutest.Proc, words *lineLog) {
		t.Helper()
		before := words.count(emulated.PowerOut)
		set(t, e, f, false)
		words.awaitPast(t, emulated.PowerOut, before)
		set(t, e, f, true)
	}
	write := func(t *testing.T, path, version string) {
		t.Helper()
		b := bytes.Repeat([]byte{0xff}, heldBytes)
		testkit.Must(t, os.WriteFile(path, b, 0o600))
		if version == "" {
			return
		}
		fl, err := os.OpenFile(path, os.O_WRONLY, 0)
		testkit.Must(t, err)
		defer fl.Close()
		testkit.Must(t, ffs.Write(fl, heldBytes, version))
	}
	t.Run("T-EMUC-107", func(t *testing.T) {
		t.Run("another version is the machine's before the press that takes it", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			off(t, e)
			write(t, path, "9.9.9")
			pressed(t, e, f, words)
			if got := active(e); got != (machine.Value{Text: "9.9.9", Validity: machine.Valid}) {
				t.Fatalf("the active BIOS = %+v", got)
			}
			if at, presses := found(e); len(at) != 1 || len(presses) != 1 || at[0] > presses[0] {
				t.Errorf("found at %v, pressed at %v, want the finding first", at, presses)
			}
		})
		t.Run("the version the machine has publishes nothing, and an image that is not valid fails it", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			was := active(e)
			held, err := os.Open(path)
			testkit.Must(t, err)
			defer held.Close()
			if v, err := ffs.Read(held, heldBytes); err != nil || v != was.Text || was.Text == "" {
				t.Fatalf("the flash was built to hold %q, %v, want the machine's %q", v, err, was.Text)
			}
			off(t, e)
			pressed(t, e, f, words)
			if at, presses := found(e); len(at) != 0 || len(presses) != 1 {
				t.Errorf("found at %v, pressed at %v, want a press and no finding", at, presses)
			}
			write(t, path, "")
			off(t, e)
			pressed(t, e, f, words)
			if got := active(e); got != (machine.Value{Text: was.Text, Validity: machine.Failed}) {
				t.Errorf("the active BIOS = %+v, want it failed", got)
			}
		})
		t.Run("nothing is read of a computer that is on", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			off(t, e)
			pressed(t, e, f, words)
			seconds(t, e)
			until(t, e, "the host on", powerIs(machine.PowerOn))
			was := active(e)
			write(t, path, "9.9.9")
			pressed(t, e, f, words)
			if got := active(e); got != was {
				t.Errorf("the active BIOS = %+v after a press of a computer that was on", got)
			}
		})
		t.Run("a flash that is gone keeps the fact, and is logged once", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			was := active(e)
			testkit.Must(t, os.Remove(path))
			for range 2 {
				off(t, e)
				pressed(t, e, f, words)
			}
			if got := active(e); got != was {
				t.Errorf("the active BIOS = %+v, want %+v kept", got, was)
			}
			log := e.n.cfg.Log.(*guardedBuffer).String()
			if n := strings.Count(log, "could not be read at the host's power on"); n != 1 {
				t.Errorf("logged %d times", n)
			}
			if _, presses := found(e); len(presses) != 2 {
				t.Errorf("pressed %d times, want both presses carried out", len(presses))
			}
		})
		t.Run("a flash that is gone again after it was read is logged again", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			for _, version := range []string{"", "2.0", ""} {
				if version == "" {
					testkit.Must(t, os.Remove(path))
				} else {
					write(t, path, version)
				}
				off(t, e)
				pressed(t, e, f, words)
			}
			log := e.n.cfg.Log.(*guardedBuffer).String()
			if n := strings.Count(log, "could not be read at the host's power on"); n != 2 {
				t.Errorf("logged %d times, want once for each time it went", n)
			}
		})
		t.Run("a flash with other bytes and the version it had is told as written", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words, took := logLines(t), countTaken(e)
			was := active(e).Text
			off(t, e)
			fl, err := os.OpenFile(path, os.O_WRONLY, 0)
			testkit.Must(t, err)
			defer fl.Close()
			_, err = fl.WriteAt(make([]byte, 4*kib), 8*kib) // a block that no partition has
			testkit.Must(t, err)
			pressed(t, e, f, words)
			again := machine.Found{Component: "bios", Firmware: "fw", Version: was, Valid: true, Rewritten: true}
			if n := took.of(again); n != 1 {
				t.Errorf("the machine took %+v %d times, want once", again, n)
			}
		})
		t.Run("a press that the machine refuses finds nothing", func(t *testing.T) {
			e, f, path := heldRig(t, nil, unpowerable...)
			words := logLines(t)
			off(t, e)
			e.n.Machine().Do(machine.Command{From: byOperator(),
				Act: machine.Condition{Component: "psu1", Health: machine.HealthCritical}})
			was := active(e)
			write(t, path, "9.9.9")
			pressed(t, e, f, words)
			if at, presses := found(e); len(at) != 0 || len(presses) != 0 || active(e) != was {
				t.Errorf("found at %v, pressed at %v, the active BIOS %+v, want nothing", at, presses, active(e))
			}
		})
		t.Run("the flash of a part of another computer is not read", func(t *testing.T) {
			second := func(file string) string {
				const first = "holds: {component: bios, firmware: fw, format: ffs}}\n"
				return strings.Replace(file, first, first+
					"      - {as: flash, index: 4, size: 16KiB, holds: {component: bmc, firmware: image, format: ffs}}\n", 1)
			}
			e, f, path := heldRig(t, second, elsewhere...)
			words := logLines(t)
			other := filepath.Join(filepath.Dir(path), "flash3.img")
			slot := machine.Slot("bmc", "image", machine.Active)
			was, _ := e.n.Machine().View().Value(slot)
			off(t, e)
			write(t, path, "9.9.9")
			write(t, other, "8.8.8")
			pressed(t, e, f, words)
			if got, _ := e.n.Machine().View().Value(slot); got != was || active(e).Text != "9.9.9" {
				t.Errorf("the other computer's part = %+v (was %+v), the BIOS %+v", got, was, active(e))
			}
		})
		t.Run("a power line that is a level turns the computer on, found first, and off as it falls", func(t *testing.T) {
			e, f, path := heldRig(t, levelled)
			words := logLines(t)
			started(t, e, words)
			write(t, path, "9.9.9")
			set(t, e, f, false)
			words.await(t, emulated.PowerRaised)
			if got := active(e); got.Text != "9.9.9" {
				t.Errorf("the active BIOS = %+v", got)
			}
			on := machine.Power{Computer: "host", Op: machine.On}
			if at, _ := found(e); len(at) != 1 || ordersOf(e, on) != 1 {
				t.Errorf("found at %v, %d orders to power on", at, ordersOf(e, on))
			}
			seconds(t, e) // longer than a press is held before it forces the computer off
			until(t, e, "the host on", powerIs(machine.PowerOn))
			set(t, e, f, true)
			words.awaitPast(t, emulated.PowerDropped, 1)
			seconds(t, e)
			until(t, e, "the host off", powerIs(machine.PowerOff))
			if n := ordersOf(e, machine.Power{Computer: "host", Op: machine.Off}); n != 2 {
				t.Errorf("%d orders to power off, want the start's and the fall's", n)
			}
		})
		// through lets the transition under way end: a computer of no stated power time takes two steps.
		through := func(t *testing.T, e *emuNode) {
			t.Helper()
			for range 2 {
				pass(t, e, step)
			}
		}
		// ended is through, awaiting the order that the end brings; the round trip to the writer has its timer armed.
		ended := func(t *testing.T, e *emuNode, then string) {
			t.Helper()
			through(t, e)
			until(t, e, then, powerIs(then))
			e.n.modelNow().m.Takes(machine.Command{From: byOperator(), Act: press})
		}
		// raised has the level line raised and the computer on its way on.
		raised := func(t *testing.T, e *emuNode, f *qemutest.Proc, words *lineLog) {
			t.Helper()
			started(t, e, words)
			set(t, e, f, false)
			words.await(t, emulated.PowerRaised)
			until(t, e, "the host powering on", powerIs(machine.PoweringOn))
		}
		t.Run("a level line that falls while the computer powers on is followed as the power on ends", func(t *testing.T) {
			e, f, _ := heldRig(t, levelled)
			words := logLines(t)
			raised(t, e, f, words)
			set(t, e, f, true)
			words.awaitPast(t, emulated.PowerDropped, 1)
			ended(t, e, machine.PoweringOff)
			ended(t, e, machine.PowerOff)
		})
		t.Run("a level line raised while the computer powers off is followed at its end, flash read first", func(t *testing.T) {
			e, f, path := heldRig(t, levelled)
			words := logLines(t)
			raised(t, e, f, words)
			ended(t, e, machine.PowerOn)
			set(t, e, f, true)
			words.awaitPast(t, emulated.PowerDropped, 1)
			until(t, e, "the host powering off", powerIs(machine.PoweringOff))
			set(t, e, f, false)
			if w := words.awaitPast(t, emulated.PowerRaised, 1); w.act != nil {
				t.Errorf("the raise ordered %+v while the computer powered off, want nothing until its end", w.act)
			}
			write(t, path, "9.9.9")
			ended(t, e, machine.PoweringOn)
			if got := active(e); got.Text != "9.9.9" {
				t.Errorf("the active BIOS = %+v as the computer powers on", got)
			}
			ended(t, e, machine.PowerOn)
		})
		t.Run("an order owed across a level move is given once the new machine is followed", func(t *testing.T) {
			e, f, _ := heldRig(t, levelled)
			words := logLines(t)
			raised(t, e, f, words)
			set(t, e, f, true)
			words.awaitPast(t, emulated.PowerDropped, 1)
			moved := false
			onCrashPoint(func(_ int, unit string) {
				if unit == "left" && !moved {
					moved = true
					for range 2 {
						e.clk.Advance(step)
					}
				}
			})
			t.Cleanup(func() { onCrashPoint(nil) })
			testkit.Must(t, e.n.level("b2"))
			until(t, e, "the host powering off", powerIs(machine.PoweringOff))
			if n := ordersOf(e, machine.Power{Computer: "host", Op: machine.Off}); n != 1 {
				t.Errorf("%d orders to power off on the new machine, want the one owed", n)
			}
		})
		t.Run("a restore drops the order that the line was owed", func(t *testing.T) {
			e, f, _ := heldRig(t, levelled)
			words := logLines(t)
			raised(t, e, f, words)
			took := countTaken(e) // the line's first reading orders the host off at the start
			snap, err := e.n.snapshot()
			testkit.Must(t, err)
			set(t, e, f, true)
			words.await(t, emulated.PowerDropped)
			testkit.Must(t, e.n.restore(snap))
			through(t, e)
			until(t, e, "the host on", powerIs(machine.PowerOn))
			// Two pushes of the feed's, each after a batch of the test's, so that one began after the power on had ended.
			for _, health := range []string{machine.HealthWarning, machine.HealthCritical} {
				fedAfter(t, e, machine.Condition{Component: "board", Health: health})
			}
			if n := took.of(machine.Power{Computer: "host", Op: machine.Off}); n != 0 {
				t.Errorf("%d orders to power off were taken, want none", n)
			}
		})
		t.Run("a restore takes what the flash holds then as read, until it is written again", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words, took := logLines(t), countTaken(e)
			off(t, e)
			was := active(e)
			snap, err := e.n.snapshot()
			testkit.Must(t, err)
			before, err := os.ReadFile(path)
			testkit.Must(t, err)
			write(t, path, "9.9.9")
			testkit.Must(t, e.n.restore(snap))
			takes := func(want machine.Value) {
				t.Helper()
				pressed(t, e, f, words)
				if got := active(e); got != want {
					t.Errorf("the active BIOS = %+v at the power on, want %+v", got, want)
				}
				off(t, e)
			}
			takes(was)
			takes(was) // and at the next one
			// A read that fails says nothing of the flash, and leaves it as taken.
			testkit.Must(t, os.Rename(path, path+".gone"))
			takes(was)
			testkit.Must(t, os.Rename(path+".gone", path))
			takes(was)
			// What was there before the restore is other bytes than it read, so a write.
			testkit.Must(t, os.WriteFile(path, before, 0o600))
			takes(was)
			again := machine.Found{Component: "bios", Firmware: "fw", Version: was.Text, Valid: true, Rewritten: true}
			if n := took.of(again); n != 1 {
				t.Errorf("the machine took %+v %d times, want once", again, n)
			}
			write(t, path, "8.8.8")
			takes(machine.Value{Text: "8.8.8", Validity: machine.Valid})
			write(t, path, "9.9.9") // the bytes that the restore discarded, written anew
			takes(machine.Value{Text: "9.9.9", Validity: machine.Valid})
		})
		t.Run("a reset of the firmware drops the order that its line was owed", func(t *testing.T) {
			e, f, _ := heldRig(t, levelled)
			words := logLines(t)
			raised(t, e, f, words)
			took := countTaken(e)
			set(t, e, f, true)
			words.awaitPast(t, emulated.PowerDropped, 1)
			adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
			through(t, e)
			until(t, e, "the host on", powerIs(machine.PowerOn))
			// Two pushes of the feed's, each after a batch of the test's, so that one began after the power on had ended.
			for _, health := range []string{machine.HealthWarning, machine.HealthCritical} {
				fedAfter(t, e, machine.Condition{Component: "board", Health: health})
			}
			if n := took.of(machine.Power{Computer: "host", Op: machine.Off}); n != 0 {
				t.Errorf("%d orders to power off were taken, want none", n)
			}
		})
		// running has the computer of a level line on while the line stands released, as a firmware that is up may leave it.
		running := func(t *testing.T, e *emuNode, words *lineLog) {
			t.Helper()
			started(t, e, words)
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.On}})
			seconds(t, e)
			until(t, e, "the host on", powerIs(machine.PowerOn))
		}
		// unordered has the lines of f read and requires that the released power line told and ordered nothing more. The NMI
		// line is read after the power line, so its word is taken after any that the power line told.
		unordered := func(t *testing.T, e *emuNode, f *qemutest.Proc, words *lineLog) {
			t.Helper()
			f.SetPin(pinNMIOut, true)
			for range 2 {
				pass(t, e, 20*time.Millisecond)
			}
			words.await(t, emulated.NMIOut)
			off := machine.Power{Computer: "host", Op: machine.Off}
			if drops, offs := words.count(emulated.PowerDropped), ordersOf(e, off); drops != 1 || offs != 1 {
				t.Errorf("%d drops were told and %d orders to power off given, want only the start's", drops, offs)
			}
			until(t, e, "the host on", powerIs(machine.PowerOn))
		}
		// moving has the machine end, once, the power transition under way between the node's read of the power for an order
		// of a line and the order, as a transition that falls due then does; at is where the transition left the computer.
		moving := func(t *testing.T, e *emuNode, act func()) (at func() string) {
			var once sync.Once
			var left atomic.Value
			left.Store("")
			onPowerRead(func() {
				once.Do(func() {
					act()
					for range 2 {
						e.clk.Advance(step)
					}
					v, _ := e.n.Machine().View().Value(machine.Region("host", machine.PowerRegion))
					left.Store(v.Text)
				})
			})
			t.Cleanup(func() { onPowerRead(nil) })
			return func() string { return left.Load().(string) }
		}
		// foundFirst requires the flash read once, and before the controller's order on.
		foundFirst := func(t *testing.T, e *emuNode, on machine.Act) {
			t.Helper()
			if got := active(e); got.Text != "9.9.9" {
				t.Errorf("the active BIOS = %+v as the computer powers on", got)
			}
			batches, _, _ := e.n.Machine().Events(0)
			at, ordered := -1, -1
			for i, b := range batches {
				if _, ok := b.Cause.Act.(machine.Found); ok && at < 0 {
					at = i
				}
				if b.Cause.From.Kind == machine.Controller && b.Cause.Act == on {
					ordered = i
				}
			}
			if at < 0 || ordered < at {
				t.Errorf("found at %d, ordered at %d, want the finding first", at, ordered)
			}
		}
		t.Run("a press acts on the power the computer has at the press, not the power the node read", func(t *testing.T) {
			e, f, path := heldRig(t, nil)
			words := logLines(t)
			seconds(t, e)
			until(t, e, "the host on", powerIs(machine.PowerOn))
			write(t, path, "9.9.9")
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
			until(t, e, "the host powering off", powerIs(machine.PoweringOff))
			at := moving(t, e, func() {})
			before := words.count(emulated.PowerOut)
			pressed(t, e, f, words)
			if w := words.awaitPast(t, emulated.PowerOut, before); w.act != press {
				t.Errorf("the press ordered %+v", w.act)
			}
			if at() != machine.PowerOff {
				t.Fatalf("the transition left the host %q", at())
			}
			foundFirst(t, e, press)
		})
		t.Run("a level line is followed from the power the computer has at the order, not the one read", func(t *testing.T) {
			e, f, path := heldRig(t, levelled)
			words := logLines(t)
			running(t, e, words)
			write(t, path, "9.9.9")
			at := moving(t, e, func() {
				e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}})
			})
			set(t, e, f, false)
			on := machine.Power{Computer: "host", Op: machine.On}
			if w := words.await(t, emulated.PowerRaised); w.act != on {
				t.Errorf("the raise ordered %+v, want the power on at once", w.act)
			}
			if at() != machine.PowerOff {
				t.Fatalf("the transition left the host %q", at())
			}
			foundFirst(t, e, on)
		})
		t.Run("a level line is followed as it stands only when first read after the controller is powered", func(t *testing.T) {
			t.Run("released, a computer that runs is powered off", func(t *testing.T) {
				e, _, _ := heldRig(t, levelled)
				started(t, e, logLines(t))
			})
			t.Run("asserted, a computer that is off is powered on", func(t *testing.T) {
				e, f := linesRigOf(t, "host", "host", levelled(linesFile))
				words := logLines(t)
				f.SetPin(pinPowerOut, false)
				poll(t, e)
				words.await(t, emulated.PowerRaised)
				until(t, e, "the host powering on", powerIs(machine.PoweringOn))
			})
			t.Run("released after an AC restore, the order is given again", func(t *testing.T) {
				e, _, _ := heldRig(t, levelled)
				words, took := logLines(t), countTaken(e)
				started(t, e, words)
				operated(t, e.n, "ac-loss", feedA)
				n := e.clk.Armed(20 * time.Millisecond)
				operated(t, e.n, "ac-restore", feedA)
				e.run(t)
				e.clk.AwaitArms(t, 20*time.Millisecond, n+1)
				pass(t, e, 20*time.Millisecond)
				words.awaitPast(t, emulated.PowerDropped, 1)
				if got := took.of(machine.Power{Computer: "host", Op: machine.Off}); got != 2 {
					t.Errorf("%d orders to power off were taken, want the start's and the restore's", got)
				}
			})
			t.Run("released after a reset, a computer that runs is left on", func(t *testing.T) {
				e, f, _ := heldRig(t, levelled)
				words := logLines(t)
				running(t, e, words)
				f.Sync()
				adminWant(t, e.n, 204, "POST", "/admin/v1/controller/reset", bmcBody)
				f.AwaitN("qom-set", strings.Count(linesFile, "pin:")) // the lines are at rest again
				unordered(t, e, f, words)
			})
			t.Run("released after a factory default, a computer that runs is left on", func(t *testing.T) {
				e, _, _ := heldRig(t, levelled)
				words := logLines(t)
				running(t, e, words)
				n := e.clk.Armed(20 * time.Millisecond)
				adminWant(t, e.n, 204, "POST", "/admin/v1/controller/factory-default", bmcBody)
				f := e.run(t)
				e.clk.AwaitArms(t, 20*time.Millisecond, n+1)
				unordered(t, e, f, words)
			})
			t.Run("a press line orders nothing of a computer that runs", func(t *testing.T) {
				e, f, _ := heldRig(t, nil)
				words, took := logLines(t), countTaken(e)
				poll(t, e)
				f.SetPin(pinNMIOut, true) // told after whatever the first read told
				poll(t, e)
				words.await(t, emulated.NMIOut)
				off := machine.Power{Computer: "host", Op: machine.Off}
				if n := words.count(emulated.PowerDropped); n != 0 || took.of(off) != 0 {
					t.Errorf("%d drops were told and %d orders to power off taken, want none", n, took.of(off))
				}
			})
		})
	})
}

// unpowerable is the stepped machine with a supply that the host's power-on needs healthy.
var unpowerable = []machines.Change{
	machines.Replace("platforms/stepped/hardware.yaml", "  board: {kind: board, firmware: [fw]}\n",
		"  board: {kind: board, firmware: [fw]}\n  psu1: {kind: psu}\n"),
	machines.Replace("platforms/stepped/hardware.yaml", "  graph: {feed-a: []}\n", "  graph: {feed-a: [psu1]}\n"+
		"  constraints:\n    psu-min: {when: \"has(psu1)\", require: \"count(psu, healthy) >= 1\", for: power-on}\n"),
	machines.Replace("platforms/stepped/hardware.yaml", "statechart:\n",
		"statechart:\n  psu1: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}\n"),
}

// elsewhere is the stepped machine with a second computer, which the BMC's own flash is a part of.
var elsewhere = []machines.Change{
	machines.Replace("platforms/stepped/hardware.yaml", "  host: {}\n", "  host: {}\n  other: {}\n"),
	machines.Replace("platforms/stepped/hardware.yaml", "statechart:\n",
		"statechart:\n  other: {regions: [power], parentEvents: {ac-loss: propagate, ac-restore: propagate}}\n"+
			"  bmc: {parent: other, regions: [firmware-activation], "+
			"parentEvents: {ac-restore: propagate, ac-cycle: propagate}}\n"),
}
