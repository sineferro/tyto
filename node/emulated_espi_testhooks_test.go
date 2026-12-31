// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/qemu/devices/espi/espitest"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
)

// The wires as a computer goes on, is reset and goes off, and how long a chipset holds a reset.
const (
	busUp    = "S5=1 S4=1 S3=1 SUS_STAT=1 PLTRST=1"
	busReset = "HOST_RST_WARN=1 PLTRST=0 PLTRST=1"
	busDown  = "HOST_RST_WARN=1 SUS_STAT=0 PLTRST=0 S3=0 S4=0 S5=0"
	busHold  = 10 * time.Millisecond
	busWait  = 2 * time.Second // what the host asks or writes waits for the wires
)

// espiRig is the machine of the platform of its name, whose BMC has an eSPI bus as espi says, played by b.
func espiRig(t *testing.T, name, espi string, b *espitest.Bus, changes ...machines.Change) (*emuNode, *qemutest.Proc) {
	t.Helper()
	p := qemutest.NewProgram(t)
	p.Configure(p.Path, qemutest.Conf{Snoops: true})
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) + "    kcs: 1\n    espi: " + espi + "\n"
	recipe := machines.Write("platforms/"+name+"/emulation/bmc.yaml", file)
	cfg := levelRig(t, name, append([]machines.Change{recipe}, changes...)...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	dir := emuDir(cfg, 1)
	testkit.Must(t, os.MkdirAll(dir, 0o700))
	b.Listen(t, filepath.Join(dir, "espi.sock"))
	e, f := emuUp(t, cfg, p)
	b.Await(t, "the host", func() bool { return b.Wires()[0x41] == 1 })
	return e, f
}

func wiresWent(t *testing.T, b *espitest.Bus, want string) {
	t.Helper()
	all := strings.Fields(want)
	b.Await(t, want, func() bool { return len(b.Edges()) >= len(all) })
	if got := b.Edges(); !slices.Equal(got, all) {
		t.Errorf("the wires went\n%v, want\n%v", got, all)
	}
	b.Clear()
}

// inPost says whether the host's start is no longer held for its BIOS.
func inPost(v machine.Instant) bool { return !bootIs("")(v) && !bootIs(statekey.BootNone)(v) }

func act(e *emuNode, a machine.Act) { e.n.Machine().Do(machine.Command{From: byOperator(), Act: a}) }

