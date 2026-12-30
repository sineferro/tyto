// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	installState = "Installing"
	installTime  = 5 * time.Minute
)

// installHardware is the rig of choices with a disk that an image installs: its system is lost by an install cut short, and its
// loader is not. The image may set the firmware of the card too, which waits for a DC cycle, and the BIOS, for a host reset, and
// not that of another disk, which no controller of the computer writes.
func installHardware() *platform.Hardware {
	hw := choosingHardware()
	hw.Components["disk"] = platform.Component{Kind: "disk", Firmware: []string{"os", "loader"}}
	hw.Components["other"] = hw.Components["disk"]
	hw.Wiring["relay"] = platform.Wiring{Flash: []string{"other"}}
	card := hw.Components["card"]
	card.Firmware = []string{"nic"}
	hw.Components["card"] = card
	hw.FirmwareRules["disk.os"] = platform.FirmwareRule{RealisedBy: "none", Interrupted: platform.Recovery, Recovery: "gone"}
	hw.FirmwareRules["disk.loader"] = platform.FirmwareRule{RealisedBy: "none"}
	hw.FirmwareRules["card.nic"] = platform.FirmwareRule{RealisedBy: "dc-cycle"}
	w := hw.Wiring["bmc"]
	w.Flash = append(w.Flash, "disk")
	hw.Wiring["bmc"] = w
	h := hw.Hosts["host"]
	h.NoBoot = noBoot
	h.Install = &platform.HostInstall{Part: "disk", State: installState, For: installTime}
	hw.Hosts["host"] = h
	return hw
}

func installOpts(state map[statekey.Key]machine.Value, delays map[string]machine.Delays) rigOpts {
	for _, k := range []string{"disk.os", "disk.loader", "card.nic", "other.os", "other.loader"} {
		state[statekey.Key(k+".active")] = valid("1")
	}
	for _, p := range []string{"disk", "card", "other"} {
		state[statekey.Serial(p)] = valid("S1")
	}
	return rigOpts{hw: installHardware(), state: state, delays: delays, hosts: none(machine.OSHonours)}
}

func imageOf(images ...string) []machine.InstallImage {
	out := make([]machine.InstallImage, len(images))
	for i, k := range images {
		p := statekey.Key(k + ".active").Parts()
		out[i] = machine.InstallImage{Component: p.Owner, Firmware: p.Name, Version: "2"}
	}
	return out
}

func installs(from machine.Source, images ...string) machine.Command {
	return cmd(from, machine.Install{Computer: "host", Images: imageOf(images...)})
}

// guarding is o with a guard on one event of its host, and no other.
func guarding(o rigOpts, event, guard string) rigOpts {
	c := o.hw.Statechart["host"]
	c.Guards = map[string]string{event: guard}
	o.hw.Statechart["host"] = c
	return o
}

// arrives is an image that sets all that it can.
var arrives = installs(bmc, "disk.os", "disk.loader", "card.nic", "bios.fw")

// course is what shows of a computer that an image installs: its power, its boot progress, why it is halted, and of each
// firmware the active version, with the one that is applying or pending after it.
type course struct{ power, boot, halted, os, loader, nic, bios string }

func courseOf(m machine.Machine) course {
	view := m.View()
	text := func(k statekey.Key) string { v, _ := view.Value(k); return v.Text }
	image := func(part, firmware string) string {
		out := text(statekey.Slot(part, firmware, statekey.Active))
		if v := text(statekey.Slot(part, firmware, statekey.Applying)); v != "" {
			out += " <" + v
		}
		if v := text(statekey.Slot(part, firmware, statekey.Pending)); v != "" {
			out += " +" + v
		}
		return out
	}
	return course{text(hostPower), text(hostBoot), text(hostStopped), image("disk", "os"), image("disk", "loader"),
		image("card", "nic"), image("bios", "fw")}
}

func wantCourse(t testing.TB, m machine.Machine, when string, want course) {
	t.Helper()
	if got := courseOf(m); got != want {
		t.Errorf("%s: %+v\nwant %+v", when, got, want)
	}
}

