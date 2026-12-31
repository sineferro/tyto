// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// A new part has nothing of what the old one read, was past or kept, but for what still worsens it.
func TestRatedReplace(t *testing.T) {
	state := hotOn()
	state[gpuSerial] = valid("SN-0000")
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: state})
	replace := cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-0001"})
	applied(t, m, hold("gpu1.temp0", "95"))
	seq := m.View().Seq()
	applied(t, m, replace)
	const cool = "ok ok ok ok ok ok ok ok" // as healthOf lists them
	if got := healthOf(m); got != cool {
		t.Errorf("as it is replaced: %s", got)
	}
	wantHeld(t, m, "as it is replaced")
	for _, c := range changes(since(t, m, seq)[0]) {
		if c.Key == critical && c.Value != valid("60.5") {
			t.Errorf("the old part's limit is over with %+v, want the reading of the new part", c.Value)
		}
	}
	clk.Advance(time.Second)
	wantValue(t, m, hotTemp, "60.5", "a second later")
	if got := healthOf(m); got != cool {
		t.Errorf("a second later: %s", got)
	}
	t.Run("while its cause lasts", func(t *testing.T) {
		hw := ratedHardware()
		hw.Alarms["gpu-lost-supply"] = whileOut("psu1", "gpu1", statekey.HealthWarning)
		for _, given := range []string{statekey.HealthOK, statekey.HealthCritical} {
			m := build(t, rigOpts{hw: hw, state: state})
			applied(t, m, cmd(operator, machine.Condition{Component: "gpu1", Health: given}),
				cmd(operator, machine.Fault{Target: "psu1", Name: statekey.FaultAbsent}), replace)
			if got := read(m.View(), gpuGiven, gpuHealth, gpuKept); got[gpuGiven] != valid("ok") ||
				got[gpuHealth] != valid("warning") || got[gpuKept] != valid("warning") {
				t.Errorf("in place of one that was %s the new part has %+v, want what its cause gives", given, got)
			}
		}
	})
}

