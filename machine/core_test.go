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
		if v[pw("nic1")] != valid(machine.PowerOff) || v[hostBoot] != valid(machine.BootNone) {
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
		gpus(machine.PowerOn)
		mustDo(t, m, hostOff, machine.Applied)
		gpus(machine.PowerOff)
		mustDo(t, m, feedOff, machine.Applied)
		gpus(machine.PowerOff)
		if v := read(m.View(), nodePower); v[nodePower] != valid(machine.ACOff) {
			t.Fatalf("node %+v after AC loss", v)
		}
		mustDo(t, m, feedOn, machine.Applied)
		gpus(machine.PowerOff)
		if v := read(m.View(), nodePower, hostPower); v[nodePower] != valid(machine.Standby) ||
			v[hostPower] != valid(machine.PowerOff) {
			t.Fatalf("after AC restore %+v, want the node on standby and the host off", v)
		}
		mustDo(t, m, hostOn, machine.Applied)
		gpus(machine.PowerOn)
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
			s["nic1"] = chart("host", []string{machine.PowerRegion}, nil, map[string]string{"power-on": g})
		}))
	}
	for name, c := range map[string]machine.Config{
		"no hardware":                   edit(func(c *machine.Config) { c.Hardware = nil }),
		"no clock":                      edit(func(c *machine.Config) { c.Clock = nil }),
		"no history":                    edit(func(c *machine.Config) { c.History = 0 }),
		"the node missing":              edit(func(c *machine.Config) { delete(c.State, nodePower) }),
		"a power state that is not one": edit(func(c *machine.Config) { c.State[pw("nic1")] = valid("Sideways") }),
		"a transitional power state":    edit(func(c *machine.Config) { c.State[hostPower] = valid(machine.PoweringOn) }),
		"a key the machine does not hold": edit(func(c *machine.Config) {
			c.State[machine.Region("host", "uptime")] = valid("1")
		}),
		"a slot of a firmware the part lacks": edit(func(c *machine.Config) {
			c.State[machine.Slot("gpu1", "oprom", machine.Active)] = valid("1")
		}),
		"a region the machine does not run": edit(chartEdit(func(s map[string]platform.Chart) {
			c := s["gpu1"]
			c.Regions = append(c.Regions, "operating-mode")
			s["gpu1"] = c
		})),
		"a guard it cannot read": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{machine.PowerRegion}, nil, map[string]string{"power-on": "host is on"})
		})),
		"a guard with one equals sign":    guard("mirror(host.power) = on"),
		"a guard with no value":           guard("mirror(host.power) == "),
		"a guard mirroring nothing":       guard("mirror() == on"),
		"a guard with more than one test": guard("mirror(host.power) == on && mirror(psu1.power) == on"),
		"a guard of no transition": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{machine.PowerRegion}, nil,
				map[string]string{"sideways": "mirror(host.power) == on"})
		})),
		"an inequality on a key the machine does not hold": guard("mirror(host.uptime) != on"),
		"a guard on a key the machine does not hold": edit(chartEdit(func(s map[string]platform.Chart) {
			s["nic1"] = chart("host", []string{machine.PowerRegion}, nil,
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
func modelledPlatform(t *testing.T) (*platform.Hardware, map[machine.Key]machine.Value) {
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

func TestEvents(t *testing.T) {
	t.Run("the stream keeps only the history it may, and says when it dropped some", func(t *testing.T) {
		m := build(t, rigOpts{history: 2})
		for _, v := range []string{"a", "b", "c", "d"} {
			mustDo(t, m, stageImage("gpu1", v), machine.Applied)
		}
		b, more, ok := m.Events(0)
		if ok || more == nil {
			t.Errorf("Events(0) ok %v, more %v: want dropped history reported and a channel", ok, more)
		}
		wantBatches(t, b, batch(stageImage("gpu1", "c"), epoch, set(gpuStaged, "c")),
			batch(stageImage("gpu1", "d"), epoch, set(gpuStaged, "d")))
		if b, _, ok := m.Events(2); !ok || len(b) != 2 {
			t.Errorf("Events(2) = %d batches, ok %v; want both kept and nothing dropped", len(b), ok)
		}
		if b, _, ok := m.Events(1); ok || len(b) != 2 {
			t.Errorf("Events(1) = %d batches, ok %v; want both kept and the one after 1 reported dropped", len(b), ok)
		}
		if b, more, ok := m.Events(100); !ok || len(b) != 0 || more == nil {
			t.Errorf("Events past the last = %d batches, ok %v, more %v; want none, nothing dropped, a channel", len(b), ok, more)
		}
	})
	t.Run("an after inside a batch returns the batch whole", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, feedOff, machine.Applied)
		whole := allBatches(t, m)
		if len(whole) != 1 || len(whole[0].Events) < 4 {
			t.Fatalf("the feed published %+v, want one cascade of several events", whole)
		}
		last := lastSeq(whole[0])
		if b := since(t, m, 3); len(b) != 1 || len(b[0].Events) != len(whole[0].Events) || b[0].Events[0].Seq != 1 {
			t.Errorf("Events(3) = %+v, want the whole cascade from 1", b)
		}
		if b := since(t, m, last); len(b) != 0 {
			t.Errorf("Events after the last = %+v, want none", b)
		}
	})
	t.Run("the channel closes when the next batch is published, and not before", func(t *testing.T) {
		m := build(t, rigOpts{})
		_, more, ok := m.Events(0)
		if !ok {
			t.Fatal("a new machine reports dropped history")
		}
		if more == nil {
			t.Fatal("no channel to wait on")
		}
		select {
		case <-more:
			t.Fatal("the channel closed with nothing published")
		default:
		}
		mustDo(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}), machine.Applied)
		select {
		case <-more:
			t.Fatal("the channel closed for a command that published nothing")
		default:
		}
		mustDo(t, m, stageImage("gpu1", "x"), machine.Applied)
		waitMore(t, more)
	})
	t.Run("a batch read is the reader's own", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, feedOff, machine.Applied)
		b := allBatches(t, m)
		b[0].Events[0].Value = valid(canary)
		if again := allBatches(t, m); again[0].Events[0].Value == valid(canary) {
			t.Error("a reader's change to a batch reached the stream")
		}
	})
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
	for k, want := range map[machine.Key][2]bool{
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
		{machine.Region("host", machine.PowerRegion).String(), "host.power"},
		{machine.Region(machine.Unit, machine.PowerRegion).String(), "node.power"},
		{machine.Region("host", machine.BootProgress).String(), "host.boot-progress"},
		{machine.Slot("gpu1", "fw", machine.Active).String(), "gpu1.fw.active"},
		{machine.Slot("bridge3", "fw", machine.Pending).String(), "bridge3.fw.pending"},
		{machine.Quantity("gpu1.temp0").String(), "q:gpu1.temp0"},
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
