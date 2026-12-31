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
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	hotTemp   = statekey.Key("q:gpu1.temp0")
	hotPower  = statekey.Key("q:gpu1.power")
	bayTemp   = statekey.Key("q:bay.temp0")
	gpuHealth = statekey.Key("gpu1.health")
	gpuGiven  = statekey.Key("gpu1.condition")
	gpuKept   = statekey.Key("gpu1.health-kept")
)

var (
	warm     = statekey.Limit("gpu1.temp0", statekey.UpperCaution)
	critical = statekey.Limit("gpu1.temp0", statekey.UpperCritical)
	cold     = statekey.Limit("gpu1.temp0", statekey.LowerCaution)
	bayFatal = statekey.Limit("bay.temp0", statekey.UpperFatal)
)

func limitOf(text string) platform.LimitNumber { return platform.LimitNumber{Text: text} }

// hotHardware is a host with a GPU that draws less while it is too hot, a memory that the GPU carries, and a bay on standby power
// that turns the host off.
func hotHardware() *platform.Hardware {
	const p = "propagate"
	return &platform.Hardware{
		SKU:       "hot",
		Computers: map[string]platform.Computer{"host": {}},
		Components: map[string]platform.Component{"gpu1": {Kind: "gpu"}, "mem1": {Kind: "memory", Board: "gpu1"},
			"psu1": {Kind: "psu"}, "bay": {Kind: "bay"}},
		Power:  platform.Power{Sources: map[string]platform.PowerSource{"feed-a": {External: true}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host"}},
		Signals: map[string]platform.Signal{
			"gpu1.temp0": {From: "60.5", Input: true},
			"gpu1.power": {From: "past(gpu1.temp0.upper-critical, 400, 700)"},
			"bay.temp0":  {From: "25", Input: true},
			"bay.speed":  {From: "past(bay.temp0.upper-caution, 100, 40)"},
		},
		Limits: map[string]platform.LimitRule{
			"gpu-hot": {Of: "gpu{i}.temp0", From: platform.Invented, LowerCaution: limitOf("5"), UpperCaution: limitOf("85"),
				UpperCritical: limitOf("90"), Hysteresis: limitOf("3")},
			"bay-hot": {Of: "bay.temp0", From: platform.Invented, UpperCaution: limitOf("40"), UpperFatal: limitOf("60"),
				TurnsOff: map[string]string{statekey.UpperFatal: "host"}},
		},
		Statechart: map[string]platform.Chart{
			"host": chart("", []string{statekey.PowerRegion, statekey.BootProgress},
				map[string]string{"ac-loss": p, "ac-restore": p}, map[string]string{"power-off": "mirror(psu1.power) == off"}),
			"gpu1": chart("host", []string{statekey.PowerRegion},
				map[string]string{"ac-loss": p, "power-on": p, "power-off": p}, nil),
			"psu1": chart("", []string{statekey.PowerRegion}, map[string]string{"ac-loss": p, "ac-restore": "power-on"}, nil),
		},
	}
}

// ratedHardware is hotHardware with alarms that give healths.
func ratedHardware() *platform.Hardware {
	hw := hotHardware()
	hw.Alarms = map[string]platform.Alarm{
		"gpu-hot-part": {When: platform.AlarmCause{Key: "l:gpu{i}.temp0.upper-critical"},
			Health: &platform.AlarmHealth{Of: "gpu{i}", Is: statekey.HealthCritical}},
		"gpu-warm": {When: platform.AlarmCause{Key: "l:gpu{i}.temp0.upper-caution"},
			Health: &platform.AlarmHealth{Of: "gpu{i}", Is: statekey.HealthWarning}},
		"mem-out": {When: platform.AlarmCause{Key: "f:mem{n}.absent"}, Health: &platform.AlarmHealth{Of: "host",
			Is: statekey.HealthCritical}},
		"unplugged": {When: platform.AlarmCause{Key: "host.cable.{port*}"}, Health: &platform.AlarmHealth{Of: "host",
			Is: statekey.HealthWarning}},
	}
	hw.Faults.ConditionClearedOn = []string{"power-off"}
	hw.Faults.KeptClearedOn = []string{"power-off"}
	return hw
}

func whileOut(part, of, is string) platform.Alarm {
	return platform.Alarm{When: platform.AlarmCause{Key: "f:" + part + ".absent"}, Health: &platform.AlarmHealth{Of: of, Is: is}}
}

func hotOn() map[statekey.Key]machine.Value {
	return map[statekey.Key]machine.Value{nodePower: valid(statekey.Main), hostPower: valid(statekey.PowerOn),
		hostBoot: valid("Done"), pw("gpu1"): valid(statekey.PowerOn), pw("psu1"): valid(statekey.PowerOn)}
}

func hold(id, text string) machine.Command {
	return cmd(operator, machine.SetSignal{Quantity: id, Text: text})
}

func give(id, text string) machine.Command {
	return cmd(operator, machine.SetInput{Quantity: id, Text: text})
}

func over(k statekey.Key, text string) machine.Change {
	return machine.Change{Key: k, Value: valid(text), Gone: true}
}

// wantHeld requires m to hold exactly these limits as passed, each as <key>=<reading>, sorted.
func wantHeld(t testing.TB, m *machine.Core, why string, want ...string) {
	t.Helper()
	_, state := m.State()
	var got []string
	for _, c := range state {
		if c.Key.Class() == statekey.LimitKey {
			_, reading, _ := statekey.Since(c.Value.Text)
			got = append(got, c.Key.String()+"="+reading)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: past %v, want %v", why, got, want)
	}
}

func TestLimitPassed(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	const c, w, l = "l:gpu1.temp0.upper-critical=", "l:gpu1.temp0.upper-caution=", "l:gpu1.temp0.lower-caution="
	for _, s := range []struct {
		text string
		want []string
	}{
		{"84.9", nil},
		{"89.9", []string{w + "89.9"}},
		{"90.0", []string{w + "89.9", c + "90.0"}},
		{"96.0", []string{w + "89.9", c + "90.0"}},
		{"87.0", []string{w + "89.9", c + "90.0"}},
		{"86.9", []string{w + "89.9"}},
		{"5.0", []string{l + "5.0"}},
		{"8.0", []string{l + "5.0"}},
		{"8.1", nil},
	} {
		mustDo(t, m, hold("gpu1.temp0", s.text), machine.Applied)
		slices.Sort(s.want)
		wantHeld(t, m, "at "+s.text, s.want...)
	}
}

// A signal that is frozen past a limit stays past it, though it would read below the limit by itself.
func TestLimitFrozen(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, m, give("gpu1.temp0", "95"))
	clk.Advance(time.Second)
	applied(t, m, cmd(operator, machine.Freeze{Quantity: "gpu1.temp0"}), give("gpu1.temp0", "50"))
	clk.Advance(time.Minute)
	wantHeld(t, m, "frozen", "l:gpu1.temp0.upper-caution=95.0", "l:gpu1.temp0.upper-critical=95.0")
	applied(t, m, hold("gpu1.temp0", ""))
	clk.Advance(time.Second)
	wantHeld(t, m, "let go")
}

// TestLimitBatches holds the changes of a limit to the batch of what caused them, and what reads it to the tick after.
func TestLimitBatches(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
	held := statekey.Held("gpu1.temp0")
	tick := cmd(sched, machine.Tick{})
	mustDo(t, m, hold("gpu1.temp0", "95.0"), machine.Applied)
	clk.Advance(2 * time.Second)
	mustDo(t, m, hold("gpu1.temp0", ""), machine.Applied)
	clk.Advance(3 * time.Second)
	at := func(n int) time.Time { return epoch.Add(time.Duration(n) * time.Second) }
	wantBatches(t, allBatches(t, m),
		batch(hold("gpu1.temp0", "95.0"), epoch, set(held, "95.0"), set(hotTemp, "95.0"),
			set(warm, statekey.SinceText(epoch, "95.0")), set(critical, statekey.SinceText(epoch, "95.0"))),
		batch(tick, at(1), set(hotPower, "400")),
		batch(hold("gpu1.temp0", ""), at(2), gone(held)),
		batch(tick, at(3), set(hotTemp, "60.5"), over(critical, "60.5"), over(warm, "60.5")),
		batch(tick, at(4), set(hotPower, "700")))
	if v, ok := m.View().Value(critical); ok || v != (machine.Value{}) {
		t.Errorf("a limit that is over reads %+v, %v", v, ok)
	}
}

// A signal of a part that is out reads nothing, so what it was past is over with no reading, and stands anew once it reads again.
func TestLimitLost(t *testing.T) {
	m := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"))
	seq := m.View().Seq()
	applied(t, m, cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent}))
	got := changes(since(t, m, seq)[0])
	if !slices.Contains(got, gone(critical)) || !slices.Contains(got, gone(warm)) {
		t.Errorf("a part pulled past its limits changes %+v", got)
	}
	applied(t, m, cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent, Clear: true}))
	wantHeld(t, m, "back in, and held", "l:gpu1.temp0.upper-caution=95", "l:gpu1.temp0.upper-critical=95")
}

