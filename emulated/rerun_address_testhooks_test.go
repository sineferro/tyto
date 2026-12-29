// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

const macNext = "02:00:00:aa:bb:01"

// moving is a controller whose port has the address macOne until next is set.
func moving(t *testing.T) (r *rig, c *Controller, next *atomic.Bool) {
	r, next = newRig(t), &atomic.Bool{}
	cfg := r.config(recipe(time.Minute))
	cfg.MACs = func() map[string][6]byte {
		mac := macOne
		if next.Load() {
			mac[5] = 1
		}
		return map[string][6]byte{"eth0": mac}
	}
	return r, r.openWith(cfg), next
}

func cardOf(f *qemutest.Proc) string {
	for _, a := range f.Args {
		if _, mac, is := strings.Cut(a, "macaddr="); is {
			return mac
		}
	}
	return ""
}

// A Reset that said that it ends the process does, though the address is given back before that is carried out.
func TestResetDoesAsItSaid(t *testing.T) {
	r, once := newRig(t), &atomic.Bool{}
	cfg := r.config(recipe(time.Minute))
	cfg.MACs = func() map[string][6]byte {
		mac := macOne
		if once.Swap(false) {
			mac[5] = 1
		}
		return map[string][6]byte{"eth0": mac}
	}
	c := r.openWith(cfg)
	f := r.running(c)
	if c.Reset() {
		t.Error("a reset with no address waiting says that it ends the process")
	}
	f.Await("system_reset")
	once.Store(true)
	if !c.Reset() {
		t.Error("one with an address waiting does not")
	}
	f.Await("stop")
	r.prog.Next().Await("cont")
}

// A process that is ended for another is told of before what that one tells, and one that goes on through a reset is not.
func TestStartedOverWord(t *testing.T) {
	for name, resets := range map[string]func(*Controller, *qemutest.Proc){
		"the operator's reset":     func(c *Controller, _ *qemutest.Proc) { c.Reset() },
		"the firmware's own reset": func(_ *Controller, f *qemutest.Proc) { f.FirmwareReset() },
	} {
		t.Run(name, func(t *testing.T) {
			r, next := newRig(t), &atomic.Bool{}
			words, resetSeen := make(chan Word, 8), make(chan struct{}, 8)
			cfg := r.config(recipe(time.Minute))
			cfg.MACs = func() map[string][6]byte {
				mac := macOne
				if next.Load() {
					mac[5] = 1
				}
				return map[string][6]byte{"eth0": mac}
			}
			cfg.onReset = func() { resetSeen <- struct{}{} }
			cfg.Tell = func(w Word) {
				if w.Kind != Restarted {
					words <- w
				}
			}
			c := r.openWith(cfg)
			f := r.running(c)
			resets(c, f)
			<-resetSeen
			polls := r.clk.Armed(pollEvery)
			next.Store(true)
			resets(c, f)
			again := r.prog.Next()
			again.Await("cont")
			r.svc.status.Store(200)
			for _, want := range []Kind{StartedOver, Ready} {
				if want == Ready {
					r.clk.AwaitArms(t, pollEvery, polls+1)
					r.clk.Advance(pollEvery)
				}
				select {
				case got := <-words:
					if got.Kind != want || got.Run != 1 {
						t.Errorf("told %+v, want the word %d of run 1", got, want)
					}
				case <-time.After(failsafe):
					t.Fatalf("the word %d was never told", want)
				}
			}
		})
	}
}

