// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/espi/espitest"
	"github.com/sineferro/tyto/emulated/ffs"
	"github.com/sineferro/tyto/machine"
)

// flashedStart is a node whose host takes its BIOS from the flash at path, and says at each of the host's asks of its BMC which
// BIOS the machine has by then.
type flashedStart struct {
	*emuNode
	path  string
	bus   bool // the host's resets are shown on an eSPI bus, which holds each for a while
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
	held := s.clk.Armed(busHold)
	s.orders(t, a)
	if down && s.bus {
		s.clk.AwaitArms(t, busHold, held+1)
	}
	for range 2 {
		s.clk.Advance(clockStep)
		s.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Tick{}}) // refused, once what fell due is done
	}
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

func TestEmulatedFlashAtEachStart(t *testing.T) {
	watch := func(e *emuNode, path string, bus bool) *flashedStart {
		s := &flashedStart{emuNode: e, path: path, bus: bus, asked: make(chan machine.Value, 8)}
		fw := &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 16), sets: make(chan struct{}, 16)}
		e.n.bmc.(*emulatedBMC).AskWith(func(ctx context.Context, r emulated.Request) (emulated.Reply, error) {
			s.asked <- s.active()
			return fw.ask(ctx, r)
		})
		return s
	}
	const flash = "{flash: {size: 16KiB, holds: {component: bios, firmware: fw, format: ffs}}}"
	t.Run("T-EMUC-204", func(t *testing.T) {
		for what, rig := range map[string]func(*testing.T) *flashedStart{
			"the chipset's": func(t *testing.T) *flashedStart {
				e, _ := espiRig(t, "stepped", flash, espitest.NewBus(7))
				return watch(e, filepath.Join(e.n.bmc.(*emulatedBMC).Emulator().Directory(), "chipset.img"), true)
			},
			"a drive of the BMC's": func(t *testing.T) *flashedStart {
				e, _, path := heldRig(t, func(file string) string { return file + "    kcs: 1\n" })
				return watch(e, path, false)
			},
		} {
			t.Run(what+" is read at each start, whoever caused it", func(t *testing.T) {
				s := rig(t)
				version := s.active().Text
				s.order(t, hostReset, true)
				s.asks(t, version)
				s.write(t, "2.0")
				if got := s.active().Text; got != version {
					t.Errorf("the BIOS is %s with no start since it was written", got)
				}
				s.order(t, hostReset, true)
				s.asks(t, "2.0")
				s.write(t, "3.0")
				s.order(t, machine.Reset{Target: "host", Class: machine.DCCycle}, true)
				s.asks(t, "3.0")
				held := s.clk.Armed(busHold)
				s.order(t, machine.Power{Computer: "host", Op: machine.Off}, false)
				machineReaches(t, s.emuNode, "the host off", powerIs(statekey.PowerOff))
				if s.bus {
					s.clk.AwaitArms(t, busHold, held+1)
					s.clk.Advance(busHold)
				}
				s.write(t, "4.0")
				s.order(t, machine.Power{Computer: "host", Op: machine.On}, false)
				s.asks(t, "4.0")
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
