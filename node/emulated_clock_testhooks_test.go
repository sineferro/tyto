// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/gdbport"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
	surf "github.com/sineferro/tyto/view/life"
)

const rtcAt = 0x1e781000

func rtcWords(t time.Time) (uint32, uint32) {
	return uint32(t.Day()<<24 | t.Hour()<<16 | t.Minute()<<8 | t.Second()),
		uint32(t.Year()/100<<16 | t.Year()%100<<8 | int(t.Month()))
}

// written is the writes that set the firmware's clock to t.
func written(t time.Time) []gdbport.Word {
	a, b := rtcWords(t)
	return []gdbport.Word{{At: rtcAt + 16, Value: 2}, {At: rtcAt, Value: a}, {At: rtcAt + 4, Value: b},
		{At: rtcAt + 16, Value: 1}}
}

// clockRig is emuRig with a clock in its recipe, and the debug port the emulator of its node is to have.
func clockRig(t *testing.T) (rig, *qemutest.Program, *emutest.Port) {
	t.Helper()
	const ready = "    ready: {within: 3m}\n"
	cfg, p := emuRig(t, true, machines.Replace(emuFile, ready, ready+"    clock: {rtc: two-counter, at: 0x1e781000}\n"))
	testkit.Must(t, os.MkdirAll(emuDir(cfg, 1), 0o700))
	return cfg, p, emutest.NewPort(t, filepath.Join(emuDir(cfg, 1), "gdb.sock"))
}

func wroteNext(t *testing.T, port *emutest.Port, want time.Time, when string) {
	t.Helper()
	select {
	case got := <-port.Writes:
		if !slices.Equal(got, written(want)) {
			t.Errorf("%s wrote %x, want %x for %v", when, got, written(want), want)
		}
	case <-time.After(failsafe):
		t.Fatalf("%s wrote nothing", when)
	}
}

// firmwareSets has the registers hold by ahead for the next periodic read and its confirmation, and returns once the
// controller has taken the set.
func (e *emuNode) firmwareSets(t *testing.T, f *qemutest.Proc, by time.Duration) {
	t.Helper()
	answer := func(ahead time.Duration) string {
		a, b := rtcWords(e.n.clk.Now().Add(ahead + by))
		return fmt.Sprintf("000000001e781000: 0x%08x 0x%08x\r\n", a, b)
	}
	e.clk.AwaitArms(t, 5*time.Second, 1)
	f.Sync()
	f.Monitor(answer(5 * time.Second))
	confirming, set := make(chan struct{}, 1), make(chan struct{}, 1)
	c := e.n.bmc.(*emulatedBMC).Emulator()
	c.OnConfirm(func() { confirming <- struct{}{} })
	c.OnTimeSet(func() { set <- struct{}{} })
	e.clk.Advance(5 * time.Second)
	f.Await("human-monitor-command")
	select {
	case <-confirming:
	case <-time.After(failsafe):
		t.Fatal("no wait for a confirming read was armed")
	}
	f.Sync()
	f.Monitor(answer(time.Second))
	e.clk.Advance(time.Second)
	f.Await("human-monitor-command")
	select {
	case <-set:
	case <-time.After(failsafe):
		t.Fatal("the firmware's set was not taken")
	}
}

