// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

const (
	hostSay = statekey.Key("host.health")
)

var dropPSU = cmd(operator, machine.Fault{Target: "psu1", Name: statekey.FaultAbsent})

// alarm waits for key and worsens the health of the part of.
func alarm(key, of, is string, wait time.Duration) platform.Alarm {
	return platform.Alarm{When: platform.AlarmCause{Key: key}, For: platform.Span(wait), Health: &platform.AlarmHealth{Of: of,
		Is: is}}
}

func setAlarm(name string, a platform.Alarm) machine.Command {
	return cmd(operator, machine.SetAlarm{Name: name, Alarm: a})
}

func enable(name string, on bool) machine.Command {
	return cmd(operator, machine.EnableAlarm{Name: name, On: on})
}

// standing are the alarms that stand in m, each as <alarm>:<key> <since> <value>.
func standing(m *machine.Core) string {
	var out []string
	v := m.View()
	for _, k := range v.Standing() {
		held, _ := v.Value(k)
		since, value, _ := statekey.Since(held.Text)
		out = append(out, strings.TrimPrefix(k.String(), "a:")+" "+since.Sub(epoch).String()+" "+value)
	}
	return strings.Join(out, ", ")
}

func wantStanding(t testing.TB, m *machine.Core, why, want string) {
	t.Helper()
	if got := standing(m); got != want {
		t.Errorf("%s: %q stands, want %q", why, got, want)
	}
}

// ended are the alarms that are over in the batches after seq, each with the validity of what it was over at.
func ended(t testing.TB, m *machine.Core, seq uint64) []string {
	t.Helper()
	var out []string
	for _, b := range since(t, m, seq) {
		for _, c := range changes(b) {
			if c.Gone && c.Key.Class() == statekey.AlarmKey {
				out = append(out, c.Key.String()+"="+c.Value.Text+"/"+string(c.Value.Validity))
			}
		}
	}
	return out
}

// An alarm stands from the change of its cause on, at what the cause then held, until that is over, which is told with what
// is back.
func TestAlarmStands(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	clk.Advance(2 * time.Second)
	applied(t, m, hold("gpu1.temp0", "95.0"))
	const both = "gpu-hot-part:l:gpu1.temp0.upper-critical 2s 95.0, gpu-warm:l:gpu1.temp0.upper-caution 2s 95.0"
	wantStanding(t, m, "hot", both)
	clk.Advance(time.Second)
	applied(t, m, hold("gpu1.temp0", "96.0"))
	wantStanding(t, m, "hotter", both)
	seq := m.View().Seq()
	applied(t, m, hold("gpu1.temp0", "50"))
	wantStanding(t, m, "cool", "")
	want := []string{"a:gpu-hot-part:l:gpu1.temp0.upper-critical=50/valid", "a:gpu-warm:l:gpu1.temp0.upper-caution=50/valid"}
	got := ended(t, m, seq)
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("over: %v, want %v", got, want)
	}
}

// A cause that a value names holds at that alone.
func TestAlarmOfOneValue(t *testing.T) {
	hw := hotHardware()
	hw.Statechart["host"] = chart("", []string{statekey.PowerRegion, statekey.BootProgress}, nil, nil)
	hw.Alarms = map[string]platform.Alarm{"dark": {When: platform.AlarmCause{Key: "host.power", Is: "off"},
		Log: []platform.AlarmLog{}}}
	m, clk := driven(t, rigOpts{hw: hw, state: hotOn()})
	wantStanding(t, m, "on", "")
	applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
	wantStanding(t, m, "off", "dark:host.power 0s off")
	clk.Advance(time.Second)
}