// play has m take each step, a command or a time that goes by.
func play(t testing.TB, m machine.Machine, clk *clock.Driven, steps ...any) {
	t.Helper()
	for _, s := range steps {
		switch s := s.(type) {
		case machine.Command:
			applied(t, m, s)
		case time.Duration:
			clk.Advance(s)
		}
	}
}

func TestInstall(t *testing.T) {
	const on, second = statekey.PowerOn, time.Second
	waits := course{on, statekey.BootNone, "", "1 <2", "1 <2", "1 <2", "1.0 <2"}
	runs := course{on, installState, "install", "1 <2", "1 <2", "1 <2", "1.0 <2"}
	t.Run("a computer that runs is reset, installed and reset again", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), slow))
		play(t, m, clk, chose("Spare"), arrives)
		wantCourse(t, m, "as the image arrives", waits)
		play(t, m, clk, 2*second)
		wantCourse(t, m, "after the reset", runs)
		play(t, m, clk, installTime-1)
		wantCourse(t, m, "just before the end", runs)
		play(t, m, clk, time.Duration(1))
		written := course{on, statekey.BootNone, "", "2", "2", "1 +2", "2"}
		wantCourse(t, m, "at the end", written)
		play(t, m, clk, 2*second)
		written.boot = cpuInit
		wantCourse(t, m, "after the second reset", written)
		play(t, m, clk, 5*second)
		written.boot = complete
		wantCourse(t, m, "booted", written)
		wantValue(t, m, hostResets, "2", "after the install")
		wantValue(t, m, modePassed, "2", "after the install")
		play(t, m, clk, hostCycle(bmc, machine.DCCycle), time.Hour)
		written.nic = "2"
		wantCourse(t, m, "after a DC cycle", written)
	})
	t.Run("a computer that is off starts for it, which is one step of a choice", func(t *testing.T) {
		m, clk := driven(t, installOpts(standby(), slow))
		play(t, m, clk, chose("Spare"), arrives)
		waits := waits
		waits.power = statekey.PoweringOn
		wantCourse(t, m, "as the image arrives", waits)
		play(t, m, clk, 5*second)
		wantCourse(t, m, "on", runs)
		wantValue(t, m, modePassed, "1", "on")
		play(t, m, clk, time.Hour)
		wantCourse(t, m, "booted", course{on, complete, "", "2", "2", "1 +2", "2"})
	})
	t.Run("a computer whose power and resets take no time shows it as one step to begin and one to end", func(t *testing.T) {
		for what, state := range map[string]map[statekey.Key]machine.Value{"on": powered(), "off": standby()} {
			m, clk := driven(t, installOpts(state, nil))
			seq := m.View().Seq()
			applied(t, m, arrives)
			oneBatch(t, m, seq, set(hostStopped, "install"), set(hostBoot, installState))
			wantCourse(t, m, what+", at once", runs)
			seq = m.View().Seq()
			clk.Advance(installTime)
			b := since(t, m, seq)
			if want := (machine.Reset{Target: "host", Class: machine.HostReset}); len(b) != 1 || b[0].Cause != cmd(guest, want) {
				t.Fatalf("%s: the end came as %+v, want one batch, of the computer's own reset", what, b)
			}
			holds(t, b[0], set("disk.os.active", "2"), set(hostBoot, cpuInit), gone(hostStopped))
		}
	})
	t.Run("an image from the operator that sets one version alone, over one that waits", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		staged := cmd(bmc, machine.WriteSlot{Component: "card", Firmware: "nic", Slot: statekey.Pending, Version: "3"})
		play(t, m, clk, staged, installs(operator, "disk.os", "card.nic", "bios.fw", "gpu1.fw"))
		wantCourse(t, m, "as it begins", course{on, installState, "install", "1 <2", "1", "1 <2", "1.0 <2"})
		play(t, m, clk, time.Hour)
		wantCourse(t, m, "booted", course{on, complete, "", "2", "1", "1 +2", "2"})
		wantValue(t, m, gpuStaged, "2", "booted")
	})
	t.Run("the act is the machine's own once given", func(t *testing.T) {
		m, _ := driven(t, installOpts(powered(), nil))
		images := imageOf("disk.os")
		applied(t, m, cmd(bmc, machine.Install{Computer: "host", Images: images}))
		images[0].Version = "3"
		if got := allBatches(t, m)[0].Cause.Act.(machine.Install).Images[0].Version; got != "2" {
			t.Errorf("the history holds version %q, want the one given", got)
		}
	})
	t.Run("no guard keeps the reset at its end", func(t *testing.T) {
		o := guarding(installOpts(powered(), nil), "host-reset", "mirror(disk.loader.active) == 1")
		m, clk := driven(t, o)
		play(t, m, clk, arrives, time.Hour)
		wantCourse(t, m, "booted", course{on, complete, "", "2", "2", "1 +2", "2"})
	})
}

