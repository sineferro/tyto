// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

const (
	cpuInit  = "PrimaryProcessorInitializationStarted"
	memInit  = "MemoryInitializationStarted"
	complete = "SystemHardwareInitializationComplete"
	noBoot   = "SetupEntered"
)

var (
	// post is a POST sequence of three states: two seconds, three seconds, then boot complete.
	post = []machine.Step{{State: cpuInit, For: 2 * time.Second}, {State: memInit, For: 3 * time.Second},
		{State: complete}}

	bootTarget  = statekey.Region("host", statekey.BootTarget)
	bootMode    = statekey.Region("host", statekey.BootMode)
	bootNext    = statekey.Region("host", statekey.BootNext)
	bootEnabled = statekey.Region("host", statekey.BootEnabled)
	bootKeys    = []statekey.Key{bootTarget, bootMode, bootNext, bootEnabled}

	quietStaged  = statekey.Staged("host", "QuietBoot")
	quietApplied = statekey.Setting("host", "QuietBoot")

	guest       = machine.Source{Kind: machine.Computer, ID: "host"}
	shutdown    = cmd(bmc, machine.Power{Computer: "host", Op: machine.Shutdown})
	restart     = cmd(bmc, machine.Power{Computer: "host", Op: machine.Restart})
	nmi         = cmd(bmc, machine.Power{Computer: "host", Op: machine.NMI})
	stageQuiet  = cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"QuietBoot": "Disabled"}})
	guestOff    = cmd(guest, machine.Power{Computer: "host", Op: machine.Off})
	guestReset  = cmd(guest, machine.Reset{Target: "host", Class: machine.HostReset})
	shutdownFor = 30 * time.Second
	delayFor    = 7 * time.Second
)

// none is the rig's host run by timers and canned progress, its OS answering graceful requests by os.
func none(os machine.Response) map[string]machine.Host {
	return map[string]machine.Host{"host": {Post: post, Complete: complete, NoBoot: noBoot, OS: os, Shutdown: shutdownFor,
		Delay: delayFor}}
}

func bootReq(target, next string, continuous bool) machine.Command {
	return cmd(bmc, machine.Boot{Computer: "host", Target: target, Mode: "UEFI", Next: next, Continuous: continuous})
}

func progress(state string) machine.Command {
	return cmd(guest, machine.Progress{Computer: "host", State: state})
}

// booted powers the host on and lets POST run to its end, then powers it off: one machine boot.
func booted(t testing.TB, m machine.Machine, clk *clock.Driven) {
	t.Helper()
	mustDo(t, m, hostOn, machine.Applied)
	clk.Advance(time.Hour)
	if v := read(m.View(), hostBoot); v[hostBoot] != valid(complete) {
		t.Fatalf("boot progress %+v after an hour, want boot complete", v)
	}
	mustDo(t, m, hostOff, machine.Applied)
}