// One advance of 30 s and thirty of one come to the same, and a cause that is over before is none.
func TestAlarmLasts(t *testing.T) {
	hw := ratedHardware()
	hw.Alarms = map[string]platform.Alarm{"long": alarm("l:gpu1.temp0.upper-critical", "gpu1", "critical", 30*time.Second)}
	run := func(steps int) []machine.Batch {
		m, clk := driven(t, rigOpts{hw: hw, state: hotOn()})
		applied(t, m, hold("gpu1.temp0", "95"))
		wantStanding(t, m, "at once", "")
		for range steps {
			clk.Advance(30 * time.Second / time.Duration(steps))
		}
		wantStanding(t, m, "past the wait", "long:l:gpu1.temp0.upper-critical 30s 95")
		wantValue(t, m, gpuHealth, "critical", "past the wait")
		return since(t, m, 0)
	}
	if one, thirty := run(1), run(30); !reflect.DeepEqual(one, thirty) {
		t.Errorf("one advance publishes %+v, thirty %+v", one, thirty)
	}
	m, clk := driven(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"))
	clk.Advance(29 * time.Second)
	applied(t, m, hold("gpu1.temp0", "50"), hold("gpu1.temp0", "95"))
	clk.Advance(29 * time.Second)
	wantStanding(t, m, "hot anew", "")
	clk.Advance(time.Second)
	wantStanding(t, m, "hot for the whole wait", "long:l:gpu1.temp0.upper-critical 59s 95")
}

// The last batch that a wait ends in names its alarm as the cause.
func TestAlarmDueCause(t *testing.T) {
	hw := ratedHardware()
	hw.Alarms = map[string]platform.Alarm{"long": alarm("f:psu1.absent", "host", "critical", time.Minute)}
	m, clk := driven(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, dropPSU)
	seq := m.View().Seq()
	clk.Advance(time.Minute)
	bs := since(t, m, seq)
	if want := (machine.Command{From: machine.Source{Kind: machine.Scheduler},
		Act: machine.AlarmDue{Name: "long"}}); len(bs) == 0 ||
		!reflect.DeepEqual(bs[len(bs)-1].Cause, want) {
		t.Errorf("batches %+v, want the last by %+v", bs, want)
	}
}

// An alarm may wait for the health that another gives.
func TestAlarmOfAHealth(t *testing.T) {
	hw := ratedHardware()
	hw.Alarms["sick"] = platform.Alarm{When: platform.AlarmCause{Key: "gpu1.health", Is: "critical"}, Log: []platform.AlarmLog{}}
	m := build(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"))
	if got := standing(m); !strings.Contains(got, "sick:gpu1.health 0s critical") {
		t.Errorf("%q stands, want the health's too", got)
	}
	applied(t, m, hold("gpu1.temp0", "50"))
	wantStanding(t, m, "cool", "")
}

func TestAlarmOff(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"))
	seq := m.View().Seq()
	applied(t, m, enable("gpu-hot-part", false), enable("gpu-warm", false))
	wantStanding(t, m, "turned off", "")
	wantValue(t, m, gpuHealth, "ok", "turned off")
	wantValue(t, m, gpuKept, "ok", "turned off")
	clk.Advance(time.Second)
	wantValue(t, m, hotPower, "400", "it throttles all the same")
	if got, want := ended(t, m, seq), []string{"a:gpu-hot-part:l:gpu1.temp0.upper-critical=/",
		"a:gpu-warm:l:gpu1.temp0.upper-caution=/"}; !slices.Equal(got, want) {
		t.Errorf("over: %v, want %v with nothing to tell", got, want)
	}
	applied(t, m, enable("gpu-hot-part", true))
	wantStanding(t, m, "on again", "gpu-hot-part:l:gpu1.temp0.upper-critical 1s 95")
	wantValue(t, m, gpuHealth, "critical", "on again")
	applied(t, m, enable("", false))
	wantStanding(t, m, "all turned off", "")
	for _, a := range m.View().Alarms() {
		if a.On() {
			t.Errorf("with all turned off %s is on", a.Name)
		}
	}
	applied(t, m, enable("", true), enable("gpu-warm", false))
	wantStanding(t, m, "all on again but one", "gpu-hot-part:l:gpu1.temp0.upper-critical 1s 95")
	if a := m.View().Alarms(); a[0].Name != "gpu-hot-part" || a[0].Given || !a[0].Own || !a[1].Given || a[1].On() {
		t.Errorf("alarms %+v, want the first as the platform's and the second given by an operator, off", a[:2])
	}
}

// With the alarms off from the start nothing tells, and the limits do all that the hardware does by them.
func TestAlarmsOff(t *testing.T) {
	clk := clock.NewDriven(epoch)
	hw := ratedHardware()
	hw.Statechart["host"] = chart("", []string{statekey.PowerRegion, statekey.BootProgress}, nil, nil)
	cfg := machine.Config{SKU: "hot", Hardware: hw, State: hotOn(), Clock: clk, History: 1 << 10,
		AlarmsOff: true}
	m, err := machine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	applied(t, m, hold("gpu1.temp0", "95"))
	wantStanding(t, m, "hot", "")
	clk.Advance(time.Second)
	wantValue(t, m, hotPower, "400", "it throttles")
	applied(t, m, enable("gpu-hot-part", true))
	wantValue(t, m, gpuHealth, "critical", "one turned on")
	applied(t, m, hold("bay.temp0", "61"))
	clk.Advance(time.Second)
	wantValue(t, m, hostPower, statekey.PowerOff, "past the limit that turns the host off")
}

func TestAlarmSet(t *testing.T) {
	t.Run("one set while its cause holds acts at once, and clearing it has all go back", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: hotHardware(), state: hotOn()})
		applied(t, m, dropPSU)
		out := holding(t, m)
		applied(t, m, setAlarm("mine", alarm("f:psu{n}.absent", "host", "warning", 0)))
		wantStanding(t, m, "set", "mine:f:psu1.absent 0s ")
		wantValue(t, m, hostSay, "warning", "set")
		applied(t, m, cmd(operator, machine.ClearAlarm{Name: "mine"}))
		if got := holding(t, m); !reflect.DeepEqual(got, out) {
			t.Errorf("cleared it holds %v, want %v", got, out)
		}
	})
	t.Run("one in place of the platform's goes back to that", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
		applied(t, m, hold("gpu1.temp0", "95"), setAlarm("gpu-hot-part", alarm("l:gpu1.temp0.upper-critical", "gpu1", "warning",
			0)))
		wantValue(t, m, gpuHealth, "warning", "changed")
		applied(t, m, cmd(operator, machine.ClearAlarm{Name: "gpu-hot-part"}))
		wantValue(t, m, gpuHealth, "critical", "cleared")
	})
	t.Run("the platform's own set again is no change", func(t *testing.T) {
		hw := ratedHardware()
		m, _ := driven(t, rigOpts{hw: hw, state: hotOn()})
		seq := m.View().Seq()
		applied(t, m, setAlarm("mem-out", hw.Alarms["mem-out"]), enable("mem-out", true), cmd(operator,
			machine.ClearAlarm{Name: "mem-out"}))
		nothingPublished(t, m, seq, "the platform's own")
	})
	t.Run("one that stands is told of anew as it is set again", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
		applied(t, m, hold("gpu1.temp0", "95"))
		seq := m.View().Seq()
		applied(t, m, setAlarm("gpu-hot-part", alarm("l:gpu1.temp0.upper-critical", "gpu1", "warning", 0)))
		if n := len(since(t, m, seq)[0].Events); n < 2 || !slices.ContainsFunc(changes(since(t, m, seq)[0]),
			func(c machine.Change) bool {
				return c.Key == statekey.Alarm("gpu-hot-part", critical) && !c.Gone
			}) {
			t.Errorf("changes %+v, want the alarm told of again", changes(since(t, m, seq)[0]))
		}
	})
	t.Run("refused", func(t *testing.T) {
		m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
		refusedAll(t, m, machine.Invalid, setAlarm("no name", alarm("f:psu1.absent", "host", "warning", 0)),
			setAlarm("nowhere", alarm("f:psu9.absent", "host", "warning", 0)),
			setAlarm("long", alarm("f:psu1.absent", "host", "warning", 25*time.Hour)),
			enable("nobody", true), cmd(operator, machine.ClearAlarm{Name: "nobody"}))
		defer machine.SetAlarmFits(1)()
		refusedAll(t, m, machine.Invalid, setAlarm("wide", alarm("{part*}.power", "host", "warning", 0)))
	})
}