func TestEmulatedESPI(t *testing.T) {
	t.Parallel()
	power := func(op machine.PowerOp) machine.Act { return machine.Power{Computer: "host", Op: op} }
	reset := func(c machine.ResetClass) machine.Act { return machine.Reset{Target: "host", Class: c} }
	t.Run("T-EMUC-197", func(t *testing.T) {
		t.Run("the wires follow the computer, whose host asks nothing before it is out of its reset", func(t *testing.T) {
			b, fw := espitest.NewBus(7), &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 4),
				sets: make(chan struct{}, 4)}
			e, _ := espiRig(t, "host", "{}", b)
			b.Clear()
			early := make(chan []string, 4)
			e.n.bmc.(*emulatedBMC).AskWith(func(ctx context.Context, r emulated.Request) (emulated.Reply, error) {
				if !b.Up() {
					early <- b.Edges()
				}
				return fw.ask(ctx, r)
			})
			act(e, power(machine.On))
			wiresWent(t, b, "S5=1 S4=1 S3=1")
			e.clk.Advance(clockStep)
			<-fw.asked
			wiresWent(t, b, "SUS_STAT=1 PLTRST=1")
			machineReaches(t, e, "a host in its POST", inPost)
			waits := e.clk.Armed(busWait)
			act(e, reset(machine.HostReset))
			e.clk.AwaitArms(t, busHold, 1)
			e.clk.AwaitArms(t, busWait, waits+1) // the host's request is held
			select {
			case <-fw.asked:
				t.Error("the host asked in its reset")
			default:
			}
			e.clk.Advance(busHold)
			<-fw.asked
			wiresWent(t, b, busReset)
			machineReaches(t, e, "a host in its POST", inPost)
			act(e, reset(machine.DCCycle))
			e.clk.AwaitArms(t, busHold, 2)
			e.clk.Advance(clockStep)
			<-fw.asked
			wiresWent(t, b, busDown+" "+busUp)
			act(e, power(machine.Off))
			e.clk.Advance(clockStep)
			wiresWent(t, b, busDown)
			select {
			case at := <-early:
				t.Errorf("the host asked with the wires at %v", at)
			default:
			}
		})
		t.Run("a boot's first code comes after the host is out of its reset", func(t *testing.T) {
			b := espitest.NewBus(7)
			e, f := espiRig(t, "stage", "{}\n    post-codes: true", b, machines.Replace("platforms/stage/emulation/bmc.yaml",
				"    kcs: 1\n", "")) // no BIOS that asks holds the boot, so the code is what waits
			b.Clear()
			held, waits := e.clk.Armed(busHold), e.clk.Armed(busWait)
			e.orders(t, hostReset)
			e.clk.AwaitArms(t, busHold, held+1)
			e.clk.AwaitArms(t, busWait, waits+1) // the code is held
			none(t, f)
			e.clk.Advance(busHold)
			e.reaches(t, f, postEarly, 1)
			wiresWent(t, b, busReset)
		})
		t.Run("the wires of a computer that ran on are told to a BMC that comes back", func(t *testing.T) {
			b := espitest.NewBus(7)
			e, _ := espiRig(t, "host", "{}", b)
			b.Clear()
			act(e, power(machine.On))
			e.clk.Advance(clockStep)
			wiresWent(t, b, busUp)
			b.Restart()
			told := b.Told()
			adminWant(t, e.n, 204, "POST", factoryAt, bmcBody)
			e.run(t)
			b.Await(t, "the host again", func() bool { return b.Hellos() == 2 && b.Told() >= told+2 })
			wiresWent(t, b, "")
			if !b.Up() {
				t.Errorf("the wires are %v", b.Wires())
			}
		})
		t.Run("a BMC that is out, back or another finds the wires at the computer, which ran on", func(t *testing.T) {
			b, fw := espitest.NewBus(7), &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 4),
				sets: make(chan struct{}, 4)}
			e, f := espiRig(t, "host", "{}", b, machines.Replace("platforms/host/hardware.yaml", "power:\n",
				"components:\n  bmc: {kind: bmc}\npower:\n"))
			e.n.bmc.(*emulatedBMC).AskWith(fw.ask)
			act(e, power(machine.On))
			e.clk.Advance(clockStep)
			<-fw.asked
			machineReaches(t, e, "a host in its POST", inPost)
			holds, waits := e.clk.Armed(busHold), e.clk.Armed(busWait)
			act(e, reset(machine.HostReset))
			e.clk.AwaitArms(t, busHold, holds+1)
			e.clk.AwaitArms(t, busWait, waits+1)
			adminWant(t, e.n, 204, "POST", removeAt, theBMC) // in the hold of the reset, with a request held
			<-f.Gone
			<-fw.asked                      // nothing is waited for on a bus that is gone
			e.clk.Advance(machine.BIOSWait) // no controller answers what the machine's host waits for
			machineReaches(t, e, "a host in its POST", inPost)
			act(e, reset(machine.DCCycle))
			<-fw.asked
			e.clk.Advance(machine.BIOSWait)
			for i, at := range []string{reseatAt, replaceAt} {
				told := b.Told()
				b.Clear()
				adminWant(t, e.n, 204, "POST", at, theBMC)
				e.run(t)
				b.Await(t, "the host again", func() bool { return b.Hellos() == i+2 && b.Told() >= told+2 && b.Up() })
				if got := b.Edges(); slices.Contains(got, "S5=0") {
					t.Errorf("after %s the wires went %v, though the computer ran on", at, got)
				}
				act(e, reset(machine.HostReset))
				e.clk.AwaitArms(t, busHold, holds+2+i)
				e.clk.Advance(busHold)
				<-fw.asked
				if !b.Up() {
					t.Errorf("the host asked with the wires at %v", b.Wires())
				}
				machineReaches(t, e, "a host in its POST", inPost)
			}
		})
		t.Run("a node closes while requests of the host are held", func(t *testing.T) {
			b, fw := espitest.NewBus(7), &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 4),
				sets: make(chan struct{}, 4)}
			e, _ := espiRig(t, "host", "{}", b)
			e.n.bmc.(*emulatedBMC).AskWith(fw.ask)
			act(e, power(machine.On))
			e.clk.Advance(clockStep)
			<-fw.asked
			machineReaches(t, e, "a host in its POST", inPost)
			waits := e.clk.Armed(busWait)
			act(e, reset(machine.HostReset))
			e.clk.AwaitArms(t, busWait, waits+1)
			guest := make(chan struct{})
			go func() { // a guest's, which no close of the node's ends by itself
				defer close(guest)
				e.n.bmc.HostIPMI().Ask(context.Background(), ipmi.Request{NetFn: 6, Command: 1})
			}()
			e.clk.AwaitArms(t, busWait, waits+2)
			e.stop()
			select {
			case <-guest:
			case <-time.After(failsafe):
				t.Fatal("the guest's request did not end")
			}
		})
		t.Run("a bus whose emulator falls silent holds what the host asks once", func(t *testing.T) {
			b, fw := espitest.NewBus(7), &bmcFirmware{flags: []byte{0, 0, 0, 0, 0}, asked: make(chan struct{}, 4),
				sets: make(chan struct{}, 4)}
			e, _ := espiRig(t, "host", "{}", b)
			e.n.bmc.(*emulatedBMC).AskWith(fw.ask)
			b.Mute()
			b.Cut()
			e.clk.AwaitArms(t, 100*time.Millisecond, 1)
			e.clk.Advance(100 * time.Millisecond)
			b.Await(t, "the host again", func() bool { return b.Hellos() == 2 })
			waits := e.clk.Armed(busWait)
			act(e, power(machine.On))
			for range 2 {
				e.clk.Advance(clockStep)
			}
			e.clk.AwaitArms(t, busWait, waits+1)
			e.clk.Advance(busWait)
			<-fw.asked
			machineReaches(t, e, "a host in its POST", inPost)
			act(e, reset(machine.HostReset))
			<-fw.asked
			if n := e.clk.Armed(busWait) - waits; n != 1 {
				t.Errorf("%d waits for the wires, want one", n)
			}
		})
	})
	t.Run("T-EMUC-198", func(t *testing.T) {
		b := espitest.NewBus(7)
		e, _ := espiRig(t, "counted", "{temperature: card1.temp0}", b)
		ask := func(t *testing.T, command byte) []byte {
			t.Helper()
			n := len(b.Answers())
			b.Send(t, []byte{0x21, 0, 4, 0x02, command, 1, 0x0f})
			b.Await(t, "an answer", func() bool { return len(b.Answers()) > n })
			return b.Answers()[n][7:]
		}
		t.Run("the chipset is as warm as its signal says when it is asked", func(t *testing.T) {
			for text, want := range map[string]byte{"47.4": 47, "61.5": 62} {
				act(e, warmth(text))
				if got := ask(t, 1); len(got) != 1 || got[0] != want {
					t.Errorf("at %s it says % x, want %d", text, got, want)
				}
			}
		})
		t.Run("the chipset's clock is the node's", func(t *testing.T) {
			at := e.clk.Now().UTC()
			got := ask(t, 2)
			if want := at.Format("060102150405"); len(got) != 8 ||
				hex.EncodeToString([]byte{got[7], got[6], got[5], got[3], got[2], got[1]}) != want {
				t.Errorf("it says % x, want %s", got, want)
			}
		})
	})
}