// An install that is cut leaves what the rules of its firmware say, and a computer with nothing to boot until one is made.
func TestInstallCut(t *testing.T) {
	const second = time.Second
	reset, cycle := hostCycle(bmc, machine.HostReset), hostCycle(bmc, machine.DCCycle)
	acCycle := hostCycle(operator, machine.ACCycle)
	pulled := cmd(operator, machine.Fault{Target: "disk", Name: statekey.FaultAbsent})
	lost := course{statekey.PowerOn, noBoot, "", "gone", "1", "1", "1.0"}
	for _, c := range []struct {
		name  string
		off   bool // the computer was off
		steps []any
	}{
		{"a host reset", false, []any{arrives, time.Minute, reset}},
		{"a DC cycle", false, []any{arrives, time.Minute, cycle}},
		{"an AC cycle", false, []any{arrives, time.Minute, acCycle}},
		{"a power-off, from its beginning", false, []any{arrives, installTime, hostOff, 4 * second, hostOn}},
		{"AC", false, []any{arrives, time.Minute, feedOff, feedOn, hostOn}},
		{"a power-off in the reset that begins it", false, []any{arrives, second, hostOff, 4 * second, hostOn}},
		{"a power-off in the start that begins it", true, []any{arrives, second, hostOff, 4 * second, hostOn}},
		{"an AC cycle in the reset that begins it", false, []any{arrives, second, acCycle}},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := powered()
			if c.off {
				state = standby()
			}
			o := installOpts(state, slow)
			m, clk := driven(t, o)
			play(t, m, clk, c.steps...)
			wantNo(t, m, hostStopped, statekey.Slot("disk", "os", statekey.Applying))
			clk.Advance(time.Hour)
			wantCourse(t, m, "at the end of the POST", lost)
			restoresInto(t, m, o, "what it left")
			play(t, m, clk, reset, time.Hour)
			wantCourse(t, m, "after another reset", lost)
			play(t, m, clk, arrives, time.Hour)
			wantCourse(t, m, "after a whole install", course{statekey.PowerOn, complete, "", "2", "2", "1 +2", "2"})
			wantNo(t, m, statekey.Faulted("disk", statekey.FaultFallback))
		})
	}
	t.Run("a power-off cuts it as it begins", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), slow))
		play(t, m, clk, arrives, time.Minute, hostOff)
		wantCourse(t, m, "going off", course{statekey.PoweringOff, installState, "install", "gone", "1", "1", "1.0"})
		refusedBy(t, m, arrives, machine.InTransition)
	})
	t.Run("the part pulled loses its own, and the rest is written", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), slow))
		play(t, m, clk, arrives, time.Minute, pulled, time.Hour)
		wantCourse(t, m, "at the end", course{statekey.PowerOn, noBoot, "", "gone", "1", "1 +2", "2"})
	})
	t.Run("one that leaves the part dark leaves nothing to boot", func(t *testing.T) {
		o := installOpts(powered(), nil)
		o.hw.FirmwareRules["disk.os"] = platform.FirmwareRule{RealisedBy: "none", Interrupted: platform.Dark}
		m, clk := driven(t, o)
		play(t, m, clk, arrives, reset, time.Hour)
		wantCourse(t, m, "at the end", course{statekey.PowerOn, noBoot, "", "1", "1", "1", "1.0"})
		refusedBy(t, m, arrives, statekey.FaultDark)
		play(t, m, clk, cmd(operator, machine.Replace{Component: "disk", Serial: "S2"}), reset, time.Hour)
		wantCourse(t, m, "with the part replaced", course{statekey.PowerOn, complete, "", "1", "1", "1", "1.0"})
	})
	t.Run("a part in recovery that is replaced is in recovery still", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		play(t, m, clk, arrives, reset, cmd(operator, machine.Replace{Component: "disk", Serial: "S2"}), reset, time.Hour)
		wantCourse(t, m, "at the end", lost)
	})
	t.Run("one that leaves what was there leaves it to boot", func(t *testing.T) {
		o := installOpts(powered(), nil)
		o.hw.FirmwareRules["disk.os"] = platform.FirmwareRule{RealisedBy: "none"}
		m, clk := driven(t, o)
		play(t, m, clk, arrives, reset, time.Hour)
		wantCourse(t, m, "at the end", course{statekey.PowerOn, complete, "", "1", "1", "1", "1.0"})
	})
	t.Run("a computer that no image installs boots whatever its firmware reads", func(t *testing.T) {
		o := installOpts(powered(), nil)
		o.hw.Hosts = nil
		o.state["disk.os.active"] = valid("gone")
		m, clk := driven(t, o)
		play(t, m, clk, reset, time.Hour)
		wantBoot(t, m, complete, "with a version that reads as a recovery's")
	})
	t.Run("a reset of its controller cuts nothing", func(t *testing.T) {
		for _, before := range []time.Duration{second, time.Minute} {
			m, clk := driven(t, installOpts(powered(), slow))
			play(t, m, clk, arrives, before, cmd(bmc, machine.Reset{Target: "bmc", Class: machine.ControllerReset}), time.Hour)
			wantCourse(t, m, "at the end", course{statekey.PowerOn, complete, "", "2", "2", "1 +2", "2"})
		}
	})
}