// The computer with host backend none walks its POST sequence from power-on to boot complete, on the machine's
// schedule.
func TestPost(t *testing.T) {
	t.Run("T-MODEL-022", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: 5 * time.Second}},
			hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		for _, s := range []struct {
			step        time.Duration
			power, boot string
		}{
			{0, statekey.PoweringOn, statekey.BootNone},
			{5*time.Second - time.Nanosecond, statekey.PoweringOn, statekey.BootNone},
			{time.Nanosecond, statekey.PowerOn, cpuInit},
		} {
			clk.Advance(s.step)
			want := map[statekey.Key]machine.Value{hostPower: valid(s.power), hostBoot: valid(s.boot)}
			if got := read(m.View(), hostPower, hostBoot); !maps.Equal(got, want) {
				t.Errorf("at %v %+v, want %+v", clk.Now().Sub(epoch), got, want)
			}
		}
		t.Run("with no transition time the power-on is never seen in progress", func(t *testing.T) {
			m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			mustDo(t, m, hostOn, machine.Applied)
			for _, b := range allBatches(t, m) {
				for _, e := range b.Events {
					if e.Key == hostPower && e.Value.Text == statekey.PoweringOn {
						t.Errorf("batch %+v shows the power-on in progress", b.Cause)
					}
				}
			}
			wantValue(t, m, hostPower, statekey.PowerOn, "at once")
		})
	})
	t.Run("T-MODEL-208", func(t *testing.T) {
		walk := []struct {
			at          time.Duration
			power, boot string
			override    bool
		}{
			{0, statekey.PoweringOn, statekey.BootNone, true},
			{time.Second - time.Nanosecond, statekey.PoweringOn, statekey.BootNone, true},
			{time.Second, statekey.PowerOn, cpuInit, true},
			{3*time.Second - time.Nanosecond, statekey.PowerOn, cpuInit, true},
			{3 * time.Second, statekey.PowerOn, memInit, true},
			{6*time.Second - time.Nanosecond, statekey.PowerOn, memInit, true},
			{6 * time.Second, statekey.PowerOn, complete, false},
			{time.Hour, statekey.PowerOn, complete, false},
		}
		onFor := map[string]machine.Delays{"host": {On: time.Second}}
		m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
		applied(t, m, bootReq("Pxe", "", false), hostOn)
		for _, s := range walk {
			clk.Advance(epoch.Add(s.at).Sub(clk.Now()))
			got := read(m.View(), hostPower, hostBoot, bootTarget)
			_, has := got[bootTarget]
			if got[hostPower] != valid(s.power) || got[hostBoot] != valid(s.boot) || has != s.override {
				t.Errorf("at %v %+v, want power %s, boot progress %s, override held %v", s.at, got, s.power, s.boot,
					s.override)
			}
		}
		t.Run("the override goes in the batch that reaches boot complete, as the computer's progress", func(t *testing.T) {
			var done *machine.Batch
			for _, b := range allBatches(t, m) {
				if slices.Contains(changes(b), set(hostBoot, complete)) {
					done = &b
				}
			}
			if done == nil {
				t.Fatal("no batch reached boot complete")
			}
			if !done.At.Equal(epoch.Add(6*time.Second)) || done.Cause != progress(complete) {
				t.Errorf("boot complete at %v caused by %+v, want at 6s by the computer's progress", done.At, done.Cause)
			}
			holds(t, *done, machine.Change{Key: bootTarget, Gone: true}, machine.Change{Key: bootEnabled, Gone: true})
		})
		t.Run("one clock step over the whole sequence takes each state at its own time", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
			mustDo(t, m, hostOn, machine.Applied)
			clk.Advance(time.Hour)
			type step struct {
				at   time.Duration
				boot string
			}
			var got []step
			for _, b := range allBatches(t, m) {
				for _, e := range b.Events {
					if e.Key == hostBoot {
						got = append(got, step{b.At.Sub(epoch), e.Value.Text})
					}
				}
			}
			want := []step{{time.Second, cpuInit}, {3 * time.Second, memInit}, {6 * time.Second, complete}}
			if !slices.Equal(got, want) {
				t.Errorf("boot progress %v, want %v", got, want)
			}
		})
		t.Run("power taken away part way through POST stops it, and nothing of it fires later", func(t *testing.T) {
			for name, stop := range map[string]machine.Command{"power-off": hostOff, "AC loss": feedOff,
				"host reset": reset(bmc, machine.HostReset)} {
				t.Run(name, func(t *testing.T) {
					m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
					applied(t, m, bootReq("Pxe", "", false), hostOn)
					clk.Advance(2 * time.Second)
					mustDo(t, m, stop, machine.Applied)
					seq := m.View().Seq()
					got := read(m.View(), hostBoot, bootTarget)
					if name == "host reset" {
						if got[hostBoot] != valid(cpuInit) || got[bootTarget] != valid("Pxe") {
							t.Errorf("after a host reset %+v, want POST from its start and the override kept", got)
						}
						return
					}
					clk.Advance(time.Hour)
					nothingPublished(t, m, seq, "a POST that lost its power")
					if got[hostBoot] != valid(statekey.BootNone) || got[bootTarget] != valid("Pxe") {
						t.Errorf("after %s %+v, want no boot progress and the override kept", name, got)
					}
				})
			}
		})
	})
	t.Run("a state held for no time is passed through in the same batch", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: map[string]machine.Host{"host": {OS: machine.OSIgnores,
			Post: []machine.Step{{State: cpuInit}, {State: memInit, For: time.Second}, {State: complete}}, Complete: complete}}})
		mustDo(t, m, hostOn, machine.Applied)
		wantValue(t, m, hostBoot, memInit, "at power-on, past the state held for no time")
		clk.Advance(time.Second)
		wantValue(t, m, hostBoot, complete, "after a second")
	})
	t.Run("boot progress is the machine's to report: no one commands it", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		for _, from := range []machine.Source{guest, bmc, operator} {
			mustDo(t, m, cmd(from, machine.Progress{Computer: "host", State: complete}), machine.Invalid)
		}
		nothingPublished(t, m, 0, "a commanded boot progress")
	})
	t.Run("a power-off in progress stops POST at once, and a save taken then restores", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		o := rigOpts{clk: clk, state: standby(), hosts: none(machine.OSHonours),
			delays: map[string]machine.Delays{"host": {Off: time.Hour}}}
		m := build(t, o)
		applied(t, m, hostOn, shutdown, hostOff)
		clk.Advance(time.Minute)
		v := read(m.View(), hostPower, hostBoot)
		if v[hostPower] != valid(statekey.PoweringOff) || v[hostBoot] != valid(cpuInit) {
			t.Errorf("powering off %+v, want POST held where the power-off found it", v)
		}
		o.clk = clock.NewDriven(epoch)
		restoresInto(t, m, o, "a save while powering off mid-POST does not restore")
	})
	t.Run("every way to power on starts POST", func(t *testing.T) {
		t.Run("a power restore policy, through the cascade", func(t *testing.T) {
			hw := rigHardware()
			ch := hw.Statechart["host"]
			ch.ParentEvents["ac-restore"] = "power-on"
			ch.Guards = nil
			hw.Statechart["host"] = ch
			clk := clock.NewDriven(epoch)
			m := build(t, rigOpts{hw: hw, clk: clk, state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, bootReq("Pxe", "", false), feedOff, feedOn)
			if v := read(m.View(), hostPower, hostBoot); v[hostPower] != valid(statekey.PowerOn) ||
				v[hostBoot] != valid(cpuInit) {
				t.Fatalf("after AC restore %+v, want on and in POST", v)
			}
			clk.Advance(2*time.Second - time.Nanosecond)
			if v := read(m.View(), hostBoot); v[hostBoot] != valid(cpuInit) {
				t.Errorf("boot progress %+v before its first state's time, want %s", v, cpuInit)
			}
			clk.Advance(time.Hour)
			if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(complete) || len(v) != 1 {
				t.Errorf("an hour on %+v, want boot complete and the override consumed", v)
			}
		})
		t.Run("a machine may not start On part way through POST with no step to take", func(t *testing.T) {
			for _, boot := range []string{statekey.BootNone, memInit, canary} {
				tryNew(t, "on and at "+boot, machine.Config{SKU: "rig", Hardware: rigHardware(),
					State: with(powered(), hostBoot, boot), Hosts: none(machine.OSHonours)}, false)
			}
			tryNew(t, "no POST at any progress", machine.Config{SKU: "rig", Hardware: rigHardware(),
				State: with(powered(), hostBoot, memInit), Hosts: map[string]machine.Host{"host": {OS: machine.OSIgnores}}}, true)
		})
	})
	t.Run("of one computer's transitions due at one instant, the POST step comes before the OS's", func(t *testing.T) {
		want := []string{"boot-progress", "shutdown"}
		for _, in := range [][]string{{"shutdown", "boot-progress"}, {"boot-progress", "shutdown"}} {
			if got := machine.Order(in); !slices.Equal(got, want) {
				t.Errorf("Order(%v) = %v, want %v", in, got, want)
			}
		}
		if got := machine.Order([]string{"restart", "boot-progress"}); !slices.Equal(got, []string{"boot-progress",
			"restart"}) {
			t.Errorf("Order = %v, want the POST step first", got)
		}
	})
	t.Run("a computer with no host backend has no POST", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby()})
		mustDo(t, m, hostOn, machine.Applied)
		clk.Advance(time.Hour)
		wantValue(t, m, hostBoot, statekey.BootNone, "with no host backend")
	})
}

// The boot request is in the computer's mailbox: a one-time request is consumed at boot complete, a continuous
// one never.
func TestBootRequest(t *testing.T) {
	t.Run("T-MODEL-023", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, bootReq("UefiBootNext", "Boot0003", false), machine.Applied)
		want := map[statekey.Key]machine.Value{bootTarget: valid("UefiBootNext"), bootMode: valid("UEFI"),
			bootNext: valid("Boot0003"), bootEnabled: valid(statekey.Once)}
		if got := read(m.View(), bootKeys...); !maps.Equal(got, want) {
			t.Errorf("the request reads %+v, want %+v", got, want)
		}
		booted(t, m, clk)
		want = map[statekey.Key]machine.Value{bootMode: valid("UEFI")}
		if got := read(m.View(), bootKeys...); !maps.Equal(got, want) {
			t.Errorf("after one boot %+v, want only the mode left", got)
		}
		mustDo(t, m, bootReq("Pxe", "", true), machine.Applied)
		want = map[statekey.Key]machine.Value{bootTarget: valid("Pxe"), bootMode: valid("UEFI"),
			bootEnabled: valid(statekey.Continuous)}
		for n := range 2 {
			booted(t, m, clk)
			if got := read(m.View(), bootKeys...); !maps.Equal(got, want) {
				t.Errorf("after boot %d %+v, want the continuous request kept %+v", n+1, got, want)
			}
		}
	})
	t.Run("an empty target clears the request", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, bootReq("Pxe", "Boot0001", true),
			cmd(bmc, machine.Boot{Computer: "host", Next: "Boot0001", Continuous: true}))
		if got := read(m.View(), bootKeys...); len(got) != 0 {
			t.Errorf("after clearing %+v, want nothing", got)
		}
	})
	t.Run("an empty mode clears the mode", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, bootReq("Pxe", "", true), cmd(bmc, machine.Boot{Computer: "host", Target: "Pxe", Continuous: true}))
		if got := read(m.View(), bootMode, bootTarget); len(got) != 1 {
			t.Errorf("%+v, want the target and no mode", got)
		}
	})
	t.Run("only a controller wired to the computer, or the operator, writes it", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff()})
		write := machine.Boot{Computer: "host", Target: "Pxe"}
		mustDo(t, m, cmd(armBMC, write), machine.Unreachable)
		mustDo(t, m, cmd(guest, write), machine.Unreachable)
		nothingPublished(t, m, 0, "an unreachable boot request")
		applied(t, m, cmd(operator, write), cmd(armBMC, machine.Boot{Computer: "arm", Target: "Pxe"}))
	})
	t.Run("a request to no computer, or too long to keep, is invalid", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		long := string(make([]byte, 5<<10))
		for _, b := range []machine.Boot{{Computer: "gpu1", Target: "Pxe"}, {Computer: "nohost", Target: "Pxe"},
			{Computer: "host", Target: long}, {Computer: "host", Target: "Pxe", Mode: long},
			{Computer: "host", Target: "Pxe", Next: long}, {Computer: "host", Target: "\xff"}} {
			mustDo(t, m, cmd(bmc, b), machine.Invalid)
		}
		nothingPublished(t, m, 0, "an invalid boot request")
	})
}