func TestEmulatedClock(t *testing.T) {
	t.Run("the firmware's set is the controller's offset", func(t *testing.T) {
		t.Run("a set by the firmware is the controller's offset, kept through a reset and an AC loss", func(t *testing.T) {
			cfg, p, port := clockRig(t)
			e, f := emuUp(t, cfg, p)
			wroteNext(t, port, epoch, "the start")
			e.answers()
			const by = 30 * 24 * time.Hour
			e.firmwareSets(t, f, by)
			f.FirmwareReset()
			wroteNext(t, port, e.n.clk.Now().Add(by), "a reset")
			operated(t, e.n, "ac-loss", feedA)
			processGone(t, f)
			e.clk.Advance(time.Minute)
			operated(t, e.n, "ac-restore", feedA)
			e.run(t)
			wroteNext(t, port, e.n.clk.Now().Add(by), "the start after AC loss")
		})
	})
	t.Run("the node's date is written", func(t *testing.T) {
		t.Run("the machine clock is what the firmware is given, with the controller's own offset from it", func(t *testing.T) {
			// Only a computer in a virtual machine has a guest that sets its RTC.
			hosts := hostsFaked(t)
			p := qemutest.NewProgram(t)
			img := filepath.Join(t.TempDir(), "image")
			testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
			sum := sha256.Sum256(emutest.Image())
			file := forLevels.ReplaceAllString(emutest.Recipe(hex.EncodeToString(sum[:])), "  - images:")
			cfg := levelRig(t, "host", machines.Write("platforms/host/emulation/bmc.yaml",
				file+"    clock: {rtc: two-counter, at: 0x1e781000}\n"))
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
			cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
			cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
			testkit.Must(t, os.MkdirAll(emuDir(cfg, 1), 0o700))
			port := emutest.NewPort(t, filepath.Join(emuDir(cfg, 1), "gdb.sock"))
			e, f := emuUp(t, cfg, p)
			wroteNext(t, port, epoch, "the start")
			e.n.current().SetTime(e.clk.Now().Add(time.Hour))
			adminWant(t, e.n, 204, "POST", "/admin/v1/machine/button", hostBody)
			guest := hosts.opened()[0]
			var got machine.Result
			for range 600 { // until it runs, which is when the machine takes what its guest says
				if got = guest.tell(aheadBy(1, -48*time.Hour)); got.Outcome == machine.Applied {
					break
				}
				e.clk.Advance(time.Second)
			}
			if got.Outcome != machine.Applied {
				t.Fatalf("the host's guest set its RTC: %+v", got)
			}
			now := e.clk.Now()
			f.FirmwareReset()
			wroteNext(t, port, now.Add(-47*time.Hour).Truncate(time.Second), "a reset")
		})
	})
}

func TestEmulatedHMCClock(t *testing.T) {
	t.Run("the node's HMC date is written", func(t *testing.T) {
		t.Run("the HMC's firmware is given the node's date, and a set by it does not move that", func(t *testing.T) {
			const ready = "    ready: {within: 3m}\n"
			cfg, p := hmcRig(t, false, machines.Replace("platforms/relay/emulation/hmc.yaml", ready,
				ready+"    clock: {rtc: two-counter, at: 0x1e781000}\n"))
			dir := filepath.Join(cfg.EmulateHMC.Directory, "node-1", "hmc")
			testkit.Must(t, os.MkdirAll(dir, 0o700))
			port := emutest.NewPort(t, filepath.Join(dir, "gdb.sock"))
			e, procs := hmcUp(t, cfg, p, 1)
			f := procs["hmc"]
			wroteNext(t, port, epoch, "the start")
			const ahead, by = time.Hour, 30 * 24 * time.Hour
			e.n.current().SetTime(e.clk.Now().Add(ahead))
			// What the firmware holds a month on, for a read that must not be made.
			e.clk.AwaitArms(t, 5*time.Second, 1)
			f.Sync()
			a, b := rtcWords(e.clk.Now().Add(5*time.Second + ahead + by))
			f.Monitor(fmt.Sprintf("000000001e781000: 0x%08x 0x%08x\r\n", a, b))
			confirming := make(chan struct{}, 1)
			e.n.behind.Emulator().OnConfirm(func() { confirming <- struct{}{} })
			armed := e.clk.Armed(5 * time.Second)
			e.clk.Advance(5 * time.Second)
			for {
				n, next := e.clk.Seen(5 * time.Second)
				if n > armed {
					break
				}
				select {
				case <-next:
				case <-confirming:
					t.Fatal("the HMC's clock is taken as a set of the node's")
				case <-time.After(failsafe):
					t.Fatal("the HMC's clock was not looked at")
				}
			}
			f.FirmwareReset()
			wroteNext(t, port, e.clk.Now().Add(ahead), "a reset")
		})
	})
}