func TestInstallRefused(t *testing.T) {
	on := func() rigOpts { return installOpts(powered(), slow) }
	off := func() rigOpts { return installOpts(standby(), slow) }
	fault := func(part, name string) machine.Command { return cmd(operator, machine.Fault{Target: part, Name: name}) }
	flashed := flash(bmc, "bios", "3", time.Minute)
	for _, c := range []struct {
		name   string
		o      rigOpts
		before []any
		from   machine.Source
		by     string
	}{
		{"another, while one is installed", on(), []any{arrives, time.Minute}, bmc, "install"},
		{"another, as the first arrives", on(), []any{arrives}, bmc, machine.InTransition},
		{"in a reset", on(), []any{hostCycle(bmc, machine.HostReset)}, bmc, machine.InTransition},
		{"in a start", off(), []any{hostOn}, bmc, machine.InTransition},
		{"with no AC", on(), []any{feedOff}, operator, statekey.ACOff},
		{"for a part that is out", on(), []any{fault("card", statekey.FaultAbsent)}, bmc, statekey.FaultAbsent},
		{"for a part that is out, by the operator", on(), []any{fault("disk", statekey.FaultAbsent)}, operator,
			statekey.FaultAbsent},
		{"for a part that is flashed", on(), []any{flashed}, bmc, statekey.Applying},
		{"by the guard of the start", guarding(off(), "power-on", "mirror(fan1.power) == off"), nil, bmc, "host.power-on"},
		{"by the guard of the reset", guarding(on(), "host-reset", "mirror(fan1.power) == off"), nil, operator,
			"host.host-reset"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, c.o)
			play(t, m, clk, c.before...)
			before, seq := courseOf(m), m.View().Seq()
			refusedBy(t, m, cmd(c.from, arrives.Act), c.by)
			nothingPublished(t, m, seq, "a refused image")
			if got := courseOf(m); got != before {
				t.Errorf("a refused image left %+v, want %+v", got, before)
			}
		})
	}
	t.Run("what is no act", func(t *testing.T) {
		m, _ := driven(t, on())
		long := imageOf("disk.os")
		long[0].Version = string(make([]byte, statekey.MaxText+1))
		empty := imageOf("disk.os")
		empty[0].Version = ""
		act := func(computer string, images ...machine.InstallImage) machine.Command {
			return cmd(operator, machine.Install{Computer: computer, Images: images})
		}
		refusedAll(t, m, machine.Invalid, act("host"), act("other", imageOf("disk.os")...), installs(operator, "card.nic"),
			installs(operator, "disk.os", "disk.os"), installs(operator, "disk.os", "disk.other"), act("host", long...),
			act("host", empty...), installs(operator, "disk.os", "other.os"))
		refusedAll(t, m, machine.Unreachable, installs(armBMC, "disk.os"), installs(guest, "disk.os"))
		plain, _ := driven(t, rigOpts{hw: choosingHardware(), hosts: none(machine.OSHonours)})
		refusedAll(t, plain, machine.Invalid, installs(operator, "bios.fw"))
	})
}