// A graceful request asks the OS, which honours it after its shutdown time, ignores it, or delays it.
func TestOSResponse(t *testing.T) {
	t.Run("T-MODEL-206", func(t *testing.T) {
		for _, c := range []struct {
			os    machine.Response
			after time.Duration
		}{{machine.OSHonours, shutdownFor}, {machine.OSDelays, delayFor}} {
			t.Run(string(c.os), func(t *testing.T) {
				m, clk := driven(t, rigOpts{hosts: none(c.os)})
				mustDo(t, m, shutdown, machine.Applied)
				clk.Advance(c.after - time.Nanosecond)
				wantValue(t, m, hostPower, statekey.PowerOn, "before the OS's time")
				seq := m.View().Seq()
				clk.Advance(time.Nanosecond)
				wantValue(t, m, hostPower, statekey.PowerOff, "at the OS's time")
				b := since(t, m, seq)
				if len(b) != 1 || b[0].Cause != guestOff || !b[0].At.Equal(epoch.Add(c.after)) {
					t.Errorf("batches %+v, want one off at %v by the computer itself", b, c.after)
				}
			})
		}
		t.Run(string(machine.OSIgnores), func(t *testing.T) {
			m, clk := driven(t, rigOpts{hosts: none(machine.OSIgnores)})
			mustDo(t, m, shutdown, machine.Applied)
			clk.Advance(time.Hour)
			nothingPublished(t, m, 0, "an ignored shutdown")
			mustDo(t, m, hostOff, machine.Applied)
			wantValue(t, m, hostPower, statekey.PowerOff, "after ForceOff")
		})
	})
	t.Run("an OS that delays by no time acts at once, within the request", func(t *testing.T) {
		m := build(t, rigOpts{hosts: map[string]machine.Host{"host": {Post: post, Complete: complete, OS: machine.OSDelays,
			Shutdown: shutdownFor}}})
		mustDo(t, m, shutdown, machine.Applied)
		b := allBatches(t, m)
		if len(b) != 1 || b[0].Cause != shutdown || !slices.Contains(changes(b[0]), set(hostPower, statekey.PowerOff)) {
			t.Errorf("batches %+v, want the shutdown's own, turning the host off", b)
		}
	})
	t.Run("a restart the OS honours is a host reset at its time, and POST runs again", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours), delays: map[string]machine.Delays{"host": {
			Resets: map[machine.ResetClass]time.Duration{machine.DCCycle: time.Hour}}}})
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "bios", Firmware: "fw", Slot: statekey.Pending,
			Version: "2.0"}), machine.Applied)
		mustDo(t, m, restart, machine.Applied)
		seq := m.View().Seq()
		clk.Advance(shutdownFor)
		b := since(t, m, seq)
		if len(b) != 1 || b[0].Cause != guestReset {
			t.Fatalf("batches %+v, want one host reset by the computer itself", b)
		}
		holds(t, b[0], set(bioActive, "2.0"), set(hostBoot, cpuInit))
		wantValue(t, m, hostPower, statekey.PowerOn, "a restart is a host reset")
		t.Run("and one it ignores is nothing", func(t *testing.T) {
			m, clk := driven(t, rigOpts{hosts: none(machine.OSIgnores)})
			mustDo(t, m, restart, machine.Applied)
			clk.Advance(time.Hour)
			nothingPublished(t, m, 0, "an ignored restart")
		})
	})
	t.Run("a request the OS has not yet acted on dies with the power", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		applied(t, m, shutdown, hostOff, hostOn)
		clk.Advance(time.Hour)
		v := read(m.View(), hostPower, hostBoot)
		if v[hostPower] != valid(statekey.PowerOn) || v[hostBoot] != valid(complete) {
			t.Errorf("host %+v, want on and booted: the old shutdown must not fire", v)
		}
	})
	t.Run("a second request while one is pending changes nothing", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, shutdown, machine.Applied)
		clk.Advance(shutdownFor / 2)
		mustDo(t, m, restart, machine.Applied)
		restoresInto(t, m, rigOpts{hosts: none(machine.OSHonours)}, "a save with the request in hand does not restore")
		clk.Advance(shutdownFor / 2)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the first request's time")
		m = build(t, rigOpts{clk: clk, hosts: none(machine.OSHonours)})
		mustDo(t, m, restart, machine.Applied)
		clk.Advance(shutdownFor / 2)
		mustDo(t, m, shutdown, machine.Applied)
		restoresInto(t, m, rigOpts{hosts: none(machine.OSHonours)}, "a save with the request in hand does not restore")
		clk.Advance(shutdownFor / 2)
		if v := read(m.View(), hostPower, hostBoot); v[hostPower] != valid(statekey.PowerOn) || v[hostBoot] != valid(cpuInit) {
			t.Errorf("host %+v, want restarted at the first request's time, not off", v)
		}
	})
	t.Run("a graceful request to a computer off or mid-transition", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: time.Second}},
			hosts: none(machine.OSHonours)})
		mustDo(t, m, shutdown, machine.Applied)
		nothingPublished(t, m, 0, "a shutdown of a computer that is off")
		mustDo(t, m, hostOn, machine.Applied)
		refusedBy(t, m, shutdown, "transition")
		refusedBy(t, m, restart, "transition")
		clk.Advance(time.Second + shutdownFor + time.Minute)
		wantValue(t, m, hostPower, statekey.PowerOn, "the shutdown asked while it was off must not act later")
	})
	t.Run("a graceful request before boot complete is applied with no effect", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		seq := m.View().Seq()
		applied(t, m, shutdown, restart)
		nothingPublished(t, m, seq, "a graceful request during POST")
		clk.Advance(time.Hour)
		if v := read(m.View(), hostPower, hostBoot); v[hostPower] != valid(statekey.PowerOn) ||
			v[hostBoot] != valid(complete) {
			t.Errorf("host %+v, want on and booted: the request during POST must not act", v)
		}
		mustDo(t, m, shutdown, machine.Applied)
		clk.Advance(shutdownFor)
		wantValue(t, m, hostPower, statekey.PowerOff, "once booted the OS honours it")
	})
	t.Run("a computer with no host backend has no OS to ask", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, shutdown, machine.Invalid)
		mustDo(t, m, restart, machine.Invalid)
		nothingPublished(t, m, 0, "a graceful request with no OS")
		m = build(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(armBMC, machine.Power{Computer: "host", Op: machine.Shutdown}), machine.Unreachable)
	})
}

