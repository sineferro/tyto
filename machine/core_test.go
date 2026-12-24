// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

func TestNew(t *testing.T) {
	t.Run("a machine starts at sequence 0 in the state it was given", func(t *testing.T) {
		m := build(t, rigOpts{})
		s := m.View()
		if got := read(s, rigKeys(t, m)...); !reflect.DeepEqual(got, powered()) || s.Seq() != 0 || !s.Now().Equal(epoch) {
			t.Errorf("view %+v at %d, %v", got, s.Seq(), s.Now())
		}
	})
	t.Run("a region the initial state lacks starts at its chart's default", func(t *testing.T) {
		state := powered()
		delete(state, pw("nic1"))
		delete(state, hostBoot)
		m := build(t, rigOpts{state: state})
		v := read(m.View(), pw("nic1"), hostBoot)
		if v[pw("nic1")] != valid(statekey.PowerOff) || v[hostBoot] != valid(statekey.BootNone) {
			t.Errorf("defaulted regions %+v, want the nic off and boot progress at its start", v)
		}
	})
	t.Run("the synthetic platform runs: its processor and accelerator follow the host and AC", func(t *testing.T) {
		m := modelledMachine(t)
		gpus := func(want string) {
			t.Helper()
			for _, part := range []string{"cpu1", "accel1"} {
				k := pw(part)
				if v := read(m.View(), k); v[k] != valid(want) {
					t.Fatalf("%s %+v, want %s", k, v, want)
				}
			}
		}
		gpus(statekey.PowerOn)
		mustDo(t, m, hostOff, machine.Applied)
		gpus(statekey.PowerOff)
		mustDo(t, m, feedOff, machine.Applied)
		gpus(statekey.PowerOff)
		if v := read(m.View(), nodePower); v[nodePower] != valid(statekey.ACOff) {
			t.Fatalf("node %+v after AC loss", v)
		}
		mustDo(t, m, feedOn, machine.Applied)
		gpus(statekey.PowerOff)
		if v := read(m.View(), nodePower, hostPower); v[nodePower] != valid(statekey.Standby) ||
			v[hostPower] != valid(statekey.PowerOff) {
			t.Fatalf("after AC restore %+v, want the node on standby and the host off", v)
		}
		mustDo(t, m, hostOn, machine.Applied)
		gpus(statekey.PowerOn)
	})
	t.Run("the synthetic host powers on only while its PSU is on", func(t *testing.T) {
		m := modelledMachine(t)
		applied(t, m, hostOff, hostOn, feedOff)
		if got := m.Do(cmd(operator, hostOn.Act)); got.Outcome != machine.Refused || got.Constraint != "host.power-on" {
			t.Errorf("power-on with the PSU off = %+v, want refused by host.power-on", got)
		}
	})
	edit := func(f func(*machine.Config)) machine.Config {
		c := machine.Config{SKU: "rig", Hardware: rigHardware(), State: powered(), Clock: clock.NewDriven(epoch),
			History: 64}
		f(&c)
		return c
	}
	chartEdit := func(f func(map[string]platform.Chart)) func(*machine.Config) {
		return func(c *machine.Config) { f(c.Hardware.Statechart) }
	}
	guard := func(g string) machine.Config {
		return edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{statekey.PowerRegion}, nil, map[string]string{"power-on": g})
		}))
	}
	for name, c := range map[string]machine.Config{
		"no hardware":                   edit(func(c *machine.Config) { c.Hardware = nil }),
		"no clock":                      edit(func(c *machine.Config) { c.Clock = nil }),
		"no history":                    edit(func(c *machine.Config) { c.History = 0 }),
		"the node missing":              edit(func(c *machine.Config) { delete(c.State, nodePower) }),
		"a power state that is not one": edit(func(c *machine.Config) { c.State[pw("nic1")] = valid("Sideways") }),
		"a transitional power state":    edit(func(c *machine.Config) { c.State[hostPower] = valid(statekey.PoweringOn) }),
		"a key the machine does not hold": edit(func(c *machine.Config) {
			c.State[statekey.Region("host", "uptime")] = valid("1")
		}),
		"a slot of a firmware the part lacks": edit(func(c *machine.Config) {
			c.State[statekey.Slot("gpu1", "oprom", statekey.Active)] = valid("1")
		}),
		"a region the machine does not run": edit(chartEdit(func(s map[string]platform.Chart) {
			c := s["gpu1"]
			c.Regions = append(c.Regions, "operating-mode")
			s["gpu1"] = c
		})),
		"a guard it cannot read": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{statekey.PowerRegion}, nil, map[string]string{"power-on": "host is on"})
		})),
		"a guard with one equals sign":    guard("mirror(host.power) = on"),
		"a guard with no value":           guard("mirror(host.power) == "),
		"a guard mirroring nothing":       guard("mirror() == on"),
		"a guard with more than one test": guard("mirror(host.power) == on && mirror(psu1.power) == on"),
		"a guard of no transition": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{statekey.PowerRegion}, nil,
				map[string]string{"sideways": "mirror(host.power) == on"})
		})),
		"an inequality on a key the machine does not hold": guard("mirror(host.uptime) != on"),
		"a guard on a key the machine does not hold": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{statekey.PowerRegion}, nil,
				map[string]string{"power-on": "mirror(host.uptime) == on"})
		})),
		"delays for no computer": edit(func(c *machine.Config) {
			c.Delays = map[string]machine.Delays{"gpu1": {On: time.Second}}
		}),
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			m, err := machine.New(c)
			if !errors.Is(err, machine.ErrConfig) || m != nil {
				t.Errorf("New = %v, %v; want refused", m, err)
			}
		})
	}
}

