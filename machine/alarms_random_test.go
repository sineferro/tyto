// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// busyAlarms has alarms that act at once and that wait, by limits, faults, powers and the healths that other alarms give.
func busyAlarms() *platform.Hardware {
	hw := ratedHardware()
	silent := func(key, is string, wait time.Duration) platform.Alarm {
		return platform.Alarm{When: platform.AlarmCause{Key: key, Is: is}, For: platform.Span(wait), Log: []platform.AlarmLog{}}
	}
	hw.Alarms["hot-long"] = alarm("l:gpu1.temp0.upper-critical", "gpu1", "critical", 3*time.Second)
	hw.Alarms["psu-long"] = alarm("f:psu1.absent", "host", "warning", 5*time.Second)
	hw.Alarms["ill"] = silent("gpu1.health", "critical", 0)
	hw.Alarms["ill-long"] = silent("{part*}.health", "critical", 2*time.Second)
	hw.Alarms["any-health"] = silent("gpu1.health", "", 0)
	hw.Alarms["dark"] = silent("{part*}.power", "off", time.Second)
	return hw
}

// alarmAct is an act that a cause may come or go by, or one on an alarm.
func alarmAct(r *rand.Rand) machine.Command {
	part, health := pick(r, "psu1", "mem1"), pick(r, statekey.Healths...)
	name := pick(r, "gpu-hot-part", "gpu-warm", "mem-out", "hot-long", "psu-long", "ill", "ill-long", "any-health", "mine",
		"other")
	switch r.IntN(10) {
	case 0, 1:
		return hold("gpu1.temp0", pick(r, "95", "90", "87", "86", "50"))
	case 2:
		return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent})
	case 3:
		return cmd(operator, machine.Replace{Component: part})
	case 4:
		return enable(pick(r, name, name, name, name, name, ""), r.IntN(3) > 0)
	case 5:
		a := pick(r, alarm("f:{part*}.absent", "gpu1", "warning", time.Duration(r.IntN(3))*time.Second),
			platform.Alarm{When: platform.AlarmCause{Past: "gpu1.temp0.upper-{limit*}"},
				Health: &platform.AlarmHealth{Of: "psu1", Is: "critical"}},
			alarm("host.cable.{port*}", "mem1", "critical", time.Second),
			platform.Alarm{When: platform.AlarmCause{Key: "{part*}.health-rollup", Is: "critical"}, Log: []platform.AlarmLog{}},
			platform.Alarm{When: platform.AlarmCause{Key: "{part*}.condition", Is: "critical"}, Log: []platform.AlarmLog{}},
			platform.Alarm{When: platform.AlarmCause{Key: "{part*}.{what*}", Is: pick(r, "off", "critical")},
				Log: []platform.AlarmLog{}})
		if r.IntN(4) == 0 {
			a.Enabled = new(false)
		}
		return setAlarm(name, a)
	case 6:
		return cmd(operator, machine.ClearAlarm{Name: name})
	case 7:
		return cmd(operator, machine.Condition{Component: "gpu1", Health: health})
	case 8:
		return cmd(operator, machine.Power{Computer: "host", Op: pick(r, machine.On, machine.Off)})
	}
	return cmd(operator, machine.Feed{Feed: "feed-a", On: r.IntN(3) > 0})
}

// keptAsAnew holds what m keeps of its alarms to the same worked out from nothing.
func keptAsAnew(t *testing.T, m *machine.Core) {
	t.Helper()
	if kept, anew := m.KeptAlarms(); !reflect.DeepEqual(kept, anew) {
		t.Errorf("of its alarms the machine keeps\n%+v\nand from nothing they come to\n%+v", kept, anew)
	}
}

// asCaused holds m to what its alarms say: one that is on stands or waits by each key that holds its cause, and by no other, one
// that is off by none, and what is rated has the worst of its condition and of what stands.
func asCaused(t *testing.T, m *machine.Core) {
	t.Helper()
	keptAsAnew(t, m)
	v, parts := m.View(), partsOf(m.Compared())
	worst := map[string]string{}
	rank := func(health string) int { return slices.Index(statekey.Healths, health) }
	for _, a := range v.Alarms() {
		for _, p := range parts[a.Name] {
			is, held := v.Value(p.Key)
			causes, waits := a.On() && held && is.Validity == machine.Valid && a.Holds(is.Text), !p.Due.IsZero()
			if causes != (p.Stands || waits) || waits && (p.Stands || a.For == 0) {
				t.Errorf("%s is %+v, while its key holds %+v and it is on: %t", a.Name, p, is, a.On())
			}
			if p.Stands && a.For == 0 && p.Key.Class() != statekey.LimitKey && p.Value != is.Text {
				t.Errorf("%s stands at %q, while %s holds %q", a.Name, p.Value, p.Key, is.Text)
			}
			if of := a.Worsens(p.Key); of != "" && p.Stands && rank(a.Health.Is) > rank(worst[of]) {
				worst[of] = a.Health.Is
			}
		}
	}
	for _, owner := range []string{"gpu1", "mem1", "psu1", "host"} {
		condition, rated := v.Value(statekey.Region(owner, statekey.Condition))
		want := worst[owner]
		if rank(condition.Text) > rank(want) {
			want = condition.Text
		}
		if is, _ := v.Value(statekey.Region(owner, statekey.HealthRegion)); rated && is.Text != want {
			t.Errorf("%s is %s, want %s of its condition %s and its alarms", owner, is.Text, want, condition.Text)
		}
	}
}

// Whatever happened to a machine, its alarms and healths are what the state it is in gives, and the same whether the clock went
// at once or a second at a time.
func TestAlarmsAtRandom(t *testing.T) {
	t.Parallel()
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 2))
		m, clk := driven(t, rigOpts{hw: busyAlarms(), state: hotOn()})
		slow, slowClk := driven(t, rigOpts{hw: busyAlarms(), state: hotOn()})
		var walked []string
		for range 30 {
			c, wait := alarmAct(r), r.IntN(4)
			walked = append(walked, fmt.Sprintf("%T%+v, then %ds", c.Act, c.Act, wait))
			before := m.View()
			stood := before.Standing()
			if one, other := m.Do(c), slow.Do(c); one != other {
				t.Errorf("the machines answer %+v and %+v", one, other)
			}
			if now := before.Standing(); !slices.Equal(now, stood) {
				t.Errorf("a view had %v standing and has %v once the machine went on", stood, now)
			}
			asCaused(t, m)
			clk.Advance(time.Duration(wait) * time.Second)
			for range wait {
				slowClk.Advance(time.Second)
			}
			asCaused(t, m)
			if one, other := holding(t, m), holding(t, slow); !reflect.DeepEqual(one, other) {
				t.Errorf("at once the machine is\n%v\nand a second at a time\n%v", one, other)
			}
			if t.Failed() {
				t.Fatalf("seed %d, after\n%q", seed, walked)
			}
		}
	}
}

// A snapshot has all that the alarms go on by.
func TestRestoredAlarmsGoOnTheSame(t *testing.T) {
	t.Parallel()
	goesOnTheSame(t, 10, alarmAct, func(seed uint64, clk clock.Clock) *machine.Core {
		return build(t, rigOpts{hw: busyAlarms(), state: hotOn(), clk: clk, seed: seed})
	})
}