func TestNMI(t *testing.T) {
	t.Run("T-MODEL-207", func(t *testing.T) {
		m := build(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, bootReq("Pxe", "", false), machine.Applied)
		seq := m.View().Seq()
		before := read(m.View(), slices.Concat(mapPw(rigParts), bootKeys, []statekey.Key{hostBoot})...)
		mustDo(t, m, nmi, machine.Applied)
		nothingPublished(t, m, seq, "an NMI")
		if after := read(m.View(), slices.Concat(mapPw(rigParts), bootKeys, []statekey.Key{hostBoot})...); !maps.Equal(after,
			before) {
			t.Errorf("after an NMI %+v, want %+v", after, before)
		}
	})
	t.Run("an NMI from outside the computer's wiring is unreachable", func(t *testing.T) {
		m := build(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(armBMC, machine.Power{Computer: "host", Op: machine.NMI}), machine.Unreachable)
		mustDo(t, m, cmd(bmc, machine.Power{Computer: "gpu1", Op: machine.NMI}), machine.Invalid)
	})
}

// Settings staged for the computer apply when POST enters its first state, and not before.
func TestStage(t *testing.T) {
	t.Run("staged settings wait for POST, then apply at its first state", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: time.Second}},
			hosts: none(machine.OSHonours)})
		applied(t, m, stageQuiet, hostOn)
		want := map[statekey.Key]machine.Value{quietStaged: valid("Disabled")}
		if got := read(m.View(), quietStaged, quietApplied); !maps.Equal(got, want) {
			t.Errorf("powering on %+v, want %+v", got, want)
		}
		clk.Advance(time.Second)
		want = map[statekey.Key]machine.Value{quietApplied: valid("Disabled"), hostBoot: valid(cpuInit)}
		if got := read(m.View(), quietStaged, quietApplied, hostBoot); !maps.Equal(got, want) {
			t.Errorf("at POST's first state %+v, want %+v", got, want)
		}
	})
	t.Run("several apply in one batch, in the order of their names", func(t *testing.T) {
		for range 20 {
			m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"z": "1", "b": "2", "m": "3"}}),
				machine.Applied)
			mustDo(t, m, hostOn, machine.Applied)
			b := allBatches(t, m)
			var order []string
			for _, e := range b[len(b)-1].Events {
				if c, ok := strings.CutPrefix(e.Key.String(), "host.setting."); ok {
					order = append(order, c)
				}
			}
			if !slices.Equal(order, []string{"b", "m", "z"}) {
				t.Fatalf("applied in the order %v, want by name", order)
			}
		}
	})
	t.Run("a stage now applies at once, the boot mode in the mailbox, staging nothing; a snapshot restores", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Now: true, Settings: map[string]string{"QuietBoot": "Disabled",
			statekey.BootMode: "Legacy"}}), machine.Applied)
		want := map[statekey.Key]machine.Value{quietApplied: valid("Disabled"), bootMode: valid("Legacy")}
		if got := read(m.View(), quietStaged, quietApplied, bootMode, statekey.Staged("host", statekey.BootMode)); !maps.Equal(
			got, want) {
			t.Errorf("staged now %+v, want %+v", got, want)
		}
		restoresInto(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)}, "a stage now does not restore")
		defer machine.SetSettings(2)()
		seq := m.View().Seq()
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Now: true, Settings: map[string]string{"a": "1", "b": "2"}}),
			machine.Invalid)
		nothingPublished(t, m, seq, "a stage now over the limit")
	})
	t.Run("a power-on that never reaches POST leaves them staged", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: map[string]machine.Delays{"host": {On: time.Second}},
			hosts: none(machine.OSHonours)})
		applied(t, m, stageQuiet, hostOn, feedOff, feedOn)
		clk.Advance(time.Hour)
		want := map[statekey.Key]machine.Value{quietStaged: valid("Disabled")}
		if got := read(m.View(), quietStaged, quietApplied); !maps.Equal(got, want) {
			t.Errorf("%+v, want %+v", got, want)
		}
	})
	t.Run("a stage from outside the wiring, or malformed, changes nothing", func(t *testing.T) {
		m := build(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(armBMC, machine.Stage{Computer: "host", Settings: map[string]string{"a": "b"}}),
			machine.Unreachable)
		long := string(make([]byte, 5<<10))
		for _, s := range []machine.Stage{{Computer: "host"}, {Computer: "gpu1", Settings: map[string]string{"a": "b"}},
			{Computer: "host", Settings: map[string]string{"": "b"}}, {Computer: "host", Settings: map[string]string{long: "b"}},
			{Computer: "host", Settings: map[string]string{"a": long}}} {
			mustDo(t, m, cmd(bmc, s), machine.Invalid)
		}
		nothingPublished(t, m, 0, "a refused stage")
	})
	t.Run("a computer holds no more settings than the limit, staged and applied together", func(t *testing.T) {
		defer machine.SetSettings(3)()
		m, clk := driven(t, rigOpts{state: with(standby(), statekey.Setting("host", "a"), "1"),
			hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"b": "2", "c": "3"}}),
			machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"d": "4"}}), machine.Invalid)
		nothingPublished(t, m, seq, "a stage over the limit")
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{"a": "9", "c": "4"}}),
			machine.Applied)
		booted(t, m, clk)
		restoresInto(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)},
			"a full computer's snapshot does not restore")
	})
}

// The settings a computer holds are bounded in bytes too, so whatever it accepts a snapshot can hold; and a
// setting may take any name, a mailbox item's included.
func TestSettingBytes(t *testing.T) {
	t.Run("a stage that would pass the byte budget is invalid; a replaced value counts once", func(t *testing.T) {
		defer machine.SetSettingBytes(10)()
		m := build(t, rigOpts{state: with(standby(), statekey.Setting("host", "a"), "1"), hosts: none(machine.OSHonours)})
		stage := func(name, v string, want machine.Outcome) {
			t.Helper()
			mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{name: v}}), want)
		}
		stage("b", "123", machine.Applied)
		stage("c", "12345", machine.Invalid)
		stage("b", "1234567", machine.Applied)
		stage("b", "12345678", machine.Invalid)
		restoresInto(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)},
			"a computer at its byte budget does not restore")
		over := mutate(t, saved(t, m), func(v map[string]any) {
			entry(v, statekey.Staged("host", "b"))["text"] = "12345678"
		})
		if err := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)}).Restore(
			bytes.NewReader(over)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore over the byte budget = %v, want ErrSnapshot", err)
		}
	})
	t.Run("a setting named as a mailbox item saves and restores", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{statekey.BootEnabled: "x"}}),
			machine.Applied)
		restoresInto(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)}, "it does not restore")
	})
}