// An alarm that another waits for stays while that one is there.
func TestAlarmNeeded(t *testing.T) {
	o := rigOpts{hw: hotHardware(), state: hotOn()}
	gives := func(of string) machine.Command { return setAlarm("gives", alarm("f:psu1.absent", of, "warning", 0)) }
	waits := setAlarm("waits", platform.Alarm{When: platform.AlarmCause{Key: string(hostSay), Is: "warning"},
		Log: []platform.AlarmLog{}})
	takes := func(name string) machine.Command { return cmd(operator, machine.ClearAlarm{Name: name}) }
	m, _ := driven(t, o)
	refusedAll(t, m, machine.Invalid, waits)
	applied(t, m, gives("host"), waits)
	seq := m.View().Seq()
	refusedBy(t, m, takes("gives"), "alarm-needed")
	refusedBy(t, m, gives("gpu1"), "alarm-needed")
	nothingPublished(t, m, seq, "what was refused")
	applied(t, m, enable("gives", false), setAlarm("other", alarm("f:psu1.absent", "gpu1", "warning", 0)))
	restoresInto(t, m, o, "with the one that gives the health turned off")
	applied(t, m, takes("waits"), takes("gives"))
	restoresInto(t, m, o, "with both cleared")
}

// The place of a property is known by the path that the capture has it under, by whichever way the machine comes to the alarm.
func TestAlarmPlaces(t *testing.T) {
	kept := func(held ...string) func(string) string {
		return func(path string) string {
			for _, h := range held {
				if strings.TrimSuffix(h, "/") == strings.TrimSuffix(path, "/") {
					return h
				}
			}
			return path
		}
	}
	setting := func(at string) platform.Alarm {
		a := alarm("f:psu{i}.absent", "host", "warning", 0)
		a.Set = []platform.AlarmSet{{At: at + "#/Name", To: platform.AlarmValue{RawMessage: []byte(`"out"`)}}}
		return a
	}
	for _, c := range []struct {
		name, at, want string
		held           []string
	}{
		{"as it is", "/psu1", "/psu1", []string{"/psu1"}},
		{"without the slash that the capture has", "/psu1", "/psu1/", []string{"/psu1/"}},
		{"with one that it has not", "/psu1/", "/psu1", []string{"/psu1"}},
		{"a hole, of which the capture has the second alone", "/psu{i}", "/psu{i}/", []string{"/psu2/"}},
		{"a hole, of which the first is as it is written", "/psu{i}", "/psu{i}", []string{"/psu1", "/psu2/"}},
		{"none that the capture has", "/psu{i}/", "/psu{i}/", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := ratedHardware()
			hw.Components["psu2"] = platform.Component{Kind: "psu"}
			hw.Alarms["own"] = setting(c.at)
			m, _ := driven(t, rigOpts{hw: hw, state: hotOn(), kept: kept(c.held...)})
			applied(t, m, setAlarm("mine", setting(c.at)))
			holds := func(when string, m *machine.Core) {
				t.Helper()
				for _, a := range m.View().Alarms() {
					if (a.Name == "own" || a.Name == "mine") && a.Set[0].At != c.want+"#/Name" {
						t.Errorf("%s: %s sets %s, want the path %s", when, a.Name, a.Set[0].At, c.want)
					}
				}
			}
			holds("taken", m)
			if hw.Alarms["own"].Set[0].At != c.at+"#/Name" {
				t.Error("the hardware that was given is another now")
			}
			from, _ := driven(t, rigOpts{hw: hw, state: hotOn()})
			applied(t, from, setAlarm("mine", setting(c.at)), enable("own", false))
			mustRestore(t, m, saved(t, from))
			holds("out of a snapshot that has it as it was written", m)
		})
	}
}

