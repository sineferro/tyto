// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// listed is one alarm of the list: one of the machine, or a limit of a signal, which has none.
type listed struct {
	is    bodies.Alarm // without its parts
	alarm *machine.Alarm
}

// listedOf are the alarms of the machine at an instant and the limits of its signals, by name.
func listedOf(mo *model, in machine.Compared) []listed {
	var out []listed
	for _, a := range in.Alarms() {
		out = append(out, listed{operator.AlarmOf(a), &a})
	}
	hw := &mo.pl.Hardware
	for signal, rule := range hw.Limited() {
		for _, l := range hw.Limits[rule].Stated() {
			name := signal + "." + l.Limit
			is, changed := thresholdOf(in, signal, l.Limit, hw.Limits[rule].Hysteresis.Text)
			out = append(out, listed{is: bodies.Alarm{Name: name, Of: bodies.AlarmOfSensor, Limit: &is, Changed: changed,
				AlarmRule: bodies.AlarmRule{When: bodies.AlarmCause{Past: name}, Enabled: new(true)}}})
		}
	}
	slices.SortFunc(out, func(a, b listed) int { return strings.Compare(a.is.Name, b.is.Name) })
	return out
}

// thresholdOf is what in holds the reading of a signal to by one limit, whose hysteresis is first if nobody changed that, and
// whether somebody changed any of it.
func thresholdOf(in machine.Instant, signal, limit, first string) (bodies.AlarmLimit, bool) {
	number, _ := in.Value(statekey.LimitNumber(signal, limit))
	is := bodies.AlarmLimit{Number: number.Text, Hysteresis: first}
	metal, changed := in.Value(statekey.MetalLimit(signal, limit))
	if !changed {
		return is, false
	}
	if was, _ := statekey.Metal(metal.Text); was != is.Number {
		is.Metal = was
	}
	if h, given := in.Value(statekey.LimitHysteresis(signal, statekey.HysteresisOf(limit))); given {
		is.Hysteresis = h.Text
	}
	return is, true
}

// partsOf are the parts of a at an instant, whose alarms have the parts that parts gives.
func (a listed) partsOf(mo *model, in machine.Compared, parts func(machine.Alarm) []machine.AlarmPart) []bodies.AlarmPart {
	if a.alarm != nil {
		out := alarmPartsOf(mo, parts(*a.alarm))
		for i := range out {
			out[i].Worsens = a.worsens(statekey.Key(out[i].Key))
		}
		return out
	}
	signal, limit := a.is.When.Past[:strings.LastIndexByte(a.is.When.Past, '.')], a.is.When.Past
	p := machine.AlarmPart{Key: statekey.Limit(signal, limit[len(signal)+1:])}
	v, passed := in.Value(p.Key)
	if passed {
		p.Stands = true
		p.Since, p.Value, _ = statekey.Since(v.Text)
	}
	return alarmPartsOf(mo, []machine.AlarmPart{p})
}

// alarms are the alarms of the node's machine and the limits of its signals by name, or that of one name alone.
func (n *Node) alarms(name string) []bodies.Alarm {
	mo := n.modelNow()
	in := mo.m.Compared()
	out, parts := []bodies.Alarm{}, in.AlarmParts()
	for _, a := range listedOf(mo, in) {
		if name == "" || name == a.is.Name {
			a.is.Parts = a.partsOf(mo, in, parts)
			out = append(out, a.is)
		}
	}
	return out
}

func alarmPartsOf(mo *model, parts []machine.AlarmPart) []bodies.AlarmPart {
	out := make([]bodies.AlarmPart, len(parts))
	for i, p := range parts {
		out[i] = bodies.AlarmPart{Key: p.Key.String(), Owner: ownerOf(&mo.pl.Hardware, p.Key), Stands: p.Stands, Due: when(p.Due)}
		if p.Stands {
			out[i].Since = when(p.Since)
			if p.Value != "" {
				out[i].Value = &p.Value
			}
		}
	}
	return out
}

// worsens is the part or the computer whose health a worsens where it stands by k, "" for none.
func (a listed) worsens(k statekey.Key) string {
	if a.alarm == nil {
		return ""
	}
	return a.alarm.Worsens(k)
}

// places are the properties that a sets where it stands by k.
func (a listed) places(k statekey.Key) []operator.AlarmPlace {
	if a.alarm == nil {
		return nil
	}
	out := make([]operator.AlarmPlace, len(a.alarm.Set))
	for i, s := range a.alarm.Set {
		path, pointer := s.Place(a.alarm.Alarm, k)
		out[i] = operator.AlarmPlace{Path: path, Pointer: pointer, To: string(s.To.RawMessage)}
	}
	return out
}

// alarmEntries are the entries that the logs of the controllers of l held of alarms at in, but for a controller that runs its
// own firmware, whose logs the node does not know.
func (n *Node) alarmEntries(l *life, in machine.Instant) (out []operator.AlarmEntry) {
	sims := l.controllers()
	for _, id := range slices.Sorted(maps.Keys(sims)) {
		if n.emulatedOf(answerer.ID(id)) != nil {
			continue
		}
		for _, e := range sims[id].LoggedAlarms(in) {
			out = append(out, operator.AlarmEntry{Controller: id, Path: e.Path, Alarm: e.Alarm, Key: e.Key.String(), At: e.At,
				Severity: e.Severity, Message: &e.Message})
		}
	}
	return out
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// errAlarmsFull is an alarm that the machine has no room for.
var errAlarmsFull = errors.New("node: the machine has no room for the alarm")

// errLimit is why no act takes the name of a limit.
const errLimit = "a limit of a signal, which its sensor tells by itself: limits-set and limits-clear change its number"

// namesLimit says whether a is of a limit of the list.
func (n *Node) namesLimit(a machine.Act) bool {
	var name string
	switch a := a.(type) {
	case machine.SetAlarm:
		name = a.Name
	case machine.ClearAlarm:
		name = a.Name
	case machine.EnableAlarm:
		name = a.Name
	}
	at := strings.LastIndexByte(name, '.')
	if at < 0 {
		return false
	}
	rule, limited := n.model.pl.Hardware.LimitsOf(name[:at])
	return limited && slices.ContainsFunc(rule.Stated(), func(l platform.StatedLimit) bool { return l.Limit == name[at+1:] })
}

// actOnAlarms sets an alarm, takes one back, or turns one or all on or off, or changes a limit.
func (n *Node) actOnAlarms(a machine.Act) error {
	defer n.operated()()
	if n.namesLimit(a) {
		return operator.AtAlarm("/name", errLimit, operator.Invalid("invalid"))
	}
	set, sets := a.(machine.SetAlarm)
	if sets {
		if at, why, refused := n.model.made.RefusesAlarm(set.Name, set.Alarm); refused {
			return operator.AtAlarm(at, why, operator.Invalid("invalid"))
		}
	}
	r := n.actHeld(a)
	if sets && r.Outcome == machine.Invalid {
		return operator.Conflict("alarms-full", errAlarmsFull)
	}
	return operator.Carried(r)
}