func TestEmulatedFlash(t *testing.T) {
	flash := func(cfg rig) string { return filepath.Join(emuDir(cfg, 1), "flash0.img") }
	// scribbled writes over the boot environment and some of the rest, as an update does, and gives what the file then holds.
	scribbled := func(t *testing.T, cfg rig) []byte {
		t.Helper()
		file, err := os.OpenFile(flash(cfg), os.O_WRONLY, 0)
		testkit.Must(t, err)
		defer file.Close()
		for _, at := range []int64{envAt, 24 * kib} {
			_, err = file.WriteAt(bytes.Repeat([]byte{0x5a}, 3*kib), at)
			testkit.Must(t, err)
		}
		got, err := os.ReadFile(flash(cfg))
		testkit.Must(t, err)
		return got
	}
	holds := func(t *testing.T, cfg rig, want []byte, what string) {
		t.Helper()
		got, err := os.ReadFile(flash(cfg))
		testkit.Must(t, err)
		if !bytes.Equal(got, want) {
			t.Error(what)
		}
	}
	t.Run("T-EMUC-044", func(t *testing.T) {
		// What tyto controls: it writes nothing on an AC loss. That the emulator completed its writes is the live steps'.
		cfg, p := emuRig(t, true)
		e, f := emuUp(t, cfg, p)
		want := scribbled(t, cfg)
		operated(t, e.n, "ac-loss", feedA)
		processGone(t, f)
		e.stop()
		holds(t, cfg, want, "the flash after an AC loss is not what the firmware wrote")
	})
	const factory = "/admin/v1/controller/factory-default"
	t.Run("T-EMUC-046", func(t *testing.T) {
		t.Run("a reset to factory builds the image's flash with the node's environment and runs it", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			want, err := os.ReadFile(flash(cfg))
			testkit.Must(t, err)
			scribbled(t, cfg)
			before := e.startedRun()
			adminWant(t, e.n, 204, "POST", factory, bmcBody)
			processGone(t, f)
			e.run(t)
			holds(t, cfg, want, "the flash is not as it was first made")
			if e.startedRun() == before {
				t.Error("the run that followed is not one the node knows")
			}
		})
		t.Run("without AC the flash is built and nothing is started", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			want, err := os.ReadFile(flash(cfg))
			testkit.Must(t, err)
			operated(t, e.n, "ac-loss", feedA)
			processGone(t, f)
			scribbled(t, cfg)
			adminWant(t, e.n, 204, "POST", factory, bmcBody)
			operated(t, e.n, "ac-restore", feedA)
			e.run(t) // the orders are taken one at a time, so the storage is built by now
			holds(t, cfg, want, "the flash is not as it was first made")
		})
		t.Run("storage that cannot be built is a failure of the controller", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, _ := emuUp(t, cfg, p)
			testkit.Must(t, os.Remove(cfg.Emulate.Image))
			adminWant(t, e.n, 204, "POST", factory, bmcBody)
			if f := awaitFailures(t, e.n, 1); f[0].Unit != "bmc" {
				t.Errorf("the failures are %+v", f)
			}
			awaitLog(t, cfg.Log, "could not be built again")
		})
		t.Run("the sockets refuse at once, and the next run's answer is not one after a failure", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, f := emuUp(t, cfg, p)
			e.answers()
			b := e.n.bmc.(*emulatedBMC)
			b.Word(emulated.Word{Kind: emulated.NotReady})
			adminWant(t, e.n, 204, "POST", factory, bmcBody)
			if b.Surface().Status().State != surf.Crashed {
				t.Error("the sockets still suit a firmware that is being reset")
			}
			processGone(t, f)
			b.Word(emulated.Word{Kind: emulated.Ready})
			if strings.Contains(cfg.Log.String(), "answered, after it was logged as not ready") {
				t.Error("the reset to factory left the failure to be answered")
			}
		})
		t.Run("a level move and a snapshot are refused by name", func(t *testing.T) {
			cfg, p := emuRig(t, true)
			e, _ := emuUp(t, cfg, p)
			for _, c := range [][3]string{{"POST", "level", `{"bundle":"b2"}`}, {"GET", "snapshot", ""},
				{"POST", "snapshot/take", `{"name":"a"}`}, {"GET", "snapshot/taken?name=a", ""}} {
				code, got := nodetest.AdminSend(t, e.n, c[0], "/admin/v1/"+c[1], c[2])
				if code != 409 || got != nodetest.Refused("bmc-emulated-simulated") {
					t.Errorf("%s = %d %q", c[1], code, got)
				}
			}
		})
	})
}

// A guard against a later change: nothing of the debug port's or the flash's touches the levels, so this held before them.
func TestEmulatedUpdateChangesNothing(t *testing.T) {
	t.Run("T-EMUC-045", func(t *testing.T) {
		e, _ := forwarding(t)
		e.answers()
		was, bundle := e.n.model.m.View(), e.n.res.Bundle()
		const done = "HTTP/1.1 200 OK\r\n\r\n{\"TaskState\":\"Completed\",\"PercentComplete\":100}"
		if got := echoed(t, e.dial(t), done); got != done {
			t.Fatalf("the relayed exchange is %q", got)
		}
		e.n.selfLevel()
		now := e.n.model.m.View()
		if now.Seq() != was.Seq() || e.n.res.Bundle() != bundle {
			t.Errorf("the machine went from %d to %d, the node from %q to %q", was.Seq(), now.Seq(), bundle, e.n.res.Bundle())
		}
	})
}