func TestLimitAtStart(t *testing.T) {
	state := hotOn()
	state[hotTemp] = valid("91")
	m, clk := driven(t, rigOpts{hw: hotHardware(), state: state})
	wantHeld(t, m, "at the start", "l:gpu1.temp0.upper-caution=91", "l:gpu1.temp0.upper-critical=91")
	if b := allBatches(t, m); len(b) > 0 {
		t.Errorf("the start publishes %+v", b)
	}
	wantValue(t, m, statekey.LimitNumber("gpu1.temp0", statekey.UpperCritical), "90", "a number that no capture shows")
	clk.Advance(time.Second)
	wantHeld(t, m, "once it is sampled")
}

func TestLimitNumbers(t *testing.T) {
	number := statekey.LimitNumber("gpu1.temp0", statekey.UpperCritical)
	hardware := func(critical string) *platform.Hardware {
		hw := hotHardware()
		r := hw.Limits["gpu-hot"]
		r.UpperCritical = limitOf(critical)
		hw.Limits["gpu-hot"] = r
		return hw
	}
	for _, c := range []struct {
		stated, start string
		want          error
	}{{platform.Captured, "80", nil}, {platform.Captured, "", machine.ErrLimitNumber},
		{platform.Captured, "hot", machine.ErrLimitNumber},
		{"90", "90.0", nil}, {"90", "80", machine.ErrLimitNumber}, {platform.Captured, "unread", machine.ErrLimitNumber}} {
		state := hotOn()
		if c.start != "" {
			state[number] = valid(c.start)
		}
		if c.start == "unread" {
			state[number] = machine.Value{Text: "80", Validity: machine.NotSampled}
		}
		m, err := machine.New(machine.Config{SKU: "rig", Hardware: hardware(c.stated), State: state,
			Clock: clock.NewDriven(epoch), History: 1 << 8})
		if m != nil {
			wantValue(t, m, number, c.start, "the number as it was captured")
			m.Stop()
		}
		if !errors.Is(err, c.want) || (err != nil) != (c.want != nil) || err != nil && !errors.Is(err, machine.ErrConfig) {
			t.Errorf("a limit of %s that starts at %q: %v, want %v", c.stated, c.start, err, c.want)
		}
	}
}