// What a part keeps of its health goes back with an alarm that raised it, also where no alarm of the platform is of the part, and
// not where something worse raised it. Of one as bad as the alarm's nothing tells which it was, and it goes back.
func TestAlarmTakenBackKept(t *testing.T) {
	condition := func(health string) machine.Command {
		return cmd(operator, machine.Condition{Component: "gpu1", Health: health})
	}
	mine := func(is string) machine.Command { return setAlarm("mine", alarm("f:psu1.absent", "gpu1", is, 0)) }
	clear := cmd(operator, machine.ClearAlarm{Name: "mine"})
	for _, c := range []struct {
		name string
		of   *platform.Hardware
		do   []machine.Command
		kept string
	}{
		{"of a part that no other alarm rates", hotHardware(), []machine.Command{mine("critical"), clear}, "ok"},
		{"of one that others rate", ratedHardware(), []machine.Command{mine("critical"), clear}, "ok"},
		{"beside another that stands", ratedHardware(),
			[]machine.Command{hold("gpu1.temp0", "86"), mine("critical"), clear}, "warning"},
		{"after a worse condition", ratedHardware(),
			[]machine.Command{condition("critical"), condition("ok"), mine("warning"), enable("mine", false)}, "critical"},
		{"after a worse condition, of a part that no other alarm rates", hotHardware(),
			[]machine.Command{condition("critical"), condition("ok"), mine("warning"), clear}, "critical"},
		{"after a condition as bad", ratedHardware(),
			[]machine.Command{condition("warning"), condition("ok"), mine("warning"), clear}, "ok"},
		{"with a condition as bad that lasts", ratedHardware(),
			[]machine.Command{mine("critical"), condition("critical"), clear}, "critical"},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := hotOn()
			state[gpuKept] = valid("ok")
			m, _ := driven(t, rigOpts{hw: c.of, state: state})
			applied(t, m, append([]machine.Command{dropPSU}, c.do...)...)
			wantValue(t, m, gpuKept, c.kept, "taken back")
		})
	}
}

