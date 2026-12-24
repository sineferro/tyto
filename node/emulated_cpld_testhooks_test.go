// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// configRig is the counted machine whose card has a CPLD design, at version, with a register file of the card's presence
// and the CPLD's configuration port on the BMC's buses.
func configRig(t *testing.T, version string, changes ...machines.Change) (*emuNode, *emulated.Controller) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) +
		"    i2c:\n" +
		"      - bus: aspeed.i2c.bus.5\n        address: 0x20\n        kind: cpld\n        of: card1\n        registers:\n" +
		"          - {at: 0, reads: presence, of: card1}\n" +
		"      - {bus: aspeed.i2c.bus.14, address: 0x40, kind: cpld-config, chip: lcmxo3lf-4300c, of: card1, firmware: cfg}\n"
	const hw, bundle = "platforms/counted/hardware.yaml", "platforms/counted/bundles/b1.yaml"
	cfg := levelRig(t, "counted", append([]machines.Change{
		machines.Replace(hw, "card1: {kind: card}", "card1: {kind: card, firmware: [cfg]}"),
		machines.Replace(hw, "power: host}\n",
			"power: host, flash: [card1]}\nfirmwareRules:\n  card.cfg: {realisedBy: ac-cycle}\n"),
		machines.Replace(bundle, "controllers: {bmc: L1}", "controllers: {bmc: L1}\ncomponents: {card.cfg: \""+version+"\"}"),
		machines.Write(countedEmulation, file)}, changes...)...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	return e, e.n.bmc.(*emulatedBMC).c
}

// command writes a command to a configuration port and returns the n bytes of its answer.
func command(d i2c.Device, n int, b ...byte) string {
	d.Start(false)
	for _, v := range b {
		d.Write(v)
	}
	var out []byte
	if n > 0 {
		d.Start(true)
		for range n {
			out = append(out, d.Read())
		}
	}
	d.(*i2c.CPLDConfig).Stop()
	return hex.EncodeToString(out)
}

// programmed writes usercode and a page into a configuration port, and DONE where done.
func programmed(d i2c.Device, usercode byte, done bool) {
	command(d, 0, 0x74, 8, 0, 0)
	command(d, 0, 0x0e, 0x0c, 0, 0)
	command(d, 0, 0x46, 0, 0, 0)
	command(d, 0, append([]byte{0x70, 0, 0, 1}, usercode, usercode)...)
	command(d, 0, 0xc2, 0, 0, 0, 0, 0, 0, usercode)
	if done {
		command(d, 0, 0x5e, 0, 0, 0)
	}
	command(d, 0, 0x26, 0, 0)
}

func userCode(d i2c.Device) string { return command(d, 4, 0xc0, 0, 0, 0) }

func portAnswers(d i2c.Device) bool { return d.Start(false) }

var cardDesign = machine.Slot("card1", "cfg", machine.Active)

// design is the machine's fact of the card's CPLD: its version, and "!" where it failed.
func design(e *emuNode) string {
	v, _ := e.n.Machine().View().Value(cardDesign)
	if v.Validity == machine.Failed {
		return v.Text + "!"
	}
	return v.Text
}

func acCycle(t *testing.T, e *emuNode) {
	t.Helper()
	fedAfter(t, e, machine.Feed{Feed: "feed-a"})
	fedAfter(t, e, machine.Feed{Feed: "feed-a", On: true})
}

// cycles are the ways the card's own supply goes and comes back.
func cycles(t *testing.T, e *emuNode) []struct {
	name  string
	cycle func()
} {
	t.Helper()
	act := func(acts ...machine.Act) func() {
		return func() {
			t.Helper()
			for _, a := range acts {
				if r := e.n.act(a); r.Outcome != machine.Applied {
					t.Fatalf("%T = %+v", a, r)
				}
			}
		}
	}
	return []struct {
		name  string
		cycle func()
	}{
		{"the feed lost and restored", func() { acCycle(t, e) }},
		{"an AC cycle by reset", act(machine.Reset{Target: "host", Class: machine.ACCycle})},
		{"a reseat", act(machine.Reseat{Component: "card1"})},
		{"being pulled and put back", act(machine.Fault{Target: "card1", Name: machine.FaultAbsent},
			machine.Fault{Target: "card1", Name: machine.FaultAbsent, Clear: true})},
	}
}

// pushedAgain gives parts of their own the design of the machine again: what a part was programmed with stays, whether it
// refreshed since and its word of that is yet to be met, or it runs the design already and what it was given is not seen.
func (e *emulatedBMC) pushedAgain(t *testing.T) {
	t.Helper()
	view, x := e.n.modelNow().m.View(), e.i2c[1]
	part, _ := i2c.NewCPLDConfig(x.Chip, func() {})
	was := &image{}
	e.pushDesign(part, x, view, was)
	programmed(part, 0x41, true)
	command(part, 0, 0x79, 0, 0)
	e.pushDesign(part, x, view, was)
	if got := userCode(part); got != "00000041" {
		t.Errorf("a batch met before the part's word of its refresh: the part holds %s", got)
	}
	part, _ = i2c.NewCPLDConfig(x.Chip, func() {})
	e.pushDesign(part, x, view, &image{})
	programmed(part, 0x42, true)
	e.pushDesign(part, x, view, &image{})
	if got := userCode(part); got != "00000042" {
		t.Errorf("a design the part runs already was given again: the part holds %s", got)
	}
}