// Moot requests realise nothing and leave staged settings staged; the real reset does both.
func TestMootRequests(t *testing.T) {
	stageBios := cmd(operator, machine.WriteSlot{Component: "bios", Firmware: "fw", Slot: statekey.Pending, Version: "2.0"})
	t.Run("T-MODEL-226", func(t *testing.T) {
		t.Run("host on: On is moot, ForceRestart realises", func(t *testing.T) {
			m := build(t, rigOpts{hosts: none(machine.OSHonours)})
			applied(t, m, stageBios, stageQuiet)
			seq := m.View().Seq()
			mustDo(t, m, hostOn, machine.Applied)
			nothingPublished(t, m, seq, "a moot On")
			want := map[statekey.Key]machine.Value{bioActive: valid("1.0"), bioStaged: valid("2.0"),
				quietStaged: valid("Disabled")}
			if got := read(m.View(), bioActive, bioStaged, quietStaged, quietApplied); !maps.Equal(got, want) {
				t.Errorf("after a moot On %+v, want %+v", got, want)
			}
			mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
			oneBatch(t, m, seq, set(bioActive, "2.0"), machine.Change{Key: bioStaged, Gone: true}, set(hostBoot, cpuInit),
				set(quietApplied, "Disabled"), machine.Change{Key: quietStaged, Gone: true})
		})
		t.Run("host off: ForceOff is moot", func(t *testing.T) {
			m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, stageBios, stageQuiet)
			seq := m.View().Seq()
			mustDo(t, m, hostOff, machine.Applied)
			nothingPublished(t, m, seq, "a moot ForceOff")
			want := map[statekey.Key]machine.Value{bioActive: valid("1.0"), bioStaged: valid("2.0"),
				quietStaged: valid("Disabled")}
			if got := read(m.View(), bioActive, bioStaged, quietStaged, quietApplied); !maps.Equal(got, want) {
				t.Errorf("after a moot ForceOff %+v, want %+v", got, want)
			}
		})
	})
}

// What a computer's host backend is configured with must be something it can run.
func TestHostConfig(t *testing.T) {
	good := machine.Host{Post: post, Complete: complete, OS: machine.OSHonours, Shutdown: time.Second}
	for _, c := range []struct {
		name  string
		hosts map[string]machine.Host
		ok    bool
	}{
		{"a POST sequence and an OS that honours", map[string]machine.Host{"host": good}, true},
		{"an OS that delays, by no time", map[string]machine.Host{"host": {Post: post, Complete: complete,
			OS: machine.OSDelays}}, true},
		{"a backend for no computer", map[string]machine.Host{"gpu1": good}, false},
		{"no OS response", map[string]machine.Host{"host": {Post: post, Complete: complete}}, false},
		{"an OS response unknown", map[string]machine.Host{"host": {Post: post, Complete: complete, OS: "sometimes"}}, false},
		{"a negative shutdown time", map[string]machine.Host{"host": {Post: post, Complete: complete, OS: machine.OSHonours,
			Shutdown: -1}}, false},
		{"a negative delay", map[string]machine.Host{"host": {Post: post, Complete: complete, OS: machine.OSDelays,
			Delay: -1}}, false},
		{"a state with no name", map[string]machine.Host{"host": {Post: []machine.Step{{State: ""}},
			OS: machine.OSIgnores}}, false},
		{"a state named as no progress", map[string]machine.Host{"host": {Post: []machine.Step{{State: statekey.BootNone}},
			Complete: statekey.BootNone, OS: machine.OSIgnores}}, false},
		{"a state twice", map[string]machine.Host{"host": {Post: []machine.Step{{State: complete, For: 1},
			{State: complete}}, Complete: complete, OS: machine.OSIgnores}}, false},
		{"a state held a negative time", map[string]machine.Host{"host": {Post: []machine.Step{{State: cpuInit,
			For: -1}, {State: complete}}, Complete: complete, OS: machine.OSIgnores}}, false},
		{"a state too long to keep", map[string]machine.Host{"host": {Post: []machine.Step{{
			State: string(make([]byte, 5<<10))}}, Complete: string(make([]byte, 5<<10)), OS: machine.OSIgnores}}, false},
		{"no boot complete named", map[string]machine.Host{"host": {Post: post, OS: machine.OSIgnores}}, false},
		{"boot complete not the last state", map[string]machine.Host{"host": {Post: post, Complete: memInit,
			OS: machine.OSIgnores}}, false},
		{"boot complete named with no POST", map[string]machine.Host{"host": {Complete: complete,
			OS: machine.OSIgnores}}, false},
		{"a no-boot state", map[string]machine.Host{"host": {Post: post, Complete: complete, NoBoot: noBoot,
			OS: machine.OSIgnores}}, true},
		{"a no-boot state named as no progress", map[string]machine.Host{"host": {Post: post, Complete: complete,
			NoBoot: statekey.BootNone, OS: machine.OSIgnores}}, false},
		{"a no-boot state of the POST", map[string]machine.Host{"host": {Post: post, Complete: complete, NoBoot: memInit,
			OS: machine.OSIgnores}}, false},
		{"a no-boot state with no POST", map[string]machine.Host{"host": {NoBoot: noBoot, OS: machine.OSIgnores}}, false},
		{"settings held by a firmware of the part", map[string]machine.Host{"host": {Post: post, Complete: complete,
			SettingsPart: "bios", SettingsFirmware: "fw", OS: machine.OSIgnores}}, true},
		{"settings held by a firmware the part lacks", map[string]machine.Host{"host": {Post: post, Complete: complete,
			SettingsPart: "bios", SettingsFirmware: "me", OS: machine.OSIgnores}}, false},
		{"settings held by a part and no firmware", map[string]machine.Host{"host": {Post: post, Complete: complete,
			SettingsPart: "bios", OS: machine.OSIgnores}}, false},
		{"failed applies of messages", map[string]machine.Host{"host": {Post: post, Complete: complete,
			Failures: []string{"A.1", "B.2"}, OS: machine.OSIgnores}}, true},
		{"a failed apply of a message not an id", map[string]machine.Host{"host": {Post: post, Complete: complete,
			Failures: []string{"a b"}, OS: machine.OSIgnores}}, false},
		{"a failed apply with no POST", map[string]machine.Host{"host": {Failures: []string{"A.1"},
			OS: machine.OSIgnores}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tryNew(t, c.name, machine.Config{SKU: "rig", Hardware: rigHardware(), State: standby(), Hosts: c.hosts}, c.ok)
		})
	}
	t.Run("a POST on a computer with no boot progress region", func(t *testing.T) {
		tryNew(t, "a POST", machine.Config{SKU: "twin", Hardware: twinHardware(), State: twinOff(),
			Hosts: map[string]machine.Host{"host": good}}, false)
		tryNew(t, "an OS and no POST", machine.Config{SKU: "twin", Hardware: twinHardware(), State: twinOff(),
			Hosts: map[string]machine.Host{"host": {OS: machine.OSIgnores}}}, true)
	})
	t.Run("the machine keeps the POST it was given", func(t *testing.T) {
		steps := slices.Clone(post)
		m, clk := driven(t, rigOpts{state: standby(), hosts: map[string]machine.Host{"host": {Post: steps,
			Complete: complete, OS: machine.OSIgnores}}})
		steps[0].State, steps[0].For = "changed", time.Hour
		mustDo(t, m, hostOn, machine.Applied)
		clk.Advance(2 * time.Second)
		wantValue(t, m, hostBoot, memInit, "the configured sequence")
	})
}