// TestLimitOfLevel moves a state to a machine of a level that has other numbers.
func TestLimitOfLevel(t *testing.T) {
	number := statekey.LimitNumber("gpu1.temp0", statekey.UpperCritical)
	level := func(critical string) *machine.Core {
		hw := ratedHardware()
		r := hw.Limits["gpu-hot"]
		r.UpperCritical = limitOf(platform.Captured)
		hw.Limits["gpu-hot"] = r
		state := hotOn()
		state[number] = valid(critical)
		return build(t, rigOpts{hw: hw, state: state})
	}
	for _, c := range []struct {
		name, from, to, reads, health string
		want                          []string
	}{
		{"a lower one", "90", "87", "88", statekey.HealthCritical,
			[]string{"l:gpu1.temp0.upper-caution=88", "l:gpu1.temp0.upper-critical=88"}},
		{"a higher one", "86", "89", "88", statekey.HealthWarning, []string{"l:gpu1.temp0.upper-caution=88"}},
	} {
		from, to := level(c.from), level(c.to)
		applied(t, from, hold("gpu1.temp0", c.reads))
		mustRestore(t, to, saved(t, from))
		wantValue(t, to, number, c.to, c.name)
		wantHeld(t, to, c.name, c.want...)
		wantValue(t, to, gpuHealth, c.health, c.name)
	}
}

