// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

const (
	hotAt     = sysAt + "/Hot"
	thermalAt = sysAt + "/Thermal"
)

// thresholded is the set of a controller that shows two limits of a sensor, one of them with its hysteresis, and one of each of
// two signals in an array.
func thresholded(t *testing.T, caps platform.Capabilities) *capability.Set {
	t.Helper()
	src := capture()
	src[hotAt] = `{"Thresholds":{"UpperCaution":{"Reading":80,"HysteresisReading":-3},` +
		`"UpperCritical":{"Reading":90,"HysteresisReading":-3},"LowerCaution":{"Reading":10,"HysteresisReading":0}}}`
	src[thermalAt] = `{"Temperatures":[{"MemberId":"0","UpperThresholdCritical":90},{"UpperThresholdCritical":70}]}`
	ctx := over(src)
	at := func(path, pointer, signal, limit string) capability.ThresholdPlace {
		return capability.ThresholdPlace{Place: controller.Place{Path: path, Pointer: pointer}, Signal: signal, Limit: limit}
	}
	ctx.Thresholds = []capability.ThresholdPlace{
		at(hotAt, "/Thresholds/UpperCaution/Reading", "gpu.temp", statekey.UpperCaution),
		at(hotAt, "/Thresholds/UpperCritical/Reading", "gpu.temp", statekey.UpperCritical),
		at(hotAt, "/Thresholds/LowerCaution/Reading", "gpu.temp", statekey.LowerCaution),
		at(thermalAt, "/Temperatures/0/UpperThresholdCritical", "gpu.temp", statekey.UpperCritical),
		at(thermalAt, "/Temperatures/1/UpperThresholdCritical", "cpu.temp", statekey.UpperCritical),
	}
	s, err := capability.New(ctx, caps)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestThresholdWrites(t *testing.T) {
	s := thresholded(t, platform.Capabilities{})
	set := func(signal string, numbers ...string) machine.Act {
		out := map[string]string{}
		for i := 0; i < len(numbers); i += 2 {
			out[numbers[i]] = numbers[i+1]
		}
		return machine.SetThresholds{Signal: signal, Numbers: out}
	}
	const caution, critical, hysteresis = "/Thresholds/UpperCaution/Reading", "/Thresholds/UpperCritical/Reading",
		"/Thresholds/UpperCritical/HysteresisReading"
	const upper, lower = "/Thresholds/UpperCaution/HysteresisReading", "/Thresholds/LowerCaution/HysteresisReading"
	for _, c := range []struct {
		name, path string
		props      [][2]string
		check      controller.Verdict
		want       machine.Act
	}{
		{"a number", hotAt, [][2]string{{critical, "85.5"}}, controller.Passed, set("gpu.temp", statekey.UpperCritical, "85.5")},
		{"one with an exponent", hotAt, [][2]string{{critical, "8.55e1"}}, controller.Passed,
			set("gpu.temp", statekey.UpperCritical, "85.5")},
		{"none", hotAt, [][2]string{{critical, "null"}}, controller.Passed, set("gpu.temp", statekey.UpperCritical, "")},
		{"all of a sensor at once", hotAt, [][2]string{{caution, "95"}, {critical, "99"}, {hysteresis, "-2"}}, controller.Passed,
			set("gpu.temp", statekey.UpperCaution, "95", statekey.UpperCritical, "99", statekey.UpperHysteresis, "2")},
		{"one hysteresis twice", hotAt, [][2]string{{hysteresis, "-5"}, {lower, "5.0"}, {upper, "-5.0"}}, controller.Passed,
			set("gpu.temp", statekey.UpperHysteresis, "5", statekey.LowerHysteresis, "5.0")},
		{"two hystereses of one side", hotAt, [][2]string{{hysteresis, "-5"}, {upper, "-6"}}, controller.Passed, nil},
		{"no hysteresis at all", hotAt, [][2]string{{hysteresis, "null"}}, controller.TypeError, nil},
		{"a text", hotAt, [][2]string{{critical, `"85"`}}, controller.TypeError, nil},
		{"more digits than a limit has", hotAt, [][2]string{{critical, "85.1234567"}}, controller.FormatError, nil},
		{"an array", thermalAt, [][2]string{{"/Temperatures",
			`[{"MemberId":"0","UpperThresholdCritical":85},{"UpperThresholdCritical":null}]`}}, controller.Passed,
			machine.Together{Acts: []machine.Act{set("cpu.temp", statekey.UpperCritical, ""),
				set("gpu.temp", statekey.UpperCritical, "85")}}},
		{"an array with nothing for the first", thermalAt, [][2]string{{"/Temperatures", `[{},{"UpperThresholdCritical":60}]`}},
			controller.Passed, set("cpu.temp", statekey.UpperCritical, "60")},
		{"an array that sets something else", thermalAt, [][2]string{{"/Temperatures",
			`[{"UpperThresholdCritical":85,"Name":"x"}]`}}, controller.TypeError, nil},
		{"an array of more than there are", thermalAt, [][2]string{{"/Temperatures", `[{},{},{"UpperThresholdCritical":85}]`}},
			controller.TypeError, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			verdict := controller.Passed
			var props []controller.Property
			for _, p := range c.props {
				props = append(props, controller.Property{Pointer: p[0], Value: json.RawMessage(p[1])})
				if v := s.Check(c.path, props[len(props)-1], nil); v != controller.Passed {
					verdict = v
				}
			}
			if verdict != c.check {
				t.Fatalf("it is judged %d, want %d", verdict, c.check)
			}
			if verdict == controller.Passed {
				if got := s.Act(c.path, props, nil); !reflect.DeepEqual(got, c.want) {
					t.Errorf("it asks for %+v, want %+v", got, c.want)
				}
			}
		})
	}
	back := s.Action(hotAt+"/Actions/Sensor.ResetThresholdsToDefaults", nil, nil)
	if want := (machine.ClearThresholds{Signal: "gpu.temp"}); back.Verdict != controller.Passed || back.Act != machine.Act(want) {
		t.Errorf("the action asks for %+v, want %+v", back, want)
	}
}