// The parts of an image are its install's alone while it runs, and no other part is.
func TestInstallHoldsItsParts(t *testing.T) {
	m, clk := driven(t, installOpts(powered(), nil))
	gpu := flash(bmc, "gpu1", "3", time.Minute)
	write := func(from machine.Source, version string) machine.Command {
		return cmd(from, machine.WriteSlot{Component: "card", Firmware: "nic", Slot: statekey.Pending, Version: version})
	}
	play(t, m, clk, installs(bmc, "disk.os", "card.nic"), gpu)
	refusedBy(t, m, flashes(bmc, image("disk", "loader", "3", time.Minute)), statekey.Applying)
	refusedBy(t, m, write(bmc, "3"), statekey.Applying)
	applied(t, m, write(operator, "4"))
	restoresInto(t, m, installOpts(powered(), nil), "an install and a flash")
	clk.Advance(time.Hour)
	wantCourse(t, m, "at the end", course{statekey.PowerOn, complete, "", "2", "1", "1 +4", "1.0"})
	wantValue(t, m, gpuStaged, "3", "at the end")
}

// An install runs in any mode of the parts, and its resets count for a choice as any do. Whether the computer may run what it
// then holds is judged as the install, or what cut it, starts it.
func TestInstallAndMode(t *testing.T) {
	const mode, on = "card.mode.active", statekey.PowerOn
	halted := []any{made("Plain"), hostOn, time.Hour}
	written := course{on, statekey.BootNone, mode, "2", "2", "1 +2", "2"}
	booted := course{on, complete, "", "2", "2", "1 +2", "2"}
	for _, c := range []struct {
		name   string
		state  map[statekey.Key]machine.Value
		by     []string // the resets that realise the mode
		before []any
		cut    []any // what comes in the middle of the install
		want   course
	}{
		{"of a computer that its mode halts", standby(), nil, halted, nil, written},
		{"of one that is off, in a mode that would halt it", standby(), nil, []any{made("Plain")}, nil, written},
		{"whose first reset brings the mode that halts it", powered(), []string{"host-reset"}, []any{chose("Plain")}, nil,
			written},
		{"whose last reset brings it", powered(), []string{"host-reset", "host-reset"}, []any{chose("Plain")}, nil, written},
		{"whose first reset ends the mode that halts it", standby(), []string{"host-reset"}, append(halted, chose("Smart")), nil,
			booted},
		{"whose last reset ends it", standby(), []string{"host-reset", "host-reset"}, append(halted, chose("Smart")), nil,
			booted},
		{"cut by a reset, in the mode that halts it", standby(), nil, halted, []any{hostCycle(bmc, machine.HostReset)},
			course{on, statekey.BootNone, mode, "gone", "1", "1", "1.0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := installOpts(c.state, nil)
			if c.by != nil {
				o.hw.Components["card"].Choices["mode"] = platform.Choice{Values: []string{"Smart", "Plain"}, RealisedBy: c.by}
			}
			m, clk := driven(t, o)
			play(t, m, clk, c.before...)
			play(t, m, clk, arrives, installTime-1)
			wantCourse(t, m, "just before the end", course{on, installState, "install", "1 <2", "1 <2", "1 <2", "1.0 <2"})
			restoresInto(t, m, o, "a save in the install")
			next, later := driven(t, o)
			mustRestore(t, next, saved(t, m))
			for what, r := range map[string]struct {
				m   machine.Machine
				clk *clock.Driven
			}{"at the end": {m, clk}, "restored, at the end": {next, later}} {
				play(t, r.m, r.clk, c.cut...)
				play(t, r.m, r.clk, time.Hour)
				wantCourse(t, r.m, what, c.want)
			}
		})
	}
}