// A signal that is there again goes by the limits as the acts before it left them.
func TestLimitOfTheActBefore(t *testing.T) {
	hw := hotHardware()
	hw.Signals["mem1.speed"] = platform.Signal{From: "past(bay.temp0.upper-caution, 100, 40)"}
	m := build(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, remove("mem1"), cmd(operator, machine.Together{Acts: []machine.Act{hold("bay.temp0", "45").Act,
		putBack("mem1").Act}}))
	wantValue(t, m, "q:mem1.speed", "100", "as it is put back")
}

// A count has more digits than a number may.
func TestLimitOfACount(t *testing.T) {
	hw := hotHardware()
	hw.Signals["bay.starts"] = platform.Signal{From: "counter(1)"}
	hw.Limits["bay-old"] = platform.LimitRule{Of: "bay.starts", From: platform.Invented, UpperCaution: limitOf("1000")}
	state := hotOn()
	state["q:bay.starts"] = valid("18446744073709551000")
	wantHeld(t, build(t, rigOpts{hw: hw, state: state}), "at the start", "l:bay.starts.upper-caution=18446744073709551000")
}

func TestTurnedOff(t *testing.T) {
	off := cmd(sched, machine.Power{Computer: "host", Op: machine.Off})
	t.Run("past a guard, at the tick, and again as often as it is turned on", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn(),
			delays: map[string]machine.Delays{"host": {Off: time.Minute}}})
		mustDo(t, m, cmd(bmc, machine.Power{Computer: "host", Op: machine.Off}), machine.Refused)
		applied(t, m, hold("bay.temp0", "60"))
		wantValue(t, m, hostPower, statekey.PowerOn, "before the tick")
		for n := range 2 {
			clk.Advance(time.Second)
			wantValue(t, m, hostPower, statekey.PowerOff, "at the tick")
			if b := allBatches(t, m); b[len(b)-1].Cause != off {
				t.Errorf("it is the act of %+v", b[len(b)-1].Cause)
			}
			wantValue(t, m, hostResets, fmt.Sprint(n+1), "the power that went is counted")
			if cuts := machine.PowerCuts(m.View(), "host"); cuts != uint64(n+1) {
				t.Errorf("%d power cuts, want %d", cuts, n+1)
			}
			applied(t, m, cmd(bmc, machine.Power{Computer: "host", Op: machine.On}))
		}
	})
	t.Run("one that is off stays off, and no batch says so again", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
		applied(t, m, hold("bay.temp0", "60"))
		clk.Advance(2 * time.Second)
		seq := m.View().Seq()
		clk.Advance(5 * time.Second)
		if b := since(t, m, seq); len(b) > 0 {
			t.Errorf("further batches: %+v", b)
		}
		applied(t, m, hold("bay.temp0", "20"))
		clk.Advance(5 * time.Second)
		wantValue(t, m, hostPower, statekey.PowerOff, "cool again")
	})
	t.Run("in the middle of a cycle", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn(), delays: map[string]machine.Delays{"host": {
			Resets: map[machine.ResetClass]time.Duration{machine.DCCycle: 5 * time.Second}}}})
		applied(t, m, cmd(bmc, machine.Reset{Target: "host", Class: machine.DCCycle}), hold("bay.temp0", "60"))
		clk.Advance(time.Minute)
		wantValue(t, m, hostPower, statekey.PowerOff, "after the cycle was due to end")
		wantValue(t, m, nodePower, statekey.Standby, "after the cycle was due to end")
		for _, b := range allBatches(t, m) {
			if slices.Contains(changes(b), machine.Change{Key: hostPower, Value: valid(statekey.PowerOn)}) {
				t.Errorf("the host is turned on by %+v", b.Cause)
			}
		}
	})
	t.Run("one whose guest went down to start again, which it then does not", func(t *testing.T) {
		state := hotOn()
		state[hostBoot] = valid(complete)
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: state, hosts: none(machine.OSHonours),
			delays: map[string]machine.Delays{"host": {Off: time.Minute}}})
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		applied(t, m, restart, turnedOff(1), hold("bay.temp0", "60")) // the power goes a minute after the guest does
		clk.Advance(time.Second)
		if got := b.Orders(t, 3)[2]; got.Op != backend.Kill {
			t.Errorf("the backend is given %+v, want the end of its guest", got)
		}
		clk.Advance(time.Hour)
		wantValue(t, m, hostPower, statekey.PowerOff, "an hour after the restart was asked for")
		wantValue(t, m, hostResets, "1", "an hour after the restart was asked for")
	})
	t.Run("a link behind a bridge without power, which is no matter while the computer is off", func(t *testing.T) {
		o := busOpts(t)
		o.hw.Limits = map[string]platform.LimitRule{"card-hot": {Of: "card1.temp", From: platform.Invented,
			UpperFatal: limitOf("90"), TurnsOff: map[string]string{statekey.UpperFatal: "host"}}}
		o.state[pw("sw1")] = valid(statekey.PowerOff)
		m, clk := driven(t, o)
		width := statekey.Region("card1", statekey.LinkWidth)
		wantValue(t, m, width, "0", "with its bridge off")
		applied(t, m, hold("card1.temp", "95"))
		clk.Advance(time.Second)
		wantValue(t, m, hostPower, statekey.PowerOff, "past the limit")
		wantValue(t, m, width, "16", "with the computer off")
	})
	t.Run("a limit that turns nothing off", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
		applied(t, m, hold("bay.temp0", "59.9"))
		clk.Advance(3 * time.Second)
		wantValue(t, m, hostPower, statekey.PowerOn, "below the fatal limit")
	})
}