// A snapshot taken part way through POST with the mailbox full, or with a graceful request in hand, restores
// whole, and the walk or the request goes on from where it was.
func TestHostSnapshot(t *testing.T) {
	cfg := rigOpts{state: standby(), hosts: none(machine.OSHonours)}
	midPost := func(t *testing.T) []byte {
		t.Helper()
		clk := clock.NewDriven(epoch)
		o := cfg
		o.clk = clk
		m := build(t, o)
		applied(t, m, bootReq("Pxe", "Boot0002", false), stageQuiet, hostOn)
		clk.Advance(3 * time.Second)
		return saved(t, m)
	}
	asked := func(t *testing.T) []byte {
		t.Helper()
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, shutdown, machine.Applied)
		clk.Advance(3 * time.Second)
		return saved(t, m)
	}
	t.Run("the OS's request carries over", func(t *testing.T) {
		clk := clock.NewDriven(epoch.Add(time.Hour))
		m := build(t, rigOpts{clk: clk, state: standby(), hosts: none(machine.OSHonours)})
		mustRestore(t, m, asked(t))
		clk.Advance(shutdownFor - 3*time.Second - time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PowerOn, "before the OS's time")
		clk.Advance(time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the OS's time")
	})
	t.Run("the walk carries over", func(t *testing.T) {
		blob := midPost(t)
		clk := clock.NewDriven(epoch.Add(time.Hour))
		o := cfg
		o.clk = clk
		m := build(t, o)
		mustRestore(t, m, blob)
		want := map[statekey.Key]machine.Value{hostBoot: valid(memInit), bootTarget: valid("Pxe"),
			quietApplied: valid("Disabled")}
		if got := read(m.View(), hostBoot, bootTarget, quietApplied); !maps.Equal(got, want) {
			t.Errorf("restored %+v, want %+v", got, want)
		}
		r := clk.Now()
		to := func(d time.Duration) { clk.Advance(r.Add(d).Sub(clk.Now())) }
		to(2*time.Second - time.Nanosecond)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(memInit) {
			t.Errorf("boot progress %+v before its time, want %s", v, memInit)
		}
		to(2 * time.Second)
		if got := read(m.View(), hostBoot, bootTarget); got[hostBoot] != valid(complete) || len(got) != 1 {
			t.Errorf("at its time %+v, want boot complete and the override consumed", got)
		}
	})
	restoreInto := func(t *testing.T, blob []byte, want ...error) {
		t.Helper()
		m := build(t, cfg)
		err := m.Restore(bytes.NewReader(blob))
		if len(want) == 0 && err != nil || len(want) > 0 && !errors.Is(err, want[0]) {
			t.Errorf("Restore = %v, want %v", err, want)
		}
	}
	t.Run("what does not fit the POST or the power state is refused", func(t *testing.T) {
		blob := midPost(t)
		restoreInto(t, blob)
		event := func(ev string, f func(map[string]any)) []byte {
			return mutate(t, blob, func(v map[string]any) {
				for _, x := range v["scheduled"].([]any) {
					if d := x.(map[string]any); d["event"] == ev {
						f(d)
					}
				}
			})
		}
		for name, data := range map[string][]byte{
			"boot progress at the last state":       withText(t, blob, hostBoot, complete),
			"boot progress at no state of the POST": withText(t, blob, hostBoot, canary),
			"a POST step of a computer that is off": mutate(t, blob, func(v map[string]any) {
				entry(v, hostPower)["text"] = statekey.PowerOff
				entry(v, nodePower)["text"] = statekey.Standby
			}),
			"a POST step of a part": event("boot-progress", func(d map[string]any) { d["target"] = "gpu1" }),
			"an unknown event":      event("boot-progress", func(d map[string]any) { d["event"] = canary }),
			"a POST below boot complete with no step": mutate(t, blob, func(v map[string]any) {
				v["scheduled"] = []any{}
			}),
			"a graceful request before boot complete": mutate(t, blob, func(v map[string]any) {
				v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host",
					"due": epoch.Add(time.Minute).Format(time.RFC3339Nano), "event": "shutdown"})
			}),
			"a request enabled neither once nor continuously": withText(t, blob, bootEnabled, "Sometimes"),
			"two POST steps of one computer": mutate(t, blob, func(v map[string]any) {
				s := v["scheduled"].([]any)
				for _, x := range s {
					if d := x.(map[string]any); d["event"] == "boot-progress" {
						c := maps.Clone(d)
						c["due"] = epoch.Add(time.Minute).Format(time.RFC3339Nano)
						v["scheduled"] = append(s, c)
						return
					}
				}
			}),
			"a setting of no computer": mutate(t, blob, func(v map[string]any) {
				stateOf(v)[statekey.Setting("gpu1", "a").String()] = map[string]any{"text": "1", "validity": "valid"}
			}),
			"a POST step while the computer resets": mutate(t, blob, func(v map[string]any) {
				v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host",
					"due": epoch.Add(time.Minute).Format(time.RFC3339Nano), "event": string(machine.HostReset)})
			}),
			"a fault key read as a computer's setting": mutate(t, blob, func(v map[string]any) {
				stateOf(v)["f:host.staged.QuietBoot"] = map[string]any{"text": "1", "validity": "valid"}
			}),
			"a setting with no name": mutate(t, blob, func(v map[string]any) {
				stateOf(v)[statekey.Staged("host", "").String()] = map[string]any{"text": "1", "validity": "valid"}
			}),
			"a setting not valid": mutate(t, blob, func(v map[string]any) {
				entry(v, quietApplied)["validity"] = string(machine.Unpowered)
			}),
		} {
			t.Run(name, func(t *testing.T) { restoreInto(t, data, machine.ErrSnapshot) })
		}
	})
	t.Run("a graceful request is refused where the computer has no host", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		if err := m.Restore(bytes.NewReader(asked(t))); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore = %v, want ErrSnapshot", err)
		}
		t.Run("a POST step where the computer has no POST", func(t *testing.T) {
			m := build(t, rigOpts{state: standby(), hosts: map[string]machine.Host{"host": {OS: machine.OSHonours}}})
			if err := m.Restore(bytes.NewReader(midPost(t))); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("Restore = %v, want ErrSnapshot", err)
			}
		})
	})
	t.Run("a computer part way through a reset holds no POST step, and restores", func(t *testing.T) {
		o := rigOpts{hosts: none(machine.OSHonours), delays: map[string]machine.Delays{"host": {
			Resets: map[machine.ResetClass]time.Duration{machine.HostReset: 3 * time.Second}}}}
		m := build(t, o)
		mustDo(t, m, reset(bmc, machine.HostReset), machine.Applied)
		restoresInto(t, m, o, "a save mid-reset does not restore")
	})
	t.Run("more settings than a computer holds are refused", func(t *testing.T) {
		blob := mutate(t, midPost(t), func(v map[string]any) {
			for i := range 4 {
				stateOf(v)[statekey.Staged("host", fmt.Sprint(i)).String()] = map[string]any{"text": "1", "validity": "valid"}
			}
		})
		restoreInto(t, blob)
		defer machine.SetSettings(4)()
		restoreInto(t, blob, machine.ErrSnapshot)
	})
}