func TestInstallOfBackend(t *testing.T) {
	start, kill := backend.Start, backend.Kill
	t.Run("it is killed for the install, and started after", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, arrives, nmi)
		refusedBy(t, m, handed(1), "stale-start")
		clk.Advance(installTime)
		applied(t, m, nmi, handed(2))
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(backend.NMI, 2))
		wantBoot(t, m, complete, "handed over")
	})
	t.Run("one that the mode keeps from running is not started after", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, made("Plain"), arrives)
		clk.Advance(installTime)
		wantValue(t, m, hostStopped, "card.mode.active", "after the install")
		applied(t, m, made("Smart"), hostCycle(bmc, machine.HostReset), nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(kill, 1), anOrder(start, 2), anOrder(backend.NMI, 2))
	})
	t.Run("one attached meanwhile has nothing to run", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		applied(t, m, arrives)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		clk.Advance(installTime)
		applied(t, m, nmi)
		wantOrders(t, b, anOrder(start, 1), anOrder(backend.NMI, 1))
	})
	t.Run("one that was cut has nothing to boot, whatever its firmware says", func(t *testing.T) {
		m, clk := driven(t, installOpts(powered(), nil))
		b := machinetest.NewBackend()
		applied(t, m, arrives, hostCycle(bmc, machine.HostReset))
		attachTo(t, m, "host", b)
		wantOrders(t, b, bootOf(1, 0, backend.Boot{Nothing: true}))
		applied(t, m, handed(1))
		wantBoot(t, m, noBoot, "handed over")
		refusedBy(t, m, handed(1), "boot-settled")
		clk.Advance(time.Hour)
		wantBoot(t, m, noBoot, "an hour on")
	})
	t.Run("a hold for the BIOS ends as the image arrives, and the boot after it holds anew", func(t *testing.T) {
		m, clk := driven(t, installOpts(standby(), nil))
		a := asker{make(chan uint64, 8)}
		if err := m.AttachBIOS("host", a); err != nil {
			t.Fatal(err)
		}
		applied(t, m, hostOn)
		ask := a.next(t)
		applied(t, m, arrives)
		refusedBy(t, m, answer(ask, machine.Boot{}), "stale-ask")
		wantValue(t, m, hostStopped, "install", "in the hold")
		clk.Advance(installTime)
		applied(t, m, answer(a.next(t), machine.Boot{}))
		wantBoot(t, m, cpuInit, "once the BIOS let it start")
	})
}

