// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/espi/espitest"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/machine"
)

// flashedStart is a node whose host takes its BIOS from the flash at path, and says at each of the host's asks of its BMC which
// BIOS the machine has by then.
type flashedStart struct {
	*emuNode
	path  string
	bus   *espitest.Bus // shows the host's resets and holds each for a while, nil for none
	asked chan machine.Value
}

func (s *flashedStart) active() machine.Value {
	v, _ := s.n.Machine().View().Value(statekey.Slot("bios", "fw", statekey.Active))
	return v
}

func (s *flashedStart) write(t *testing.T, version string) {
	t.Helper()
	f, err := os.OpenFile(s.path, os.O_WRONLY, 0)
	testkit.Must(t, err)
	defer f.Close()
	testkit.Must(t, ffs.Write(f, heldBytes, version))
}

// order has the operator carry out a, and lets what it takes of the machine pass. down says that it takes the host down.
func (s *flashedStart) order(t *testing.T, a machine.Act, down bool) {
	t.Helper()
	step := func() {
		s.clk.Advance(clockStep)
		s.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Tick{}}) // refused, once what fell due is done
	}
	if !down || s.bus == nil {
		s.orders(t, a)
		step()
		step()
		return
	}
	held := s.clk.Armed(busHold)
	s.bus.Clear()
	s.orders(t, a)
	s.clk.AwaitArms(t, busHold, held+1)
	step()
	// The host's request waits two seconds at most for the bus. A bus that is not up by then would take the next act into this
	// one, and hold nothing for it.
	s.bus.Await(t, "the host out of its reset", func() bool { return slices.Contains(s.bus.Edges(), "PLTRST=1") })
	step()
}

// asks requires that the host that starts asks its BMC, with the BIOS of the version the machine's by then.
func (s *flashedStart) asks(t *testing.T, version string) {
	t.Helper()
	select {
	case got := <-s.asked:
		if got != (machine.Value{Text: version, Validity: machine.Valid}) {
			t.Errorf("the host asks its BMC with the BIOS %+v, want %s", got, version)
		}
	case <-time.After(failsafe):
		t.Fatal("the host never asked its BMC")
	}
}

// starts is asks, and returns once the machine took the answer: a reset before that leaves the start waiting for it, and asks no
// more.
func (s *flashedStart) starts(t *testing.T, version string) {
	t.Helper()
	s.asks(t, version)
	machineReaches(t, s.emuNode, "the host in its POST", func(i machine.Instant) bool {
		v, _ := i.Value(statekey.Region("host", statekey.BootProgress))
		return v.Text != statekey.BootNone
	})
}

func TestEmulatedFlashAtEachStart(t *testing.T) {
	t.Parallel()
	watch := func(e *emuNode, path string, bus *espitest.Bus) *flashedStart {
		s := &flashedStart{emuNode: e, path: path, bus: bus, asked: make(chan machine.Value, 8)}
		fw := &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 16), sets: make(chan struct{}, 16)}
		e.n.bmc.(*emulatedBMC).AskWith(func(ctx context.Context, r ipmi.Request, once bool) (ipmi.Answer, error) {
			s.asked <- s.active()
			return fw.ask(ctx, r, once)
		})
		return s
	}
	const flash = "{flash: {size: 16KiB, holds: {component: bios, firmware: fw, format: ffs}}}"
	t.Run("T-EMUC-204", func(t *testing.T) {
		for what, rig := range map[string]func(*testing.T) *flashedStart{
			"the chipset's": func(t *testing.T) *flashedStart {
				b := espitest.NewBus(7)
				e, _ := espiRig(t, "stepped", flash, b)
				return watch(e, filepath.Join(e.n.bmc.(*emulatedBMC).Emulator().Directory(), "chipset.img"), b)
			},
			"a drive of the BMC's": func(t *testing.T) *flashedStart {
				e, _, path := heldRig(t, func(file string) string { return file + "    kcs: 1\n" })
				return watch(e, path, nil)
			},
		} {
			t.Run(what+" is read at each start, whoever caused it", func(t *testing.T) {
				s := rig(t)
				version := s.active().Text
				s.order(t, hostReset, true)
				s.starts(t, version)
				s.write(t, "2.0")
				if got := s.active().Text; got != version {
					t.Errorf("the BIOS is %s with no start since it was written", got)
				}
				s.order(t, hostReset, true)
				s.starts(t, "2.0")
				s.write(t, "3.0")
				s.order(t, machine.Reset{Target: "host", Class: machine.DCCycle}, true)
				s.starts(t, "3.0")
				held := s.clk.Armed(busHold)
				s.order(t, machine.Power{Computer: "host", Op: machine.Off}, false)
				machineReaches(t, s.emuNode, "the host off", powerIs(statekey.PowerOff))
				if s.bus != nil {
					s.clk.AwaitArms(t, busHold, held+1)
					s.clk.Advance(busHold)
				}
				s.write(t, "4.0")
				s.order(t, machine.Power{Computer: "host", Op: machine.On}, false)
				s.starts(t, "4.0")
			})
			t.Run(what+" written before the BMC was taken out is found once one is in", func(t *testing.T) {
				s := rig(t)
				was := s.active().Text
				adminWant(t, s.n, 204, "POST", removeAt, theBMC)
				s.write(t, "2.0")
				s.order(t, hostReset, false)
				s.asks(t, was)
				s.clk.Advance(machine.BIOSWait) // the machine takes no answer of a BMC that is out
				took := countTaken(s.emuNode)
				adminWant(t, s.n, 204, "POST", replaceAt, theBMC)
				s.order(t, hostReset, false)
				s.asks(t, "2.0")
				found := machine.Found{Component: "bios", Firmware: "fw", Version: "2.0", Valid: true, Rewritten: true}
				if n := took.of(found); n != 1 {
					t.Errorf("the machine took %+v %d times, want once", found, n)
				}
				if log := s.n.cfg.Log.(*guardedBuffer).String(); strings.Contains(log, "could not be read") {
					t.Errorf("the log says %q", log)
				}
			})
		}
	})
}