func healthOf(m machine.Machine) string {
	var out []string
	for _, k := range []statekey.Key{gpuGiven, gpuHealth, gpuKept, "host.health", "host.health-rollup", "gpu1.health-rollup",
		"mem1.health-rollup", "node.health-rollup"} {
		v, ok := m.View().Value(k)
		if !ok {
			v.Text = "none"
		}
		out = append(out, v.Text)
	}
	return strings.Join(out, " ")
}

func TestRatedHealth(t *testing.T) {
	condition := func(part, health string) machine.Command {
		return cmd(operator, machine.Condition{Component: part, Health: health})
	}
	cable := func(on bool) machine.Command {
		return cmd(operator, machine.Cable{Computer: "host", Port: "P1", Out: !on})
	}
	m := build(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	for _, s := range []struct {
		name string
		do   []machine.Command
		want string // condition, health, kept and rollup of the GPU between those of the host, its memory's rollup, the node's
	}{
		{"at the start", nil, "ok ok none ok ok ok ok ok"},
		{"a warning", []machine.Command{hold("gpu1.temp0", "86")}, "ok warning warning ok warning warning ok warning"},
		{"the worst of two rules", []machine.Command{hold("gpu1.temp0", "95")},
			"ok critical critical ok critical critical ok critical"},
		{"an operator's beside it", []machine.Command{condition("gpu1", statekey.HealthWarning)},
			"warning critical critical ok critical critical ok critical"},
		{"the limit is over and the operator's stays", []machine.Command{hold("gpu1.temp0", "50")},
			"warning warning critical ok warning warning ok warning"},
		{"the operator's is over", []machine.Command{condition("gpu1", statekey.HealthOK)}, "ok ok critical ok ok ok ok ok"},
		{"a part that no rule is of", []machine.Command{condition("mem1", statekey.HealthWarning)},
			"ok ok critical ok warning warning warning warning"},
		{"that part out, which counts by its rule alone",
			[]machine.Command{cmd(operator, machine.Fault{Target: "mem1", Name: statekey.FaultAbsent})},
			"ok ok critical critical critical ok ok critical"},
		{"and in again", []machine.Command{condition("mem1", statekey.HealthOK),
			cmd(operator, machine.Fault{Target: "mem1", Name: statekey.FaultAbsent, Clear: true})},
			"ok ok critical ok ok ok ok ok"},
		{"a cable out", []machine.Command{cable(false)}, "ok ok critical warning warning ok ok warning"},
		{"and in", []machine.Command{cable(true)}, "ok ok critical ok ok ok ok ok"},
		{"a computer's condition", []machine.Command{condition("host", statekey.HealthCritical)},
			"ok ok critical critical critical ok ok critical"},
		{"its end", []machine.Command{condition("host", statekey.HealthOK)}, "ok ok critical ok ok ok ok ok"},
	} {
		applied(t, m, s.do...)
		if got := healthOf(m); got != s.want {
			t.Errorf("%s: %s, want %s", s.name, got, s.want)
		}
		if _, err := m.Prepare(bytes.NewReader(saved(t, m))); err != nil {
			t.Errorf("%s: its own snapshot is refused: %v", s.name, err)
		}
	}
	plain := build(t, rigOpts{hw: hotHardware(), state: hotOn()})
	mustDo(t, plain, condition("host", statekey.HealthCritical), machine.Invalid)
	applied(t, plain, hold("gpu1.temp0", "95"))
	if got, want := healthOf(plain), strings.TrimSpace(strings.Repeat("none ", 8)); got != want {
		t.Errorf("without rules: %s", got)
	}
}

// An event that ends a condition and a kept health leaves what the rules still give.
func TestRatedHealthCleared(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"), cmd(operator, machine.Condition{Component: "gpu1", Health: statekey.HealthWarning}),
		cmd(operator, machine.Fault{Target: "psu1", Name: statekey.FaultAbsent}),
		cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle}))
	if got := read(m.View(), gpuGiven, gpuHealth, gpuKept); got[gpuGiven] != valid("ok") || got[gpuHealth] != got[gpuKept] {
		t.Errorf("after a cycle: %+v", got)
	}
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}))
	clk.Advance(time.Second)
	if got := read(m.View(), gpuGiven, gpuHealth, gpuKept); got[gpuHealth] != valid("ok") || got[gpuKept] != valid("ok") {
		t.Errorf("with no power, so that nothing is hot: %+v", got)
	}
}

