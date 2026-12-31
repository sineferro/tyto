// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
)

const hotSensor = "/redfish/v1/Chassis/1/Sensors/GPU1_Temp"

// hotSensorOf is a platform with a signal that has these limits, whose sensor shows its reading, its health and one limit.
func hotSensorOf(limits platform.LimitRule) *platform.Platform {
	pl := hosted(nil, 0)
	limits.Of, limits.From = "gpu{i}.temp0", platform.Invented
	pl.Hardware.Components = map[string]platform.Component{"gpu1": {Kind: "gpu"}}
	pl.Hardware.Signals = map[string]platform.Signal{"gpu1.temp0": {From: "60.5"}}
	pl.Hardware.Limits = map[string]platform.LimitRule{"gpu-hot": limits}
	health := stated(hotSensor+"#/Status/Health", "l:gpu1.temp0")
	health.Words = map[string]string{statekey.HealthCritical: "Failing"}
	pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{Stated: []platform.StatedRow{
		stated(hotSensor+"#/Reading", "q:gpu1.temp0"), health,
		stated(hotSensor+"#/Thresholds/UpperCritical/Reading", "q:gpu1.temp0.upper-critical")}}}}
	return pl
}

func hotShown(reading, health string) []quantity.Resource {
	return resources(map[string]string{hotSensor: fmt.Sprintf(`{"@odata.type":"#Sensor.v1_12_0.Sensor","Reading":%s,`+
		`"Status":{"Health":%q},"Thresholds":{"UpperCritical":{"Reading":90}}}`, reading, health)}, nil)
}

// A capture may be taken while a sensor that was past a limit is not yet back by its hysteresis: its health tells.
func TestLimitsStandAtStart(t *testing.T) {
	number := func(text string) platform.LimitNumber { return platform.LimitNumber{Text: text} }
	three := platform.LimitRule{LowerCaution: number("10"), UpperCaution: number("89"), UpperCritical: number(platform.Captured),
		UpperFatal: number("91"), Hysteresis: number("3")}
	past := func(d generate.Derived) string {
		var out []string
		for _, k := range slices.Sorted(maps.Keys(d.Values)) {
			if k.Class() == statekey.LimitKey {
				out = append(out, k.Name()+"="+d.Values[k].Text)
			}
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name            string
		limits          platform.LimitRule
		reading, health string
		want            string
	}{
		{"shown OK", three, "88.5", "OK", ""},
		{"shown at the milder health", three, "88.5", "Warning", "upper-caution=88.5"},
		{"shown at the worse, which the milder of two gives", three, "88.5", "Failing",
			"upper-caution=88.5 upper-critical=88.5"},
		{"back from the worse limit and not from the milder", three, "86.5", "Failing", "upper-caution=86.5"},
		{"back from all", three, "85", "Failing", ""},
		{"at a lower limit", three, "12.0", "Warning", "lower-caution=12.0"},
	} {
		d, err := generate.Derive(generate.Inputs{Resources: hotShown(c.reading, c.health), Platform: hotSensorOf(c.limits)})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := past(d); got != c.want {
			t.Errorf("%s: past %q, want %q", c.name, got, c.want)
		}
	}
	d, err := generate.Derive(generate.Inputs{Resources: hotShown("88.5", "Warning"), Platform: hotSensorOf(three)})
	if err != nil {
		t.Fatal(err)
	}
	if d, err = d.With(hotShown("88.5", "Warning")); err != nil || past(d) != "upper-caution=88.5" {
		t.Errorf("a node of its own identity is past %q, %v", past(d), err)
	}
}

// What a capture shows of a health and the rules do not give is told by its row, and only that.
func TestDifferences(t *testing.T) {
	number := func(text string) platform.LimitNumber { return platform.LimitNumber{Text: text} }
	limits := platform.LimitRule{UpperCaution: number("80"), UpperCritical: number("90"), Hysteresis: number("3")}
	for _, c := range []struct {
		name, reading, health string
		want                  []generate.Difference
	}{
		{"as the limits give", "95", "Failing", nil},
		{"past by the hysteresis alone", "88", "Failing", nil},
		{"OK past a limit", "95", "OK", []generate.Difference{{Set: "bmc/L1", Row: 1, Of: "gpu1.temp0", Shown: "ok",
			Given: "critical", By: "the limits gpu-hot"}}},
		{"worse than any limit gives", "60.5", "Failing", []generate.Difference{{Set: "bmc/L1", Row: 1, Of: "gpu1.temp0",
			Shown: "critical", Given: "ok"}}},
		{"worse than the limit that is passed", "85", "Failing", []generate.Difference{{Set: "bmc/L1", Row: 1, Of: "gpu1.temp0",
			Shown: "critical", Given: "warning"}}},
		{"in a word that is no health", "95", "Odd", nil},
	} {
		d, err := generate.Derive(generate.Inputs{Resources: hotShown(c.reading, c.health), Platform: hotSensorOf(limits)})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := d.Differences(nil); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	pl := hotSensorOf(limits)
	set := pl.Sets["bmc"]
	set.Stated[1] = stated(hotSensor+"#/Status/Health", "gpu1.health")
	d, err := generate.Derive(generate.Inputs{Resources: hotShown("60.5", "OK"), Platform: pl})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		unlike machine.Unlike
		by     string
	}{
		{machine.Unlike{Key: "gpu1.health", Shown: "ok", Given: "critical", By: []string{"a", "b"}}, "the alarm a, b"},
		{machine.Unlike{Key: "gpu1.health", Shown: "critical", Given: "ok"}, ""},
	} {
		want := []generate.Difference{{Set: "bmc/L1", Row: 1, Of: "gpu1", Shown: c.unlike.Shown, Given: c.unlike.Given,
			By: c.by}}
		got := d.Differences([]machine.Unlike{c.unlike, {Key: "gpu2.health", Shown: "ok", Given: "critical"}})
		if !slices.Equal(got, want) {
			t.Errorf("%+v is told as %+v, want %+v", c.unlike, got, want)
		}
	}
}