// modelledMachine is a machine of the synthetic platform's hardware in its initial state.
func modelledMachine(t *testing.T) *machine.Core {
	t.Helper()
	hw, state := modelledPlatform(t)
	return build(t, rigOpts{hw: hw, state: state})
}

// modelledPlatform is the hardware of the test roost's synthetic platform, a processor, an accelerator, two supplies
// and a fan, and the state it settles in with its feed restored and the host on. It is read as it stands: the machine's
// tests do not depend on the simulator.
func modelledPlatform(t *testing.T) (*platform.Hardware, map[statekey.Key]machine.Value) {
	t.Helper()
	root, err := os.OpenRoot(filepath.Join("..", "testing", "roost", "platforms", "relay"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p, err := platform.Load(root.FS(), platform.Selection{Bundle: "b1"})
	if err != nil {
		t.Fatal(err)
	}
	op := machine.Source{Kind: machine.Operator}
	hosts := map[string]machine.Host{"host": {Post: []machine.Step{{State: "OSRunning"}}, Complete: "OSRunning",
		OS: machine.OSHonours}}
	state, _, err := machine.Settle(machine.Config{SKU: p.Hardware.SKU, Hardware: &p.Hardware, Hosts: hosts, History: 1 << 12},
		[]machine.Command{{From: op, Act: machine.Feed{Feed: "feed-a", On: true}},
			{From: op, Act: machine.Power{Computer: "host", Op: machine.On}}})
	if err != nil {
		t.Fatal(err)
	}
	return &p.Hardware, state
}

// The machine runs, and is tested, with nothing that observes or acts on it.
func TestAlone(t *testing.T) {
	t.Run("T-MODEL-060", func(t *testing.T) {
		out, err := exec.Command("go", "list", "-deps", "-test", "github.com/sineferro/tyto/machine").Output()
		if err != nil {
			t.Fatal(err)
		}
		deps := strings.Fields(string(out))
		const module, roost = "github.com/sineferro/tyto/", "github.com/sineferro/roost/"
		for _, d := range deps {
			for _, layer := range []string{"controller", "view", "operator", "node", "host", "inband", "guest", "ingest",
				"rack"} {
				if rest, ok := strings.CutPrefix(d, module+layer); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
					t.Errorf("the machine's tests pull in %s", d)
				}
			}
			if d == roost+"platform/answerer" || d == roost+"platform/registry" {
				t.Errorf("the machine's tests pull in %s", d)
			}
		}
		if !strings.Contains(string(out), roost+"clock\n") {
			t.Fatalf("the dependency list %q lacks the clock, so it proves nothing", deps)
		}
		m := build(t, rigOpts{})
		mustDo(t, m, feedOff, machine.Applied)
		want := dark()
		want[gpuActive] = valid("1.0")
		if got := read(m.View(), slices.Collect(maps.Keys(want))...); !maps.Equal(got, want) {
			t.Errorf("after AC loss with no controller present %+v, want %+v", got, want)
		}
	})
}

// What a machine may hold is what its hardware has a place for, whether or not it has a value there now.
func TestMayHold(t *testing.T) {
	hw := rigHardware()
	hw.Components["sbcard"] = platform.Component{Kind: "card", Firmware: []string{"fw", "rom"}}
	hw.FirmwareRules["card.fw"] = platform.FirmwareRule{RealisedBy: "ac-cycle"}
	hw.FirmwareRules["card.rom"] = platform.FirmwareRule{RealisedBy: fw.None}
	state := powered()
	state["q:gpu1.serial"] = valid("s-1")
	host := machine.Host{Post: []machine.Step{{State: complete}}, Complete: complete, OS: machine.OSIgnores}
	of := func(h machine.Host) *machine.Core {
		return build(t, rigOpts{hw: hw, state: state, hosts: map[string]machine.Host{"host": h}})
	}
	bare := of(host)
	host.SettingsPart, host.SettingsFirmware, host.Failures = "bios", "fw", []string{"A.1"}
	whole := of(host)
	host.KeepSettings = true
	for k, want := range map[statekey.Key][2]bool{
		"host.boot-enabled": {true, true}, "gpu1.boot-enabled": {}, "card9.boot-enabled": {},
		"host.staged.Mode": {true, true}, "host.setting.Mode": {true, true}, "gpu1.setting.Mode": {},
		"host.media.1": {true, true}, "gpu1.media.1": {},
		"host.cable.eth0": {true, true}, "gpu1.cable.eth0": {}, "host.link-down.eth0": {true, true}, "gpu1.link-down.eth0": {},
		"host.power": {true, true}, "card9.power": {}, "host.link-set": {},
		"gpu1.fw.active": {true, true}, "gpu1.fw.pending": {true, true}, "gpu1.fw.applying": {true, true},
		"sbcard.fw.pending": {true, true}, "sbcard.rom.active": {true, true}, "sbcard.rom.pending": {}, "host.bios.active": {},
		"f:gpu1.absent": {true, true}, "f:card9.absent": {},
		"q:gpu1.serial": {true, true}, "q:gpu1.temp9": {},
		"host.settings-emptied": {false, true}, "host.apply-failed": {false, true},
		"nothing": {},
	} {
		if got := [2]bool{bare.MayHold(k), whole.MayHold(k)}; got != want {
			t.Errorf("a machine whose host has no settings, and one whose has, may hold %s: %v, want %v", k, got, want)
		}
	}
	if of(host).MayHold("host.settings-emptied") {
		t.Error("a host that keeps its settings may have them emptied")
	}
}

// The keys are those a platform's initial state is written with.
func TestKeys(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{statekey.Region("host", statekey.PowerRegion).String(), "host.power"},
		{statekey.Region(statekey.Unit, statekey.PowerRegion).String(), "node.power"},
		{statekey.Region("host", statekey.BootProgress).String(), "host.boot-progress"},
		{statekey.Slot("gpu1", "fw", statekey.Active).String(), "gpu1.fw.active"},
		{statekey.Slot("bridge3", "fw", statekey.Pending).String(), "bridge3.fw.pending"},
		{statekey.Quantity("gpu1.temp0").String(), "q:gpu1.temp0"},
	} {
		if c.got != c.want {
			t.Errorf("key %q, want %q", c.got, c.want)
		}
	}
}