func TestEmulatedCPLDConfig(t *testing.T) {
	t.Run("T-EMUC-164", func(t *testing.T) {
		e, c := configRig(t, "0000000a")
		port := c.Parts()[1]
		settles(t, "the machine's version in the part", func() bool { return userCode(port) == "0000000a" })
		programmed(port, 0x0b, true)
		fedAfter(t, e, warmth("44"))
		if got := design(e); got != "0000000a" || userCode(port) != "0000000b" {
			t.Fatalf("before any reconfigure the machine holds %q and the port %q", got, userCode(port))
		}
		acCycle(t, e)
		settles(t, "the design in force after an AC cycle", func() bool { return design(e) == "0000000b" })
		fedAfter(t, e, warmth("45"))
		command(port, 0, 0x74, 8, 0, 0)
		command(port, 0, 0x46, 0, 0, 0)
		if got := command(port, 2, 0x73, 0, 0, 1); got != "0b0b" {
			t.Errorf("the part's own word to the machine rewrote its flash: the page reads %q", got)
		}
		command(port, 0, 0x26, 0, 0)
		usercode := byte(0x20)
		for _, c := range cycles(t, e) {
			t.Run(c.name, func(t *testing.T) {
				usercode++
				programmed(port, usercode, true)
				c.cycle()
				want := fmt.Sprintf("%08x", usercode)
				settles(t, "the design in force", func() bool { return design(e) == want && userCode(port) == want })
			})
		}
		programmed(port, 0x30, true)
		held := design(e)
		for _, step := range []struct {
			op   machine.PowerOp
			want string
		}{{machine.Off, machine.PowerOff}, {machine.On, machine.PowerOn}, {machine.Off, machine.PowerOff}} {
			if r := e.n.act(machine.Power{Computer: "host", Op: step.op}); r.Outcome != machine.Applied {
				t.Fatalf("Power %s = %+v", step.op, r)
			}
			e.clk.Advance(time.Minute)
			settles(t, "the host "+step.want, func() bool {
				v, _ := e.n.Machine().View().Value(machine.Region("host", machine.PowerRegion))
				return v.Text == step.want
			})
		}
		fedAfter(t, e, warmth("46"))
		if got := design(e); got != held {
			t.Errorf("a power cycle of the host alone gave the machine %q, want %q", got, held)
		}
		e.n.bmc.(*emulatedBMC).pushedAgain(t)
		programmed(port, 0x0c, true)
		command(port, 0, 0x79, 0, 0)
		settles(t, "the design in force after a refresh", func() bool { return design(e) == "0000000c" })
		t.Run("a version written into the slot reaches the part", func(t *testing.T) {
			fedAfter(t, e, machine.WriteSlot{Component: "card1", Firmware: "cfg", Slot: machine.Active, Version: "0d"})
			settles(t, "the new version in the part", func() bool { return userCode(port) == "0000000d" })
			acCycle(t, e)
			if got := design(e); got != "0d" {
				t.Errorf("an AC cycle with nothing programmed rewrote the version to %q", got)
			}
		})
		t.Run("a design another finds gone leaves the part with none", func(t *testing.T) {
			from := machine.Source{Kind: machine.Controller, ID: "bmc"}
			found := machine.Found{Component: "card1", Firmware: "cfg"}
			if r := e.n.Machine().Do(machine.Command{From: from, Act: found}); r.Outcome != machine.Applied {
				t.Fatalf("Found = %+v", r)
			}
			regs := c.Parts()[0]
			settles(t, "a part with no design", func() bool { return userCode(port) == "00000000" && !portAnswers(regs) })
			acCycle(t, e)
			if got := design(e); got != "0d!" {
				t.Errorf("an AC cycle gives %q", got)
			}
		})
		t.Run("a card that is gone has no port", func(t *testing.T) {
			fedAfter(t, e, machine.Fault{Target: "card1", Name: machine.FaultAbsent})
			settles(t, "a port that is gone", func() bool { return !portAnswers(port) })
			fedAfter(t, e, machine.Fault{Target: "card1", Name: machine.FaultAbsent, Clear: true})
			settles(t, "a port that is back", func() bool { return portAnswers(port) })
		})
	})
	t.Run("a restore brings back the parts of the snapshot, and nothing that waited takes force", func(t *testing.T) {
		e, c := configRig(t, "0000000a")
		port := c.Parts()[1]
		settles(t, "the machine's version in the part", func() bool { return userCode(port) == "0000000a" })
		snapshot := func() []byte {
			t.Helper()
			b, err := e.n.snapshot()
			testkit.Must(t, err)
			return b
		}
		temp := 44
		restored := func(snap []byte) {
			t.Helper()
			testkit.Must(t, e.n.restore(snap))
			temp++
			fedAfter(t, e, warmth(fmt.Sprint(temp)))
			if got := design(e); got != "0000000a" || userCode(port) != "0000000a" {
				t.Errorf("after the restore the machine holds %q and the port %q", got, userCode(port))
			}
		}
		early := snapshot()
		acCycle(t, e)
		programmed(port, 0x0b, true)
		restored(early) // the card's supply came back fewer times then
		command(port, 0, 0x74, 8, 0, 0)
		command(port, 0, 0x46, 0, 0, 0)
		if got := command(port, 2, 0x73, 0, 0, 1); got == "0b0b" {
			t.Error("the flash kept what was programmed since the snapshot")
		}
		restored(early) // and as often, with the port left open
		if got := command(port, 4, 0x3c, 0, 0, 0); got != "00000100" {
			t.Errorf("the port's status is %s, want it closed", got)
		}
		programmed(port, 0x0c, true)
		restored(early)
		acCycle(t, e)
		if got := design(e); got != "0000000a" || userCode(port) != "0000000a" {
			t.Errorf("after a restore and an AC cycle the machine holds %q and the port %q", got, userCode(port))
		}
		acCycle(t, e)
		later := snapshot()
		restored(early)
		programmed(port, 0x0d, true)
		restored(later) // and more often
		programmed(port, 0x0e, true)
		acCycle(t, e)
		settles(t, "a design programmed since the restores", func() bool { return design(e) == "0000000e" })
	})
	t.Run("the feed that meets a restored state leaves what the port was told since", func(t *testing.T) {
		e, c := configRig(t, "0000000a")
		port := c.Parts()[1]
		settles(t, "the machine's version in the part", func() bool { return userCode(port) == "0000000a" })
		snap, err := e.n.snapshot()
		testkit.Must(t, err)
		programmed(port, 0x0c, true)
		acCycle(t, e)
		settles(t, "another design in force", func() bool { return design(e) == "0000000c" })
		b := e.n.bmc.(*emulatedBMC)
		b.stopFeed() // so that the test is the feed, and comes late
		b.fed.Wait()
		testkit.Must(t, e.n.restore(snap))
		programmed(port, 0x0b, true)
		command(port, 0, 0x79, 0, 0)
		if b.pushCPLD(port.(*i2c.CPLDConfig), b.i2c[1], e.n.modelNow(), &b.given[1]) || userCode(port) != "0000000b" {
			t.Errorf("the port holds %q: the restored state was taken for news", userCode(port))
		}
	})
	t.Run("a level move is no power cycle of the card", func(t *testing.T) {
		e, c := configRig(t, "0000000a", countedApart()...)
		port := c.Parts()[1]
		settles(t, "the machine's version in the part", func() bool { return userCode(port) == "0000000a" })
		acCycle(t, e)
		programmed(port, 0x0b, true)
		testkit.Must(t, e.n.level("b2"))
		fedAfter(t, e, warmth("44"))
		if got := design(e); got != "0000000a" || userCode(port) != "0000000b" {
			t.Errorf("after the move the machine holds %q and the port %q: what waited took force", got, userCode(port))
		}
	})
	t.Run("T-EMUC-165", func(t *testing.T) {
		e, c := configRig(t, "0000000a")
		regs, port := c.Parts()[0], c.Parts()[1]
		settles(t, "the parts", func() bool { return userCode(port) == "0000000a" && portAnswers(regs) })
		programmed(port, 0x0b, false)
		acCycle(t, e)
		settles(t, "a CPLD with no design", func() bool { return design(e) == "0000000a!" && !portAnswers(regs) })
		if got := userCode(port); got != "0000000b" {
			t.Errorf("the blank part's port answers %q", got)
		}
		acCycle(t, e)
		if got := design(e); got != "0000000a!" {
			t.Errorf("a second AC cycle gives %q", got)
		}
		programmed(port, 0x0e, true)
		command(port, 0, 0x79, 0, 0)
		settles(t, "a recovered CPLD", func() bool { return design(e) == "0000000e" && portAnswers(regs) })
	})
	t.Run("T-EMUC-166", func(t *testing.T) {
		for _, version := range []string{"1.2-not-hex", "00000000a"} {
			t.Run(version, func(t *testing.T) {
				e, c := configRig(t, version)
				port := c.Parts()[1]
				log := e.n.cfg.Log.(*guardedBuffer)
				awaitLog(t, log, "no usercode")
				fedAfter(t, e, warmth("44"))
				acCycle(t, e)
				if got := userCode(port); got != "00000000" || design(e) != version {
					t.Errorf("port %q, machine %q, want a blank usercode and the version kept", got, design(e))
				}
				if n := strings.Count(log.String(), "no usercode"); n != 1 {
					t.Errorf("said %s times, want once", fmt.Sprint(n))
				}
			})
		}
	})
}