// A command's maps and slices are the machine's own once given: the caller changing them, or a reader changing what Events
// returned, changes no history.
func TestCommandsOwned(t *testing.T) {
	m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	settings := map[string]string{"QuietBoot": "Disabled"}
	mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: settings}), machine.Applied)
	settings["QuietBoot"] = canary
	b := allBatches(t, m)
	if got := b[0].Cause.Act.(machine.Stage).Settings["QuietBoot"]; got != "Disabled" {
		t.Errorf("the caller's change reached the history: %q", got)
	}
	b[0].Cause.Act.(machine.Stage).Settings["QuietBoot"] = canary
	if got := allBatches(t, m)[0].Cause.Act.(machine.Stage).Settings["QuietBoot"]; got != "Disabled" {
		t.Errorf("a reader's change reached the history: %q", got)
	}
	t.Run("a flash's images", func(t *testing.T) {
		m, _ := flashRig(t, platform.FirmwareRule{})
		c := flash(bmc, "gpu1", "2", 10*time.Second)
		mustDo(t, m, c, machine.Applied)
		c.Act.(machine.Flash).Images[0].Version = canary
		first := func() string { return allBatches(t, m)[0].Cause.Act.(machine.Flash).Images[0].Version }
		if got := first(); got != "2" {
			t.Errorf("the caller's change reached the history: %q", got)
		}
		allBatches(t, m)[0].Cause.Act.(machine.Flash).Images[0].Version = canary
		if got := first(); got != "2" {
			t.Errorf("a reader's change reached the history: %q", got)
		}
	})
	t.Run("the links of one act", func(t *testing.T) {
		m := seatRig(t, platform.Faults{}, nil)
		c := cmd(operator, machine.Links{Links: []machine.Link{{Component: "card1", Width: 4}},
			Ports: []machine.PortLink{{Computer: "host", Port: "eth0", Down: true}}})
		mustDo(t, m, c, machine.Applied)
		given := c.Act.(machine.Links)
		given.Links[0].Width, given.Ports[0].Port = 1, "eth1"
		if got := allBatches(t, m)[0].Cause.Act.(machine.Links); got.Links[0].Width != 4 || got.Ports[0].Port != "eth0" {
			t.Errorf("the caller's change reached the history: %+v", got)
		}
	})
}

// The instant a computer's boot progress last changed is kept beside it, as its controller shows it.
func TestBootProgressSince(t *testing.T) {
	since := hostSince
	stamp := func(d time.Duration) machine.Value { return valid(stampAt(epoch.Add(d))) }
	onFor := map[string]machine.Delays{"host": {On: time.Second}}
	t.Run("each POST state, and the power going off, is stamped with the instant it was entered", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		for _, s := range []struct {
			at, entered time.Duration
			boot        string
		}{{time.Second, time.Second, cpuInit}, {3 * time.Second, 3 * time.Second, memInit},
			{6 * time.Second, 6 * time.Second, complete}} {
			clk.Advance(epoch.Add(s.at).Sub(clk.Now()))
			got := read(m.View(), hostBoot, since)
			if got[hostBoot] != valid(s.boot) || got[since] != stamp(s.entered) {
				t.Errorf("at %v %+v, want %s since %v", s.at, got, s.boot, s.entered)
			}
		}
		clk.Advance(time.Hour + 250*time.Millisecond)
		mustDo(t, m, hostOff, machine.Applied)
		if got := read(m.View(), hostBoot, since); got[hostBoot] != valid(statekey.BootNone) ||
			got[since] != stamp(time.Hour+6250*time.Millisecond) {
			t.Errorf("after the power off %+v, want none since the power went off, to the fraction of a second", got)
		}
	})
	t.Run("time that passes in one state, or a state entered again, does not move its stamp", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		clk.Advance(time.Hour)
		if got := read(m.View(), since); got[since] != stamp(6*time.Second) {
			t.Errorf("an hour after boot complete %+v, want the instant it was reached", got)
		}
	})
}

// A computer's count of resets moves with each reset and each time its power goes, at once or after a delay and whoever asks,
// and stays as it is through all else, its POST's every step included.
func TestResetCount(t *testing.T) {
	count := func(m *machine.Core) string { return read(m.View(), hostResets)[hostResets].Text }
	at := func(os machine.Response, d time.Duration) map[string]machine.Host {
		hosts := none(os)
		h := hosts["host"]
		h.Shutdown = d
		hosts["host"] = h
		return hosts
	}
	slow := map[string]machine.Delays{"host": {Off: time.Second,
		Resets: map[machine.ResetClass]time.Duration{machine.HostReset: time.Second}}}
	for _, c := range []struct {
		name  string
		act   machine.Command
		hosts map[string]machine.Host
		slow  map[string]machine.Delays
		moves bool
	}{
		{"a reset by the controller", reset(bmc, machine.HostReset), at(machine.OSHonours, 0), nil, true},
		{"a reset by the operator that takes time", reset(operator, machine.HostReset), at(machine.OSHonours, 0), slow, true},
		{"a reset of a host without a POST", reset(bmc, machine.HostReset), nil, nil, true},
		{"a DC cycle", reset(bmc, machine.DCCycle), at(machine.OSHonours, 0), nil, true},
		{"the OS's own restart, at once", restart, at(machine.OSHonours, 0), nil, true},
		{"the OS's own restart, in its time", restart, at(machine.OSHonours, time.Second), nil, true},
		{"a restart that the OS ignores", restart, at(machine.OSIgnores, 0), nil, false},
		{"the OS's own shutdown", shutdown, at(machine.OSHonours, time.Second), nil, true},
		{"the power off, in its time", hostOff, at(machine.OSHonours, 0), slow, true},
		{"the power on, where it is on", hostOn, at(machine.OSHonours, 0), nil, false},
		{"an NMI", nmi, at(machine.OSHonours, 0), nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{hosts: c.hosts, delays: c.slow})
			mustDo(t, m, c.act, machine.Applied)
			clk.Advance(time.Minute)
			after := count(m)
			if moved := after != ""; moved != c.moves {
				t.Errorf("the count is %q, and it is to move: %v", after, c.moves)
			}
			mustDo(t, m, hostOn, machine.Applied)
			clk.Advance(time.Minute)
			if got := count(m); got != after {
				t.Errorf("power and a whole POST move the count from %q to %q", after, got)
			}
			mustDo(t, m, hostOff, machine.Applied)
			clk.Advance(time.Minute)
			if got := count(m); got == after {
				t.Errorf("the power going leaves the count at %q", got)
			}
		})
	}
	t.Run("a snapshot keeps it, and no count that is none", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, reset(bmc, machine.HostReset), reset(bmc, machine.HostReset))
		other := build(t, rigOpts{})
		mustRestore(t, other, saved(t, m))
		if got := count(other); got != "2" {
			t.Errorf("restored the count is %q, want 2", got)
		}
		for _, bad := range []string{"", "0", "-1", "02", "two"} {
			tryRestore(t, mutate(t, saved(t, m), func(v map[string]any) { entry(v, hostResets)["text"] = bad }),
				machine.ErrSnapshot)
		}
	})
}

func osSet(r machine.Response, d time.Duration) machine.Command {
	return cmd(operator, machine.OS{Computer: "host", Response: r, Delay: d})
}