func TestInstallState(t *testing.T) {
	const second = time.Second
	o := func() rigOpts { return installOpts(powered(), slow) }
	at := func(t testing.TB, state map[statekey.Key]machine.Value, steps ...any) []byte {
		m, clk := driven(t, installOpts(state, slow))
		play(t, m, clk, steps...)
		return saved(t, m)
	}
	whole := course{statekey.PowerOn, complete, "", "2", "2", "1 +2", "2"}
	t.Run("a computer that nothing else keeps from running is saved in one too", func(t *testing.T) {
		o := installOpts(powered(), nil)
		h := o.hw.Hosts["host"]
		h.StartsWhile = ""
		o.hw.Hosts["host"] = h
		m, clk := driven(t, o)
		play(t, m, clk, arrives, time.Minute)
		wantValue(t, m, hostStopped, "install", "in the install")
		restoresInto(t, m, o, "a save in the install")
	})
	t.Run("a part whose version nobody knows is one that boots", func(t *testing.T) {
		o := installOpts(standby(), nil)
		delete(o.state, "disk.os.active")
		m, clk := driven(t, o)
		play(t, m, clk, hostOn, time.Hour)
		wantValue(t, m, hostBoot, complete, "after the start")
	})
	t.Run("a snapshot taken during it goes on from there", func(t *testing.T) {
		for what, c := range map[string]struct {
			blob []byte
			left time.Duration // of the install and what is before it
		}{
			"in the reset that begins it": {at(t, powered(), arrives, second), second + installTime},
			"in the start that begins it": {at(t, standby(), arrives, second), 4*second + installTime},
			"in the reset of a computer that a mode halts": {at(t, standby(), made("Plain"), hostOn, time.Hour, arrives,
				second, made("Smart")), second + installTime},
			"in it": {at(t, powered(), arrives, 2*second+time.Minute), installTime - time.Minute},
		} {
			m, clk := driven(t, o())
			b := machinetest.NewBackend()
			attachTo(t, m, "host", b)
			mustRestore(t, m, c.blob)
			if again := saved(t, m); !bytes.Contains(again, []byte(`"disk.os.applying"`)) {
				t.Errorf("%s: saved again it holds no image", what)
			}
			clk.Advance(c.left - 1)
			wantValue(t, m, hostStopped, "install", what+", just before the end")
			clk.Advance(1)
			wantNo(t, m, hostStopped)
			clk.Advance(2 * second)
			applied(t, m, nmi)
			clk.Advance(time.Hour)
			o := b.Orders(t, 4)
			if ops := []backend.Op{o[0].Op, o[1].Op, o[2].Op, o[3].Op}; !slices.Equal(ops,
				[]backend.Op{backend.Start, backend.Kill, backend.Start, backend.NMI}) {
				t.Errorf("%s: the backend got %v", what, ops)
			}
			whole := whole
			whole.boot = memInit // where a backend's guest hands over
			wantCourse(t, m, what+", at the end", whole)
		}
	})
	t.Run("as a power-off takes it", func(t *testing.T) {
		m, clk := driven(t, o())
		mustRestore(t, m, at(t, powered(), arrives, time.Minute, hostOff))
		clk.Advance(3 * second)
		wantCourse(t, m, "off", course{statekey.PowerOff, statekey.BootNone, "", "gone", "1", "1", "1.0"})
	})
	blob := at(t, powered(), arrives, time.Minute)
	begins := at(t, powered(), arrives, second)
	goingOff := at(t, powered(), arrives, time.Minute, hostOff)
	text := func(v map[string]any, k statekey.Key, text string) {
		stateOf(v)[k.String()] = map[string]any{"text": text, "validity": "valid"}
	}
	for what, c := range map[string]struct {
		blob []byte
		edit func(v map[string]any)
	}{
		"no end":   {blob, func(v map[string]any) { v["scheduled"] = []any{} }},
		"two ends": {blob, func(v map[string]any) { v["scheduled"] = append(v["scheduled"].([]any), transition(v)) }},
		"an end past an hour": {blob, func(v map[string]any) {
			transition(v)["due"] = stampAt(epoch.Add(time.Minute + time.Hour + 1))
		}},
		"an end of a part":    {blob, func(v map[string]any) { transition(v)["target"] = "disk" }},
		"an end with no halt": {blob, func(v map[string]any) { delete(stateOf(v), hostStopped.String()) }},
		"an end with no halt, of a booted computer": {blob, func(v map[string]any) {
			delete(stateOf(v), hostStopped.String())
			text(v, hostBoot, complete)
		}},
		"an end of an apply that is none": {blob, func(v map[string]any) {
			due := endOf(v)
			due["target"], due["event"] = "gpu1", "apply-done"
			v["scheduled"] = append(v["scheduled"].([]any), due)
		}},
		"a halt by the mode": {blob, func(v map[string]any) { text(v, hostStopped, "card.mode.active") }},
		"a halt by a mode, and no boot": {blob, func(v map[string]any) {
			text(v, hostStopped, "card.mode.active")
			text(v, hostBoot, statekey.BootNone)
		}},
		"another boot progress":    {blob, func(v map[string]any) { text(v, hostBoot, statekey.BootNone) }},
		"no power":                 {blob, func(v map[string]any) { text(v, hostPower, statekey.PowerOff) }},
		"a part that is dark":      {blob, func(v map[string]any) { text(v, "f:disk.dark", "") }},
		"a version that waits too": {blob, func(v map[string]any) { text(v, "card.nic.pending", "3") }},
		"a part of another":        {blob, func(v map[string]any) { text(v, "other.os.applying", "3") }},
		"an end in a power-off": {goingOff, func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), endOf(v))
		}},
		"a power-off of a new boot": {goingOff, func(v map[string]any) { text(v, hostBoot, complete) }},
		"an image that waits for nothing": {begins, func(v map[string]any) {
			v["scheduled"] = []any{}
			text(v, hostBoot, complete)
		}},
		"an image that waits for a DC cycle": {begins, func(v map[string]any) {
			transition(v)["event"] = "dc-cycle"
			text(v, hostPower, statekey.PowerOff)
		}},
	} {
		m, _ := driven(t, o())
		if err := m.Restore(bytes.NewReader(mutate(t, c.blob, c.edit))); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("%s: Restore = %v, want ErrSnapshot", what, err)
		}
	}
	t.Run("a hardware with no install has none", func(t *testing.T) {
		o := o()
		h := o.hw.Hosts["host"]
		h.Install = nil
		o.hw.Hosts["host"] = h
		m, _ := driven(t, o)
		for _, b := range [][]byte{blob, begins} {
			if err := m.Restore(bytes.NewReader(b)); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("Restore = %v, want ErrSnapshot", err)
			}
		}
		o.state = with(with(o.state, hostStopped, "install"), hostBoot, installState)
		tryNew(t, "a halt by it", machine.Config{SKU: "rig", Hardware: o.hw, State: o.state, Hosts: o.hosts}, false)
	})
	t.Run("no machine starts in one", func(t *testing.T) {
		o := o()
		o.state = with(with(o.state, hostStopped, "install"), hostBoot, installState)
		tryNew(t, "a halt with no end", machine.Config{SKU: "rig", Hardware: o.hw, State: o.state, Hosts: o.hosts}, false)
	})
	t.Run("a hardware that states an install and no mode is halted by no other word", func(t *testing.T) {
		o := installOpts(standby(), nil)
		h := o.hw.Hosts["host"]
		h.StartsWhile = ""
		o.hw.Hosts["host"] = h
		m, clk := driven(t, o)
		play(t, m, clk, made("Plain"), arrives, installTime)
		wantBoot(t, m, cpuInit, "after the install")
		o.state = with(powered(), hostStopped, "")
		o.state[hostBoot] = valid(statekey.BootNone)
		tryNew(t, "a halt by nothing", machine.Config{SKU: "rig", Hardware: o.hw, State: o.state, Hosts: o.hosts}, false)
	})
}