func TestAlarmSnapshot(t *testing.T) {
	hw := ratedHardware()
	m, clk := driven(t, rigOpts{hw: hw, state: hotOn()})
	applied(t, m, setAlarm("later", alarm("f:psu1.absent", "host", "critical", 10*time.Second)), enable("gpu-warm", false),
		hold("gpu1.temp0", "95"), dropPSU)
	clk.Advance(4 * time.Second)
	blob := saved(t, m)
	again, clk2 := driven(t, rigOpts{hw: hw, state: hotOn()})
	mustRestore(t, again, blob)
	wantStanding(t, again, "restored", standing(m))
	if got, want := again.View().Alarms(), m.View().Alarms(); !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("restored it has %s, want %s", g, w)
	}
	clk2.Advance(5 * time.Second)
	wantValue(t, again, hostSay, "ok", "before the wait is over")
	clk2.Advance(time.Second)
	wantValue(t, again, hostSay, "critical", "once it is")
	for name, edit := range map[string]func(map[string]any){
		"an alarm that no operator can set": func(v map[string]any) {
			at := stateOf(v)["a:later"].(map[string]any)
			at["text"] = strings.Replace(at["text"].(string), "psu1", "psu9", 1)
		},
		"one that stands and that there is none of": func(v map[string]any) {
			stateOf(v)["a:none:f:psu1.absent"] = map[string]any{"text": statekey.SinceText(epoch, ""), "validity": "valid"}
		},
		"a wait of none": func(v map[string]any) {
			b, _ := json.Marshal(v)
			_ = json.Unmarshal([]byte(strings.ReplaceAll(string(b), "a:later:f:psu1.absent", "a:none:f:psu1.absent")), &v)
		},
	} {
		t.Run(name, func(t *testing.T) { tryRestore(t, mutate(t, blob, edit), machine.ErrSnapshot) })
	}
}

// partsOf are the parts of each alarm of c by its name.
func partsOf(c machine.Compared) map[string][]machine.AlarmPart {
	parts, of := map[string][]machine.AlarmPart{}, c.AlarmParts()
	for _, a := range c.Alarms() {
		parts[a.Name] = of(a)
	}
	return parts
}

// The parts that an alarm fits tell which of them stand, and which wait, all as they were at one instant.
func TestAlarmParts(t *testing.T) {
	m, clk := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, setAlarm("later", alarm("f:psu1.absent", "host", "critical", 10*time.Second)), hold("gpu1.temp0", "95"),
		dropPSU)
	clk.Advance(time.Second)
	then := m.Compared()
	want := map[string][]machine.AlarmPart{
		"gpu-hot-part": {{Key: critical, Stands: true, Since: epoch, Value: "95"}},
		"later":        {{Key: "f:psu1.absent", Due: epoch.Add(10 * time.Second)}},
		"mem-out":      {{Key: "f:mem1.absent"}},
	}
	check := func(when string, in machine.Compared) {
		t.Helper()
		for name, want := range want {
			if got := partsOf(in)[name]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %s fits %+v, want %+v", when, name, got, want)
			}
		}
	}
	check("while one waits", then)
	clk.Advance(9 * time.Second)
	applied(t, m, setAlarm("mem-out", alarm("f:psu1.absent", "host", "warning", time.Minute)))
	check("the same instant, asked later", then)
	want["later"] = []machine.AlarmPart{{Key: "f:psu1.absent", Stands: true, Since: epoch.Add(10 * time.Second)}}
	want["mem-out"] = []machine.AlarmPart{{Key: "f:psu1.absent", Due: epoch.Add(70 * time.Second)}}
	check("once it stands, and another waits", m.Compared())
	clk.Advance(20 * time.Second)
	seq := m.View().Seq()
	applied(t, m, setAlarm("mem-out", alarm("f:psu1.absent", "host", "warning", time.Minute)),
		setAlarm("later", alarm("f:psu1.absent", "host", "critical", 10*time.Second)))
	nothingPublished(t, m, seq, "both set again as they were")
	check("both set again as they were", m.Compared())
	applied(t, m, setAlarm("mem-out", alarm("f:psu1.absent", "host", "critical", time.Minute)))
	want["mem-out"][0].Due = epoch.Add(90 * time.Second)
	check("set as another, which waits anew", m.Compared())
}