// A port's new address reaches the firmware at its next start, by its network card and its boot environment, in which the
// firmware's own variables stay, and one of the file's that it set itself does not.
func TestNewAddressAtNextStart(t *testing.T) {
	for name, starts := range map[string]func(*Controller, *qemutest.Proc){
		"the operator's reset":     func(c *Controller, _ *qemutest.Proc) { c.Reset() },
		"the firmware's own reset": func(_ *Controller, f *qemutest.Proc) { f.FirmwareReset() },
		"power taken and returned": func(c *Controller, _ *qemutest.Proc) { c.Stop(); c.Start() },
	} {
		for holds, mac := range map[string]string{"the old one": macText, "one that its user set": "02:00:00:00:00:77"} {
			t.Run(name+", where the flash holds "+holds, func(t *testing.T) {
				r, c, next := moving(t)
				f := r.running(c)
				if got := cardOf(f); got != macText || len(c.Waiting()) != 0 {
					t.Fatalf("the card starts with %q, and %q wait", got, c.Waiting())
				}
				r.overwrite(16*kib, rawEnv(4*kib, "bootcmd=run x", "ethaddr="+mac, "fw=its own"))
				next.Store(true)
				if got := c.Waiting(); !slices.Equal(got, []string{"eth0"}) {
					t.Errorf("%q wait for the next start", got)
				}
				starts(c, f)
				again := r.prog.Next()
				again.Await("cont")
				if got := cardOf(again); got != macNext || len(c.Waiting()) != 0 {
					t.Errorf("the card has %q, and %q wait", got, c.Waiting())
				}
				if !bytes.Equal(r.envRegion(), rawEnv(4*kib, "bootcmd=run x", "ethaddr="+macNext, "fw=its own")) {
					t.Error("the boot environment is not the firmware's with the new address")
				}
				if name != "power taken and returned" {
					if saw := f.Sync(); !slices.Contains(saw, "stop") || slices.Contains(saw, "system_reset") {
						t.Errorf("the process was ended after %q, want it stopped first and not reset", saw)
					}
				}
				r.noWord()
			})
		}
	}
	t.Run("a reset to factory", func(t *testing.T) {
		r, c, next := moving(t)
		r.running(c)
		next.Store(true)
		c.Factory()
		again := r.prog.Next()
		again.Await("cont")
		if got := cardOf(again); got != macNext ||
			!bytes.Equal(r.envRegion(), rawEnv(4*kib, "bootcmd=run x", "ethaddr="+macNext)) {
			t.Errorf("the card has %q, or the boot environment is not that of the file with it", got)
		}
	})
	t.Run("a start over for an address leaves the one for a wiped environment", func(t *testing.T) {
		r, c, next := moving(t)
		f := r.running(c)
		next.Store(true)
		f.FirmwareReset()
		again := r.prog.Next()
		again.Await("cont")
		r.overwrite(16*kib, erased)
		again.FirmwareReset()
		last := r.prog.Next()
		last.Await("cont")
		if !bytes.Equal(r.envRegion(), rawEnv(4*kib, "bootcmd=run x", "ethaddr="+macNext)) {
			t.Error("the environment was not written again")
		}
	})
}

// A new address ends nothing by itself, and with none a reset is that of the process, which leaves the storage alone.
func TestNoNewAddress(t *testing.T) {
	r, c, next := moving(t)
	f := r.running(c)
	r.overwrite(16*kib, rawEnv(4*kib, added...))
	next.Store(true)
	f.Sync()
	next.Store(false)
	c.Reset()
	f.Await("system_reset")
	f.Sync()
	if !f.Alive() || len(r.prog.Procs) > 0 {
		t.Error("the process was ended or another started")
	}
	r.quiet(c)
	if !bytes.Equal(r.envRegion(), rawEnv(4*kib, added...)) {
		t.Error("the boot environment was written")
	}
}

// A variable of the file's that a user set inside of the firmware is the board's again at the next start, reset or reboot, with
// no new address too: the environment is then written again, as after any loss of the file's variables.
func TestUsersAddressIsWrittenOver(t *testing.T) {
	for name, starts := range map[string]func(*Controller, *qemutest.Proc){
		"the operator's reset":     func(c *Controller, f *qemutest.Proc) { c.Reset(); f.Await("system_reset") },
		"the firmware's own reset": func(_ *Controller, f *qemutest.Proc) { f.FirmwareReset() },
		"power taken and returned": func(c *Controller, _ *qemutest.Proc) { c.Stop(); c.Start() },
	} {
		t.Run(name, func(t *testing.T) {
			r, c, _ := moving(t)
			f := r.running(c)
			r.overwrite(16*kib, rawEnv(4*kib, "bootcmd=run x", "ethaddr=02:00:00:00:00:77", "fw=its own"))
			if got := c.Waiting(); len(got) != 0 {
				t.Errorf("%q wait", got)
			}
			starts(c, f)
			r.prog.Next().Await("cont")
			if !bytes.Equal(r.envRegion(), rawEnv(4*kib, added...)) {
				t.Error("the boot environment is not the firmware's with the file's address")
			}
		})
	}
}

// A board without a boot environment and a clock has a new address too, by its network card.
func TestNewAddressWithoutEnvironment(t *testing.T) {
	r, rec, next := newRig(t), recipe(time.Minute), &atomic.Bool{}
	rec.Environment = nil
	cfg := r.config(rec)
	cfg.MACs = func() map[string][6]byte {
		mac := macOne
		if next.Load() {
			mac[5] = 1
		}
		return map[string][6]byte{"eth0": mac}
	}
	f := r.running(r.openWith(cfg))
	next.Store(true)
	f.FirmwareReset()
	again := r.prog.Next()
	again.Await("cont")
	if got := cardOf(again); got != macNext {
		t.Errorf("the card has %q", got)
	}
}

// The service is told as ready again after a start over for an address, as part of the same start.
func TestReadyAfterNewAddress(t *testing.T) {
	r, c, next := moving(t)
	run := c.Start()
	r.prog.Next().Await("cont")
	r.clk.AwaitArms(t, pollEvery, 1)
	next.Store(true)
	c.Reset()
	r.prog.Next().Await("cont")
	r.clk.AwaitArms(t, pollEvery, 2)
	r.svc.status.Store(200)
	r.clk.Advance(pollEvery)
	if w := r.word(); w.Kind != Ready || w.Run != run {
		t.Errorf("told %+v, want the run %d ready", w.Word, run)
	}
}