// endOf is an end of an install of the host, a second from the snapshot v.
func endOf(v map[string]any) map[string]any {
	now, err := time.Parse(time.RFC3339Nano, v["now"].(string))
	if err != nil {
		panic(err)
	}
	return map[string]any{"due": stampAt(now.Add(time.Second)), "target": "host", "event": "install"}
}

// FuzzRestoreInstall holds, for any bytes, that a machine that an image installs either refuses them and stays as it was, or
// restores a state that saves again unchanged, and that comes to rest with its computer halted by no install.
func FuzzRestoreInstall(f *testing.F) {
	for _, steps := range [][]any{{arrives}, {arrives, time.Minute}, {arrives, time.Minute, hostOff},
		{hostOff, time.Hour, arrives}, {arrives, time.Hour}, {chose("Plain"), arrives, time.Minute},
		{made("Plain"), arrives, time.Minute}} {
		m, clk := driven(f, installOpts(powered(), slow))
		play(f, m, clk, steps...)
		blob := saved(f, m)
		f.Add(blob)
		f.Add(mutate(f, blob, func(v map[string]any) { v["scheduled"] = append(v["scheduled"].([]any), endOf(v)) }))
		f.Add(mutate(f, blob, func(v map[string]any) { v["scheduled"] = []any{endOf(v)} }))
		f.Add(mutate(f, blob, func(v map[string]any) { delete(stateOf(v), hostStopped.String()) }))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := driven(t, installOpts(powered(), slow))
		before, seq := saved(t, m), m.View().Seq()
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			refused(t, m, err, before, seq, sentinels...)
			return
		}
		once := saved(t, m)
		again, _ := driven(t, installOpts(powered(), slow))
		mustRestore(t, again, once)
		if twice := saved(t, again); !bytes.Equal(twice, once) {
			t.Fatalf("saved, restored and saved again it changed:\n%s\n%s", once, twice)
		}
		clk.Advance(3 * time.Hour)
		if v, _ := m.View().Value(hostStopped); v.Text == statekey.Installing {
			t.Error("an install that never ends")
		}
		for _, k := range []statekey.Key{"disk.os.applying", "disk.loader.applying", "card.nic.applying"} {
			if v, held := m.View().Value(k); held {
				t.Errorf("%s holds %q with nothing to end it", k, v.Text)
			}
		}
	})
}