// Whoever is told that the machine changed is shown with it for how long its alarms wait.
func TestAlarmPartsAreShownWithTheState(t *testing.T) {
	m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, setAlarm("later", alarm("f:psu1.absent", "host", "critical", 10*time.Second)))
	seen := 0
	m.Hook("bmc", watcher{shown: func() {
		in := m.Compared()
		_, out := in.Value("f:psu1.absent")
		if part := partsOf(in)["later"][0]; part.Due.IsZero() == out {
			t.Errorf("with the part out %t, the alarm waits until %v", out, part.Due)
		} else if out {
			seen++
		}
	}})
	applied(t, m, dropPSU)
	if seen == 0 {
		t.Error("the hook was not shown the part out")
	}
}

// What one act on an alarm costs: one of as many as a machine has, and one that fits as many keys as one may. Run by hand.
func BenchmarkAlarmAct(b *testing.B) {
	hw := ratedHardware()
	for i := range platform.MaxAlarmFits {
		hw.Components[fmt.Sprintf("dimm%d", i)] = platform.Component{Kind: "memory", Board: "gpu1"}
	}
	dimm := func(part string) platform.Alarm { return alarm("f:"+part+".absent", "host", "warning", 0) }
	many := map[string]platform.Alarm{}
	for i := range platform.MaxAlarms - len(hw.Alarms) - 1 {
		many[fmt.Sprintf("alarm-%d", i)] = dimm(fmt.Sprintf("dimm%d", i))
	}
	wide := map[string]platform.Alarm{}
	for i := range 15 { // with the one that is acted on, all the keys that those set may wait for
		wide[fmt.Sprintf("alarm-%d", i)] = dimm("dimm{n}")
	}
	for _, c := range []struct {
		name string
		set  map[string]platform.Alarm
		of   platform.Alarm
	}{{"alone", nil, dimm("dimm0")}, {"256 alarms", many, dimm("dimm0")}, {"1024 keys", nil, dimm("dimm{n}")},
		{"16 alarms of 1024 keys", wide, dimm("dimm{n}")}} {
		b.Run(c.name, func(b *testing.B) {
			m, _ := driven(b, rigOpts{hw: hw, state: hotOn()})
			for name, a := range c.set {
				applied(b, m, setAlarm(name, a))
			}
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				c.of.Health.Is = []string{"warning", "critical"}[i%2]
				applied(b, m, setAlarm("acted", c.of))
			}
		})
	}
}

// An act on one alarm works out that one, however many others are set and whatever keys they wait for. A second working out of
// each would take 16 times as much; twice leaves room for the lists of what waits for a key, which are made anew.
func TestAlarmActTakesNoOther(t *testing.T) {
	hw := ratedHardware()
	for i := range platform.MaxAlarmFits {
		hw.Components[fmt.Sprintf("dimm%d", i)] = platform.Component{Kind: "memory", Board: "gpu1"}
	}
	of := func(fault, worsens string) platform.Alarm { return alarm("f:dimm{n}."+fault, worsens, "warning", 0) }
	act := func(others int) float64 {
		m, _ := driven(t, rigOpts{hw: hw, state: hotOn()})
		for i := range others {
			applied(t, m, setAlarm(fmt.Sprintf("alarm-%d", i), of(statekey.FaultAbsent, fmt.Sprintf("dimm%d", i))))
		}
		i := 0
		return testing.AllocsPerRun(4, func() {
			i++
			applied(t, m, setAlarm("acted", of([]string{statekey.FaultMisseat, statekey.FaultFallback}[i%2], "host")))
		})
	}
	if alone, among := act(0), act(15); among > 2*alone {
		t.Errorf("an act on an alarm allocates %.0f times with 15 others set and %.0f with none", among, alone)
	}
}

// An alarm that waits is no move of the machine, which is at rest meanwhile.
func TestAlarmWaitsAtRest(t *testing.T) {
	m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, setAlarm("later", alarm("f:psu1.absent", "host", "critical", time.Minute)), dropPSU)
	if parts := partsOf(m.Compared())["later"]; len(parts) != 1 || parts[0].Due.IsZero() {
		t.Fatalf("it has %+v, want one that waits", parts)
	}
	wantSettled(t, m, true, "while an alarm waits")
}