func TestLimitSnapshot(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95.0"))
	once := saved(t, m)
	applied(t, m, hold("gpu1.temp0", "96.0"))
	blob := saved(t, m)
	t.Run("a restore holds what stood, and tells its end once", func(t *testing.T) {
		applied(t, m, hold("gpu1.temp0", ""))
		clk.Advance(3 * time.Second)
		wantHeld(t, m, "cool again")
		h := &recorder{}
		m.Hook("bmc", h)
		mustRestore(t, m, blob)
		wantHeld(t, m, "restored", "l:gpu1.temp0.upper-caution=95.0", "l:gpu1.temp0.upper-critical=95.0")
		if len(h.told) > 0 {
			t.Errorf("a hook is told of the restore: %+v", h.told)
		}
		seq := m.View().Seq()
		applied(t, m, hold("gpu1.temp0", "50"))
		if n := strings.Count(fmt.Sprint(since(t, m, seq)), "{"+critical.String()); n != 1 {
			t.Errorf("its end is told %d times", n)
		}
	})
	t.Run("what one says of limits and healths is only what its readings and causes give", func(t *testing.T) {
		mustRestore(t, m, once)
		whole := holding(t, m)
		for name, edit := range map[string][2]string{
			"a limit that is passed and not held": {`"l:gpu1.temp0.upper-caution":{"text":"` +
				statekey.SinceText(epoch, "95.0") + `","validity":"valid"},`, ``},
			"a limit that does not say since when it is passed": {`"l:gpu1.temp0.upper-caution":{"text":"` +
				statekey.SinceText(epoch, "95.0"), `"l:gpu1.temp0.upper-caution":{"text":"95.0`},
			"another number than the hardware's": {`"q:gpu1.temp0.upper-critical":{"text":"90"`,
				`"q:gpu1.temp0.upper-critical":{"text":"100"`},
			"a health better than its causes": {`"gpu1.health":{"text":"critical"`, `"gpu1.health":{"text":"warning"`},
			"a rollup better than what is below": {`"node.health-rollup":{"text":"critical"`,
				`"node.health-rollup":{"text":"ok"`},
		} {
			other := strings.Replace(string(once), edit[0], edit[1], 1)
			if other == string(once) {
				t.Fatalf("%s: the snapshot has not %s", name, edit[0])
			}
			mustRestore(t, m, []byte(other))
			if got := holding(t, m); !maps.Equal(got, whole) {
				t.Errorf("%s: the machine holds %v, want %v", name, got, whole)
			}
		}
	})
}