func TestOSSet(t *testing.T) {
	t.Run("an OS set to ignore takes a graceful shutdown to no effect, one set to delay acts at its time", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		applied(t, m, osSet(machine.OSIgnores, 0), shutdown)
		seq := m.View().Seq()
		clk.Advance(time.Hour)
		nothingPublished(t, m, seq, "a shutdown the OS ignores")
		applied(t, m, osSet(machine.OSDelays, 4*time.Second), shutdown)
		clk.Advance(4*time.Second - time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PowerOn, "before the set delay")
		clk.Advance(time.Nanosecond)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the set delay")
	})
	t.Run("the setting survives a snapshot", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(t, m, osSet(machine.OSIgnores, 0), machine.Applied)
		other := build(t, rigOpts{clk: clock.NewDriven(epoch), hosts: none(machine.OSHonours)})
		mustRestore(t, other, saved(t, m))
		mustDo(t, other, shutdown, machine.Applied)
		seq := other.View().Seq()
		clk.Advance(time.Hour)
		nothingPublished(t, other, seq, "a shutdown the restored OS ignores")
		for _, spoilt := range []string{`"sulks"`, `"delays 0s"`, `"delays -1s"`} {
			bad := bytes.Replace(saved(t, m), []byte(`"ignores"`), []byte(spoilt), 1)
			if bytes.Equal(bad, saved(t, m)) {
				t.Fatal("the snapshot names no response to spoil")
			}
			if err := build(t, rigOpts{hosts: none(machine.OSHonours)}).Restore(bytes.NewReader(bad)); err == nil {
				t.Errorf("a snapshot holding the response %s was restored", spoilt)
			}
		}
	})
	t.Run("only the operator sets it, for a computer with a host, to a response it knows", func(t *testing.T) {
		m := build(t, rigOpts{hosts: none(machine.OSHonours)})
		seq := m.View().Seq()
		mustDo(t, m, cmd(bmc, machine.OS{Computer: "host", Response: machine.OSIgnores}), machine.Unreachable)
		for _, a := range []machine.OS{{Computer: "gpu1", Response: machine.OSIgnores}, {Computer: "host", Response: "sulks"},
			{Computer: "host", Response: machine.OSIgnores, Delay: time.Second},
			{Computer: "host", Response: machine.OSDelays, Delay: -time.Second},
			{Computer: "host", Response: machine.OSDelays}} {
			mustDo(t, m, cmd(operator, a), machine.Invalid)
		}
		nothingPublished(t, m, seq, "refused settings")
	})
}

type values map[statekey.Key]machine.Value

func (values) Now() time.Time           { return time.Time{} }
func (values) Seq() uint64              { return 0 }
func (values) Alarms() []machine.Alarm  { return nil }
func (values) Standing() []statekey.Key { return nil }
func (v values) Value(k statekey.Key) (machine.Value, bool) {
	x, ok := v[k]
	return x, ok
}

func TestBootComplete(t *testing.T) {
	at := func(power, boot string) values {
		return values{statekey.Region("host", statekey.PowerRegion): {Text: power, Validity: machine.Valid},
			statekey.Region("host", statekey.BootProgress): {Text: boot, Validity: machine.Valid}}
	}
	for _, c := range []struct {
		name string
		s    values
		host string
		want bool
	}{
		{"on at boot complete", at(statekey.PowerOn, complete), "host", true},
		{"on and still booting", at(statekey.PowerOn, memInit), "host", false},
		{"off with the boot progress left at complete", at(statekey.PowerOff, complete), "host", false},
		{"a computer the machine holds nothing of", values{}, "host", false},
		{"another computer", at(statekey.PowerOn, complete), "other", false},
	} {
		if got := machine.BootComplete(c.s, c.host, complete); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A change of the image active in the firmware that holds a host's settings empties those staged, and records the part,
// unless the host keeps them; a rewrite of the same image, another firmware of the part, another part's change, and a
// change with nothing staged leave them, and record nothing.
func TestSettingsAcrossImage(t *testing.T) {
	emptied := statekey.Region("host", statekey.SettingsEmptied)
	write := func(part, firmware, version string) machine.Command {
		return cmd(operator, machine.WriteSlot{Component: part, Firmware: firmware, Slot: statekey.Active, Version: version})
	}
	settingsHost := func(keep bool) map[string]machine.Host {
		hosts := none(machine.OSHonours)
		h := hosts["host"]
		h.SettingsPart, h.SettingsFirmware, h.KeepSettings = "bios", "fw", keep
		hosts["host"] = h
		return hosts
	}
	twoImages := rigHardware()
	bios := twoImages.Components["bios"]
	bios.Firmware = []string{"fw", "me"}
	twoImages.Components["bios"] = bios
	twoImages.FirmwareRules["bios.me"] = platform.FirmwareRule{RealisedBy: "host-reset"}
	o := rigOpts{hw: twoImages, state: standby(), hosts: settingsHost(false)}
	m := build(t, o)
	applied(t, m, write("bios", "fw", "1.5"))
	if got := read(m.View(), emptied); len(got) != 0 {
		t.Errorf("after a change with nothing staged %+v, want no emptying recorded", got)
	}
	applied(t, m, stageQuiet, write("bios", "fw", "2.0"))
	if got := read(m.View(), quietStaged, emptied); len(got) != 1 || got[emptied] != valid("bios") {
		t.Errorf("after the settings part's change %+v, want the staged setting gone and the part recorded", got)
	}
	restoresInto(t, m, o, "a save holding the emptying")
	applied(t, m, stageQuiet, write("bios", "fw", "2.0"), write("gpu1", "fw", "9.0"), write("bios", "me", "3.0"))
	if got := read(m.View(), quietStaged); got[quietStaged] != valid("Disabled") {
		t.Errorf("after a rewrite of the same image, another firmware of the part and another part's change %+v, "+
			"want the staged setting kept", got)
	}
	for how, acts := range map[string][]machine.Command{"a power-on": {hostOff, hostOn}, "the return of AC": {feedOff, feedOn}} {
		hw := rigHardware()
		comesOn(hw)
		on := build(t, rigOpts{hw: hw, hosts: settingsHost(false)})
		applied(t, on, stageImage("bios", "2.0"), stageQuiet)
		applied(t, on, acts...)
		if got := read(on.View(), hostPower, emptied); got[hostPower] != valid(statekey.PowerOn) ||
			got[emptied] != valid("bios") {
			t.Errorf("after %s that realises the image %+v, want the staged setting emptied before the POST takes it", how, got)
		}
	}
	kept := build(t, rigOpts{state: standby(), hosts: settingsHost(true)})
	applied(t, kept, stageQuiet, write("bios", "fw", "2.0"))
	if got := read(kept.View(), quietStaged, emptied); len(got) != 1 || got[quietStaged] != valid("Disabled") {
		t.Errorf("a host that keeps its settings, after the part's change: %+v, want the staged setting kept", got)
	}
	cut, clk := driven(t, rigOpts{hw: flashRules(platform.FirmwareRule{Interrupted: platform.Recovery, Recovery: "BOOT-1"}),
		state: flashState(), hosts: map[string]machine.Host{"host": {OS: machine.OSHonours, SettingsPart: "gpu1",
			SettingsFirmware: "fw"}}})
	applied(t, cut, flash(bmc, "gpu1", "2", time.Minute), stageQuiet)
	clk.Advance(20 * time.Second)
	applied(t, cut, cutAC())
	if got := read(cut.View(), quietStaged, emptied); len(got) != 1 || got[emptied] != valid("gpu1") {
		t.Errorf("after a flash cut to the part's recovery image %+v, want the staged setting gone and the part recorded", got)
	}
}