// The condition that an operator gave a part lasts when the alarm that rated the part is taken away.
func TestConditionOutlastsAnAlarm(t *testing.T) {
	m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, setAlarm("mine", alarm("f:psu1.absent", "psu1", "critical", 0)),
		cmd(operator, machine.Condition{Component: "psu1", Health: "warning"}), dropPSU)
	wantValue(t, m, "psu1.health", "critical", "while it is out")
	applied(t, m, cmd(operator, machine.ClearAlarm{Name: "mine"}))
	wantValue(t, m, "psu1.health", "warning", "with the alarm taken away")
}

// A machine has so many alarms and no more, the platform's among them.
func TestAlarmsAtMost(t *testing.T) {
	hw := ratedHardware()
	m, _ := driven(t, rigOpts{hw: hw, state: hotOn()})
	a := alarm("f:psu1.absent", "host", "warning", 0)
	for i := range platform.MaxAlarms - len(hw.Alarms) {
		applied(t, m, setAlarm(fmt.Sprintf("alarm-%d", i), a))
	}
	mustDo(t, m, setAlarm("more", a), machine.Invalid)
	applied(t, m, setAlarm("alarm-0", alarm("f:psu1.absent", "host", "critical", 0)))
}

// The text of a key as long as any leaves room for the instant, and is cut between two characters.
func TestAlarmOfALongText(t *testing.T) {
	state, long := powered(), "1"+strings.Repeat("\u00e9", statekey.MaxText/2-1)
	state[gpuActive] = valid(long)
	m, _ := driven(t, rigOpts{state: state})
	applied(t, m, setAlarm("version", platform.Alarm{When: platform.AlarmCause{Key: gpuActive.String()},
		Log: []platform.AlarmLog{}}))
	parts := partsOf(m.Compared())["version"]
	if len(parts) != 1 || !parts[0].Stands || !strings.HasPrefix(long, parts[0].Value) || !utf8.ValidString(parts[0].Value) ||
		len(parts[0].Value) < statekey.MaxText-100 {
		t.Fatalf("it stands by %+v, want most of the text", parts)
	}
	mustRestore(t, m, saved(t, m))
}

// What a snapshot says of an alarm that is off is dropped, and one that would wait for longer than the alarm has to is refused.
func TestSnapshotOfAlarmsThatCannotBe(t *testing.T) {
	o := rigOpts{hw: ratedHardware(), state: hotOn()}
	m, _ := driven(t, o)
	applied(t, m, setAlarm("later", alarm("f:psu1.absent", "host", "critical", 10*time.Second)),
		setAlarm("now", alarm("f:psu1.absent", "host", "warning", 0)), dropPSU)
	off := func(name string) func(map[string]any) {
		return func(v map[string]any) {
			at := entry(v, statekey.AlarmSet(name))
			at["text"] = strings.Replace(at["text"].(string), `"enabled":true`, `"enabled":false`, 1)
		}
	}
	blob := saved(t, m)
	again, clk := driven(t, o)
	mustRestore(t, again, mutate(t, blob, func(v map[string]any) { off("later")(v); off("now")(v) }))
	wantStanding(t, again, "with both off", "")
	clk.Advance(time.Minute)
	wantStanding(t, again, "past the wait", "")
	fresh, _ := driven(t, o)
	longer := mutate(t, blob, func(v map[string]any) {
		transition(v)["due"] = epoch.Add(11 * time.Second).Format(time.RFC3339Nano)
	})
	if err := fresh.Restore(bytes.NewReader(longer)); !errors.Is(err, machine.ErrSnapshot) {
		t.Errorf("a wait of 11 seconds of 10: Restore = %v, want %v", err, machine.ErrSnapshot)
	}
}

// The alarms of a machine that was stopped can be read still.
func TestAlarmsOfAStoppedMachine(t *testing.T) {
	m, _ := driven(t, rigOpts{hw: ratedHardware(), state: hotOn()})
	applied(t, m, hold("gpu1.temp0", "95"))
	m.Stop()
	if parts := partsOf(m.Compared())["gpu-hot-part"]; len(parts) != 1 || !parts[0].Stands {
		t.Errorf("stopped it has %+v, want the one that stands", parts)
	}
}
