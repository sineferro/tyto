// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// AlarmPlatform is a platform of tyto's test roost that has the alarm Alarm, which is on and does not stand.
const (
	AlarmPlatform = "limits"
	Alarm         = "psu-out"
)

// TakesAlarms runs how an operator sets alarms, turns them off and takes that back, on a rig whose platform has an alarm of the
// name own, and none that stands or waits for the computer to be off. Its signals have a limit at least.
func TakesAlarms(t *testing.T, start Rig, own string) {
	r := &rig{t, start}
	alarms := func() map[string]bodies.Alarm {
		r.Helper()
		all := map[string]bodies.Alarm{}
		for _, a := range need(r, r.Node.Alarms) {
			all[a.Name] = a
		}
		return all
	}
	act := func(name string, body map[string]any) nodeapi.Act { return nodeapi.Act{Name: name, Body: body} }
	enable := func(name string, on bool) nodeapi.Act {
		return act(nodeapi.AlarmsEnable, map[string]any{"name": name, "enabled": on})
	}
	set := func(name, power string) nodeapi.Act {
		return act(nodeapi.AlarmsSet, map[string]any{"name": name, "when": map[string]string{"key": hostPower, "is": power},
			"log": []any{}})
	}
	clear := func(name string) nodeapi.Act { return act(nodeapi.AlarmsClear, map[string]any{"name": name}) }
	first := alarms()
	if a := first[own]; a.Of != bodies.AlarmOfPlatform || a.Changed || a.Enabled == nil || !*a.Enabled {
		r.Fatalf("the platform's alarm is %+v", a)
	}
	var limit string
	for name, a := range first {
		if a.Of == bodies.AlarmOfSensor {
			limit = name
		}
	}
	if a := first[limit]; a.Limit == nil || a.Limit.Number == "" || a.When.Past != limit || a.Enabled == nil || !*a.Enabled ||
		len(a.Parts) != 1 || !strings.HasPrefix(a.Parts[0].Key, "l:") {
		r.Fatalf("the limit %q is %+v", limit, a)
	}

	seq := need(r, r.Node.Machine).Seq
	r.do(enable(own, false), enable(own, false))
	if a := alarms()[own]; !a.Changed || *a.Enabled || a.Of != bodies.AlarmOfPlatform || a.When != first[own].When {
		r.Errorf("turned off it is %+v", a)
	}
	r.do(set("mine", "off"))
	if a := alarms()["mine"]; a.Of != bodies.AlarmOfOperator || a.Changed || !*a.Enabled || a.When.Is != "off" {
		r.Errorf("one that was set is %+v", a)
	}
	r.do(set("mine", "powering-off"), set("mine", "powering-off"))
	if a := alarms()["mine"]; a.When.Is != "powering-off" {
		r.Errorf("another in its place is %+v", a)
	}
	for what, a := range map[string]nodeapi.Act{"no alarm": enable("none", true), "to clear none": clear("none"),
		"one by the name of an act": set("enable", "off"), "one by the name of a limit": set(limit, "off"),
		"to turn a limit off": enable(limit, false), "to clear a limit": clear(limit)} {
		r.refused(what, r.Node.Do(r.Context(), a), 400, "invalid")
	}
	for what, a := range map[string]nodeapi.Act{
		"one that waits for nothing": act(nodeapi.AlarmsSet, map[string]any{"name": "mine", "log": []any{}}),
		"one that is neither on nor off by a name and all": act(nodeapi.AlarmsEnable, map[string]any{"name": own, "all": true,
			"enabled": true}),
		"one of no name": act(nodeapi.AlarmsClear, map[string]any{}),
	} {
		r.refused(what, r.Node.Do(r.Context(), a), 400, "bad-body")
	}
	r.do(clear("mine"), clear(own), clear(own))
	if got := alarms(); !reflect.DeepEqual(got, first) {
		r.Errorf("cleared they are %+v, want %+v", got, first)
	}
	c := need(r, func(ctx context.Context) (nodeapi.Changes, error) { return r.Node.Changes(ctx, seq) })
	var told []string
	for _, one := range c.Changes {
		switch key := one.Key; {
		case key != "a:"+own && key != "a:mine":
		case one.Gone:
			told = append(told, key+" gone")
		default:
			told = append(told, key)
		}
	}
	if want := []string{"a:" + own, "a:mine", "a:mine", "a:mine gone", "a:" + own + " gone"}; !slices.Equal(told, want) {
		r.Errorf("the changes tell %q, want %q", told, want)
	}

	signal, word, _ := statekey.CutLimit(limit)
	number := func(word, number string) nodeapi.Act {
		return act(nodeapi.LimitsSet, map[string]any{"signal": signal, "limit": word, "number": number})
	}
	first = alarms()
	r.do(number(word, "104.5"), number(statekey.HysteresisOf(word), "2"))
	want := bodies.AlarmLimit{Number: "104.5", Hysteresis: "2", Metal: first[limit].Limit.Number}
	if a := alarms()[limit]; *a.Limit != want || !a.Changed {
		r.Errorf("with another number the limit is %+v, %+v, want %+v", a, *a.Limit, want)
	}
	for what, a := range map[string]nodeapi.Act{"a limit that is not there": number("lower-fatal", "1"),
		"no number": number(word, "hot"), "to give back none": act(nodeapi.LimitsClear, map[string]any{"signal": "none"})} {
		r.refused(what, r.Node.Do(r.Context(), a), 400, "invalid")
	}
	r.refused("no limit named", r.Node.Do(r.Context(), act(nodeapi.LimitsSet, map[string]any{"signal": signal, "number": "1"})),
		400, "bad-body")
	r.do(act(nodeapi.LimitsClear, map[string]any{"signal": signal, "limit": word}))
	if a := alarms()[limit]; a.Limit.Metal != "" || a.Limit.Hysteresis != "2" || !a.Changed {
		r.Errorf("with its number back the limit is %+v, %+v", a, *a.Limit)
	}
	r.do(act(nodeapi.LimitsClear, map[string]any{"signal": signal}))
	if got := alarms(); !reflect.DeepEqual(got, first) {
		r.Errorf("with the first numbers back they are %+v, want %+v", got, first)
	}

	saved := need(r, r.Node.Snapshot)
	r.do(act(nodeapi.AlarmsEnable, map[string]any{"all": true, "enabled": false}))
	for name, a := range alarms() {
		if of := a.Of == bodies.AlarmOfSensor; *a.Enabled != of || a.Changed == of {
			r.Errorf("with all turned off %s is %+v", name, a)
		}
	}
	if err := r.Node.Restore(r.Context(), saved); err != nil {
		r.Fatal(err)
	}
	if got := alarms(); !reflect.DeepEqual(got, first) {
		r.Errorf("restored they are %+v, want %+v", got, first)
	}
}