// What a set states of a place stands: here a client's number is kept as it is written, and nothing goes by it.
func TestThresholdKeptByTheSet(t *testing.T) {
	stored := platform.Capabilities{StoredSettings: &platform.StoredSettings{Resources: []string{hotAt}}}
	for at := range maps.Keys(thresholded(t, stored).Properties()) {
		if at.Path == hotAt && at.Pointer != "/Thresholds" {
			t.Errorf("a write of %s is taken", at.Pointer)
		}
	}
	if n := len(slices.Collect(maps.Keys(thresholded(t, platform.Capabilities{}).Properties()))); n != 7 {
		t.Errorf("%d places take a write, want the 6 of the sensor and the array", n)
	}
}

// A hysteresis is shown the way that a reading is back by: below an upper threshold and above a lower one.
func TestHysteresisShown(t *testing.T) {
	s := thresholded(t, platform.Capabilities{})
	shown := map[string]string{}
	held := map[statekey.Key]string{statekey.LimitHysteresis("gpu.temp", statekey.UpperHysteresis): "2",
		statekey.LimitHysteresis("gpu.temp", statekey.LowerHysteresis): "4"}
	for _, p := range s.Shown(hotAt, nil, snapOf(held)) {
		shown[p.Pointer] = string(p.Value)
	}
	want := map[string]string{"/Thresholds/UpperCritical/HysteresisReading": "-2",
		"/Thresholds/UpperCaution/HysteresisReading": "-2",
		"/Thresholds/LowerCaution/HysteresisReading": "4"}
	if !maps.Equal(shown, want) {
		t.Errorf("it shows %v, want %v", shown, want)
	}
}
