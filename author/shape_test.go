// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/controller/literal"
	"github.com/sineferro/tyto/ingest/generate"
	machinesignal "github.com/sineferro/tyto/machine/signal"
)

func TestSignalValue(t *testing.T) {
	t.Run("T-ROOST-136", func(t *testing.T) {
		for _, c := range []struct {
			text   string
			quoted bool
			want   string
			why    string
		}{
			{"24.50", false, "24.50", ""},
			{"24.5", true, "24.5", ""},
			{"-7", false, "-7", ""},
			{"2.5e+01", false, "25", ""},
			{"1.250000e-02", false, "0.0125", ""},
			{"9.99999999e+08", false, "999999999", ""},
			{"2.5e+01", true, "", pastExponent},
			{"1.2e-07", false, "1.2e-07", ""},
			{"1e9", false, "1e9", ""},
			{"-1.50E+254", false, "-1.50E+254", ""},
			{"1.2e-07", true, "", pastExponent},
			{"1.00000000000000001e-07", false, "", pastExponent},
			{"1e-401", false, "", pastExponent},
			{"12.5e1", false, "", pastExponent},
			{"1e999999999999", false, "", pastExponent},
			{"1." + strings.Repeat("0", 400) + "e1", false, "10", ""},
			{"24.1234567", false, "", tooWide},
			{"1234567890", false, "", tooWide},
			{"null", false, "", nullReading},
			{"null", true, "", notNumber},
			{"N/A", true, "", notNumber},
			{"", true, "", notNumber},
		} {
			got, why := signalValue(c.text, c.quoted)
			if got != c.want || why != c.why {
				t.Errorf("%q, quoted %v: %q, %q; want %q, %q", c.text, c.quoted, got, why, c.want, c.why)
			}
		}
		t.Run("a reading is quoted or not as its own resource holds it", func(t *testing.T) {
			const at = "/redfish/v1/Chassis/1/Sensors/"
			rs := []generate.Resource{{Path: at + "A", Body: []byte(`{"Reading":"2.5e+01"}`)},
				{Path: at + "B", Body: []byte(`{"Reading":2.5e+01}`)}}
			for id, want := range map[string]string{"A": "", "B": "25"} {
				if got, _ := readingOf(rs, generate.Quantity{Value: "2.5e+01",
					Places: []generate.Place{{Path: at + id, Pointer: "/Reading"}}}); got != want {
					t.Errorf("%s: %q, want %q", id, got, want)
				}
			}
		})
		for lit, want := range map[string]string{`2.5e+01`: "25", `"2.5e+01"`: "", `"24.5"`: "24.5"} {
			rs := []generate.Resource{{Path: "/redfish/v1/Chassis/1/ThermalSubsystem/ThermalMetrics", Controller: "bmc",
				Body: []byte(`{"@odata.type":"#ThermalMetrics.v1_3_0.ThermalMetrics","TemperatureReadingsCelsius":[{"Reading":` +
					lit + `,"DataSourceUri":"/redfish/v1/Chassis/1/Sensors/Inlet"}]}`)}}
			if qs := generate.Aliases(rs, profile.Aliases{}).Quantities; len(qs) != 1 {
				t.Fatalf("%s: measures %+v, want the listed reading", lit, qs)
			}
			got := ""
			for _, s := range signalsOf(rs, profile.Aliases{}) {
				got += s.value
			}
			if got != want {
				t.Errorf("%s listed: signal at %q, want %q", lit, got, want)
			}
		}
	})
}

func FuzzSignalValue(f *testing.F) {
	for _, s := range []string{"24.5", "2.5e+01", "1.2e-07", "null", "N/A", "1e999", "-0e0", "1234567890", "1.5e-254",
		"-9.99E+400", "1.00000000000000001e-9"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, text string, quoted bool) {
		got, why := signalValue(text, quoted)
		if (got == "") == (why == "") {
			t.Fatalf("%q gives %q, %q; want a value or why there is none", text, got, why)
		}
		if got == "" {
			if f, ok := machinesignal.Fixed(text); ok && f == text && !quoted {
				t.Fatalf("%q, which a signal is fixed at, gives none: %s", text, why)
			}
			return
		}
		if back, ok := literal.Plain(text); strings.ContainsAny(text, "eE") && (!ok || back != got && text != got) {
			t.Fatalf("%q gives %q, which is not written back as captured", text, got)
		}
		if _, err := machinesignal.Compile(map[string]string{"chassis.x": got}); err != nil {
			t.Fatalf("%q gives %q, which no signal holds: %v", text, got, err)
		}
		was, _ := new(big.Rat).SetString(text)
		is, _ := new(big.Rat).SetString(got)
		if was == nil || was.Cmp(is) != 0 {
			t.Fatalf("%q gives %q, another number", text, got)
		}
	})
}

func TestSignalNames(t *testing.T) {
	t.Run("T-ROOST-023", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		o, err := open(Request{Roost: dir, Capture: "cap"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer o.close()
		var rs []generate.Resource
		for _, r := range o.store.Resources() {
			rs = append(rs, generate.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
			if r.Path == "/redfish/v1/Chassis/1/Sensors/Inlet" {
				for _, tail := range []string{"_", "__", "___"} {
					rs = append(rs, generate.Resource{Path: r.Path + tail, Body: r.Body, Controller: string(answerer.BMC)})
				}
			}
		}
		var names []string
		for _, s := range signalsOf(rs, o.table.Rules["relayed"].Aliases) {
			if strings.Contains(s.id, "sensors-inlet") {
				names = append(names, s.id)
			}
		}
		want := []string{"chassis.chassis-1-sensors-inlet-reading", "chassis.chassis-1-sensors-inlet-reading-2",
			"chassis.chassis-1-sensors-inlet-reading-3", "chassis.chassis-1-sensors-inlet-reading-4"}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Errorf("signals named %v, want %v", names, want)
		}
	})
}