// A start may show other healths than the alarms give, as a real one has parts that no hardware file lists. One that is worse
// lasts, and one that is better gives way to what the alarms give.
func TestRatedStart(t *testing.T) {
	const hostRollup, nodeRollup = statekey.Key("host.health-rollup"), statekey.Key("node.health-rollup")
	type unlike = []machine.Unlike
	type shown = map[statekey.Key]string
	for _, c := range []struct {
		name  string
		state shown
		want  string // as healthOf lists them
		cool  string // and once the GPU is cool, "" for the same
		tells unlike
	}{
		{"nothing shown", nil, "ok ok none ok ok ok ok ok", "", nil},
		{"as the alarms give", shown{gpuHealth: "critical", hotTemp: "95", hostRollup: "critical"},
			"ok critical none ok critical critical ok critical", "ok ok none ok ok ok ok ok", nil},
		{"a part worse than the alarms give, hot too", shown{gpuHealth: "critical", hotTemp: "86"},
			"critical critical none ok critical critical ok critical", "",
			unlike{{Key: gpuHealth, Shown: "critical", Given: "warning"}}},
		{"a part better than the alarms give", shown{gpuHealth: "ok", hotTemp: "95"},
			"ok critical none ok critical critical ok critical", "ok ok none ok ok ok ok ok",
			unlike{{Key: gpuHealth, Shown: "ok", Given: "critical", By: []string{"gpu-hot-part"}}}},
		{"a rollup worse than its parts", shown{hostRollup: "warning"}, "ok ok none ok warning ok ok ok", "",
			unlike{{Key: hostRollup, Shown: "warning", Given: "ok"}}},
		{"a rollup worse than its parts, one of them hot", shown{hostRollup: "critical", hotTemp: "86"},
			"ok warning none ok critical warning ok warning", "ok ok none ok critical ok ok ok",
			unlike{{Key: hostRollup, Shown: "critical", Given: "warning"}}},
		{"rollups better than their parts", shown{hostRollup: "warning", nodeRollup: "ok", hotTemp: "95"},
			"ok critical none ok critical critical ok critical", "ok ok none ok ok ok ok ok",
			unlike{{Key: hostRollup, Shown: "warning", Given: "critical", By: []string{"gpu1"}},
				{Key: nodeRollup, Shown: "ok", Given: "critical", By: []string{"gpu1"}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := hotOn()
			for k, v := range c.state {
				state[k] = valid(v)
			}
			m := build(t, rigOpts{hw: ratedHardware(), state: state})
			if got := healthOf(m); got != c.want {
				t.Errorf("it starts with %s, want %s", got, c.want)
			}
			if got := m.Unlike(); !reflect.DeepEqual(got, c.tells) {
				t.Errorf("it tells of %+v, want %+v", got, c.tells)
			}
			again := build(t, rigOpts{hw: ratedHardware(), state: state})
			mustRestore(t, again, saved(t, m))
			for _, m := range []*machine.Core{m, again} {
				applied(t, m, hold("gpu1.temp0", "95"), hold("gpu1.temp0", "50"))
				got, want := strings.Fields(healthOf(m)), strings.Fields(c.cool)
				if c.cool == "" {
					want = strings.Fields(c.want)
				}
				if got[2], want[2] = "", ""; !reflect.DeepEqual(got, want) { // the kept health is no matter here
					t.Errorf("hot and cool again it has %v, want %v", got, want)
				}
			}
		})
	}
}

// A health that the capture shows, and that an alarm which is off would give, is no cause of its own: with the alarm off nobody
// tells of it, and with the alarm on again it ends with what caused it.
func TestStartWithAlarmsOff(t *testing.T) {
	const hostRollup = statekey.Key("host.health-rollup")
	for _, c := range []struct {
		name              string
		temp, shown       string
		start, cool, tell string // the health and the host's rollup at the start, those once all is on and cool, and what is Off
	}{
		{"what the alarm would give", "95", "critical", "ok ok", "ok ok", "gpu1.health=ok host.health-rollup=ok"},
		{"less than it would give", "95", "warning", "ok ok", "ok ok", "gpu1.health=ok host.health-rollup=ok"},
		{"more than it would give", "86", "critical", "critical critical", "critical critical", ""},
	} {
		for how, off := range map[string]func(*platform.Hardware) bool{
			"all off": func(*platform.Hardware) bool { return true },
			"each off": func(hw *platform.Hardware) bool {
				for name, a := range hw.Alarms {
					a.Enabled = new(false)
					hw.Alarms[name] = a
				}
				return false
			},
		} {
			t.Run(c.name+", "+how, func(t *testing.T) {
				state, hw := hotOn(), ratedHardware()
				state[hotTemp], state[gpuHealth], state[hostRollup] = valid(c.temp), valid(c.shown), valid(c.shown)
				m, err := machine.New(machine.Config{SKU: "hot", Hardware: hw, State: state, Clock: clock.NewDriven(epoch),
					History: 1 << 10, AlarmsOff: off(hw)})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(m.Stop)
				shows := func() string {
					got := read(m.View(), gpuHealth, hostRollup)
					return got[gpuHealth].Text + " " + got[hostRollup].Text
				}
				if got := shows(); got != c.start {
					t.Errorf("it starts with %s, want %s", got, c.start)
				}
				var tell []string
				for _, u := range m.Unlike() {
					if u.Off {
						tell = append(tell, u.Key.String()+"="+u.Given)
					}
				}
				if got := strings.Join(tell, " "); got != c.tell {
					t.Errorf("it tells of %q as of alarms that are off, want %q", got, c.tell)
				}
				applied(t, m, enable("", true))
				wantValue(t, m, gpuHealth, "critical", "all on")
				applied(t, m, hold("gpu1.temp0", "50"))
				if got := shows(); got != c.cool {
					t.Errorf("all on and cool it has %s, want %s", got, c.cool)
				}
			})
		}
	}
}

// What a part keeps ends with the event that ends it, though nothing else changes.
func TestRatedKeptAlone(t *testing.T) {
	hw := ratedHardware()
	hw.Faults.KeptClearedOn = []string{"reseat"}
	m := build(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"), hold("gpu1.temp0", "50"))
	wantValue(t, m, gpuKept, statekey.HealthCritical, "cool again")
	applied(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}))
	wantValue(t, m, gpuKept, statekey.HealthOK, "seated again")
}

// An act after a replace, in the same instant, is of the new part, which keeps what that makes of it.
func TestRatedKeptPastTheReplace(t *testing.T) {
	state := hotOn()
	state[gpuSerial] = valid("SN-0000")
	m := build(t, rigOpts{hw: ratedHardware(), state: state})
	applied(t, m, cmd(operator, machine.Together{Acts: []machine.Act{machine.Replace{Component: "gpu1", Serial: "SN-0001"},
		machine.Condition{Component: "gpu1", Health: statekey.HealthCritical},
		machine.Condition{Component: "gpu1", Health: statekey.HealthOK}}}))
	wantValue(t, m, gpuHealth, statekey.HealthOK, "after the act")
	wantValue(t, m, gpuKept, statekey.HealthCritical, "after the act")
}

// A guard in the act that ends a condition finds the part healthy.
func TestRatedGuard(t *testing.T) {
	o := busOpts(t)
	o.hw.Alarms = map[string]platform.Alarm{"card-out": whileOut("card2", "sw1", statekey.HealthWarning)}
	o.hw.Faults.ConditionClearedOn = []string{"ac-loss"}
	m := build(t, o)
	applied(t, m, cmd(operator, machine.Condition{Component: "sw1", Health: statekey.HealthCritical}),
		cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle}))
	wantValue(t, m, pw("sw1"), statekey.PowerOn, "after the cycle")
}