func TestSnapshotInstant(t *testing.T) {
	t.Run("a view reads the clock at the read, not the last batch", func(t *testing.T) {
		m, clk := driven(t, rigOpts{})
		clk.Advance(time.Second)
		if now, at := m.View().Now(), epoch.Add(time.Second); !now.Equal(at) {
			t.Errorf("Now = %v after a step with no batch, want the clock's %v", now, at)
		}
		mustDo(t, m, stageImage("gpu1", "2.0"), machine.Applied)
		clk.Advance(time.Second)
		if now, at := m.View().Now(), epoch.Add(2*time.Second); !now.Equal(at) {
			t.Errorf("Now = %v after a batch and a step, want the clock's %v", now, at)
		}
		if b := since(t, m, 0); len(b) != 1 || !b[0].At.Equal(epoch.Add(time.Second)) {
			t.Errorf("batches %+v, want the one command's, at its own instant", b)
		}
	})
	t.Run("reading the clock publishes no batch", func(t *testing.T) {
		m, clk := driven(t, rigOpts{})
		clk.Advance(time.Second)
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}), machine.Applied)
		clk.Advance(time.Second)
		if now, at := m.View().Now(), epoch.Add(2*time.Second); !now.Equal(at) || m.View().Seq() != 0 {
			t.Errorf("Now = %v at seq %d after a moot command, want %v at 0", now, m.View().Seq(), at)
		}
		if b := since(t, m, 0); len(b) != 0 {
			t.Errorf("batches %+v, want none", b)
		}
	})
}

// The machine keeps what it was configured with, though the caller's maps change.
func TestConfigCopied(t *testing.T) {
	clk := clock.NewDriven(epoch)
	delays := map[string]machine.Delays{"host": {Off: time.Second, Resets: map[machine.ResetClass]time.Duration{
		machine.DCCycle: time.Second}}}
	m := build(t, rigOpts{clk: clk, delays: delays})
	delays["host"].Resets[machine.DCCycle] = 0
	delays["host"] = machine.Delays{}
	mustDo(t, m, reset(bmc, machine.DCCycle), machine.Applied)
	wantValue(t, m, hostPower, statekey.PowerOff, "down for the DC cycle the machine was given")
	clk.Advance(time.Second)
	mustDo(t, m, hostOff, machine.Applied)
	wantValue(t, m, hostPower, statekey.PoweringOff, "for the delay the machine was given")
}
