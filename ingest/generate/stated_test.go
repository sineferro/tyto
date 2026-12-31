// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
)

// placed are b's stated rows as place and source.
func placed(b generate.Binding) map[string]string {
	out := map[string]string{}
	for _, r := range b.Rows {
		if r.Rule == quantity.StatedRule {
			out[r.Place()] = string(r.Source)
		}
	}
	return out
}

func TestStatedWords(t *testing.T) {
	rs := resources(details, nil)
	t.Run("a captured word is held as the machine's, and one it has none for is refused, quoting none of it", func(t *testing.T) {
		const sys = "/redfish/v1/Systems/1"
		rows := []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
			stated(sys+"#/Boot/BootSourceOverrideEnabled", "host.boot-enabled")}
		served := func(power string) []quantity.Resource {
			return resources(map[string]string{sys: `{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem",` +
				`"PowerState":"` + power + `","Boot":{"BootSourceOverrideEnabled":"Once"}}`}, nil)
		}
		b, err := generate.Generate(served("PoweringOn"), rows, nums)
		if err != nil || b.State[statekey.Region("host", statekey.PowerRegion)] != statekey.PoweringOn ||
			b.State[statekey.Region("host", statekey.BootEnabled)] != statekey.Once {
			t.Errorf("Generate = %v, %v; want the machine's words held", b.State, err)
		}
		for _, w := range []string{"Paused", statekey.PowerOn} {
			_, err := generate.Generate(served(w), rows, nums)
			if !errors.Is(err, quantity.ErrWord) || !strings.Contains(err.Error(), "row 0 ") ||
				strings.Contains(err.Error(), "Paused") {
				t.Errorf("PowerState %s: %v, want row 0 refused as %v, quoting nothing", w, err, quantity.ErrWord)
			}
		}
	})
	t.Run("a row's own words are read back as the machine's, and shown", func(t *testing.T) {
		const sys = "/redfish/v1/Systems/1"
		at := func(pointer string, words map[string]string) platform.StatedRow {
			r := stated(sys+"#"+pointer, "host.power")
			r.Words = words
			r.Guard, r.Else = platform.Guard{Key: "host.boot-progress", Word: "None"}, words["off"]
			return r
		}
		swapped := map[string]string{"off": "On", "on": "Off"}
		type rows = []platform.StatedRow
		paused, state := at("/PowerState", map[string]string{"off": "Paused"}),
			at("/State", map[string]string{"off": "Standby", "on": "Enabled"})
		for _, c := range []struct {
			name, power, state string
			rows               rows
			want               string // "" for refused
			err                error
		}{
			{"a word of the row's", "Paused", "", rows{paused}, "off", nil},
			{"a word that the row leaves out", "On", "", rows{paused}, "on", nil},
			{"the word that the row's stands in place of", "Off", "", rows{paused}, "", quantity.ErrWord},
			{"each other's words", "Off", "", rows{at("/PowerState", swapped)}, "on", nil},
			{"two rows, each by its own", "Paused", "Standby", rows{paused, state}, "off", nil},
			{"two rows that disagree", "Paused", "Enabled", rows{paused, state}, "", quantity.ErrQuantity},
		} {
			b, err := generate.Generate(resources(map[string]string{sys: `{"PowerState":"` + c.power + `","State":"` + c.state +
				`"}`}, nil), c.rows, nums)
			if !errors.Is(err, c.err) || b.State["host.power"] != c.want {
				t.Errorf("%s: the power is read as %q, %v; want %q, %v", c.name, b.State["host.power"], err, c.want, c.err)
			}
			if err != nil {
				continue
			}
			for _, x := range b.Bounds(profile.Profile{})[sys] {
				i := slices.IndexFunc(c.rows, func(r platform.StatedRow) bool { return r.At == sys+"#"+x.Pointer })
				if x.Kind != controller.Text || !maps.Equal(x.Words, c.rows[i].Words) || x.While != c.rows[i].Guard ||
					x.Else != c.rows[i].Else {
					t.Errorf("%s: %s is bound as %+v, want text in the row's words", c.name, x.Pointer, x)
				}
			}
		}
	})
	t.Run("a row of the health that the limits of a signal give is bound to them, in its own words, and gives no key a value",
		func(t *testing.T) {
			const sensor = "/redfish/v1/Chassis/1/Sensors/GPU1"
			row := stated(sensor+"#/Status/Health", "l:gpu1.temp0")
			row.Words = map[string]string{"critical": "Failing"}
			b, err := generate.Generate(resources(map[string]string{sensor: `{"Status":{"Health":"OK"}}`}, nil),
				[]platform.StatedRow{row}, nums)
			if err != nil || len(b.State) != 0 {
				t.Fatalf("Generate = %v, %v; want no state", b.State, err)
			}
			at := b.Bounds(profile.Profile{})[sensor]
			want := map[string]string{"ok": "OK", "warning": "Warning", "critical": "Failing"}
			if len(at) != 1 || at[0].LimitsOf != "gpu1.temp0" || at[0].Key != "" || at[0].Kind != controller.Text ||
				!maps.Equal(at[0].Words, want) {
				t.Errorf("it is bound as %+v, want the limits of gpu1.temp0 as text in the words %v", at, want)
			}
		})
	t.Run("a node of its own identity reads its own bodies by the row's words", func(t *testing.T) {
		const sys = "/redfish/v1/Systems/1"
		pl := hosted(nil, 0)
		row := stated(sys+"#/PowerState", "host.power")
		row.Words = map[string]string{"off": "Paused"}
		pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{
			Stated: []platform.StatedRow{row}}}}
		body := func(power string) []quantity.Resource {
			return resources(map[string]string{sys: `{"PowerState":"` + power + `"}`}, nil)
		}
		d, err := generate.Derive(generate.Inputs{Resources: body("On"), Platform: pl})
		if err != nil {
			t.Fatal(err)
		}
		if d, err = d.With(body("Paused")); err != nil || d.Values["host.power"].Text != "off" {
			t.Errorf("With = %v, %v; want the computer off", d.Values["host.power"], err)
		}
	})
	t.Run("a setting named from two holes is refused as a quantity apart from its places", func(t *testing.T) {
		_, err := generate.Generate(rs, []platform.StatedRow{stated(thermal+"#/Temperatures/{a}/{b*}", "a.setting.{a}")}, nums)
		if !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("%v, want %v", err, quantity.ErrQuantity)
		}
	})
}

// overrideHolds holds that a stated row overrides the row inferred at its place, beside which the inferred one is kept,
// and adds a row at a place nothing bound.
func overrideHolds(t *testing.T, rs []quantity.Resource) {
	t.Helper()
	plain, err := generate.Generate(rs, nil, nums)
	// The place of a member is the member whole, which no row can state.
	first := slices.IndexFunc(plain.Rows, func(r quantity.Row) bool { return r.Rule != quantity.MemberRule })
	if err != nil || first < 0 {
		t.Fatalf("%d rows: %v", len(plain.Rows), err)
	}
	inferred := plain.Rows[first]
	unbound := inferred.Path + "#/@odata.type"
	b, err := generate.Generate(rs, []platform.StatedRow{
		{At: inferred.Place(), Stated: true, Source: "q:stated.one", Transform: "floor", Form: "int-string"},
		stated(unbound, "q:stated.two")}, nums)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]quantity.Row{}
	for _, r := range b.Rows {
		at[r.Place()] = r
	}
	// The override wins at its place, and the inferred row stays beside it for review.
	want := quantity.Row{Path: inferred.Path, Pointer: inferred.Pointer, Controller: inferred.Controller,
		Rule: quantity.StatedRule, Source: "q:stated.one", Surface: inferred.Surface, Form: binding.IntString,
		Transform: binding.Floor, At: inferred.At, Kind: inferred.Kind}
	if at[inferred.Place()] != want || !slices.Equal(b.Overridden, []quantity.Row{inferred}) {
		t.Errorf("at the overridden place %+v, overridden %+v;\nwant %+v and the inferred %+v",
			at[inferred.Place()], b.Overridden, want, inferred)
	}
	// A stated row at a place nothing bound adds a row and overrides nothing.
	if r := at[unbound]; r.Rule != quantity.StatedRule || r.Source != "q:stated.two" || r.Form != binding.AsCaptured {
		t.Errorf("at an unbound place %+v, want the stated row as captured", r)
	}
	if len(b.Rows) != len(plain.Rows)+1 {
		t.Errorf("%d rows, want %d: the generated ones with one in place of the other, and one more", len(b.Rows),
			len(plain.Rows)+1)
	}
	for i, r := range plain.Rows {
		if i != first && at[r.Place()] != r {
			t.Errorf("%s: %+v, want the generated %+v", r.Place(), at[r.Place()], r)
		}
	}
	// The overridden rows hold the inferred row as it was inferred, and no stated one.
	var g quantity.Row
	found := false
	for _, r := range b.Overridden {
		if r.Place() == inferred.Place() {
			g, found = r, true
		}
		if r.Rule == quantity.StatedRule {
			t.Errorf("the overridden rows hold a stated row at %s", r.Place())
		}
	}
	if !found || g.Rule != inferred.Rule || g.Source != inferred.Source {
		t.Errorf("overridden rows hold %+v (%v) at the overridden place; want the inferred row", g, found)
	}
}

func TestOverride(t *testing.T) {
	t.Run("T-MODEL-007", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) { overrideHolds(t, resources(capture, nil)) })
		machines.Each(t, []string{"sensors"}, func(t *testing.T, m *machines.M) {
			s, _ := capturedStore(t, m, fixtures.CrawlDir)
			overrideHolds(t, inputs(s))
		})
	})
}

// A stated row that names its own source at the authoritative place of a generated quantity names the whole
// quantity: every place of it follows, but one stated apart, and its value moves to the name. A
// stated row at another place of it names that place alone.
func TestRekey(t *testing.T) {
	bodies := map[string]string{gpu2Temp: details[gpu2Temp]}
	for p, b := range capture {
		bodies[p] = b
	}
	rs := resources(bodies, nil)
	each := stated("/redfish/v1/Chassis/RELAY_ACC_{g}/Sensors/RELAY_ACC_{g}_TEMP_0#/Reading", "q:gpu{g}.temp0")
	listed := gpu + "/ThermalSubsystem/ThermalMetrics#/TemperatureReadingsCelsius/0/Reading"
	inReport := report + "#/MetricValues/0/MetricValue"
	t.Run("every alias of a named quantity follows its name, its state with it", func(t *testing.T) {
		plain, err := generate.Generate(rs, nil, nums)
		if err != nil {
			t.Fatal(err)
		}
		b, err := generate.Generate(rs, []platform.StatedRow{each}, nums)
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]quantity.Row{}
		for _, r := range b.Rows {
			at[r.Place()] = r
		}
		for _, place := range []string{gpuTemp + "#/Reading", listed, inReport} {
			if at[place].Source != "q:gpu1.temp0" {
				t.Errorf("%s shows %s, want q:gpu1.temp0", place, at[place].Source)
			}
		}
		if r := at[listed]; r.Rule != bySource {
			t.Errorf("the listed reading %+v, want it still placed by its source", r)
		}
		if r := at[gpuTemp+"#/Reading"]; r.Rule != quantity.StatedRule || r.Surface != profile.SensorReading ||
			r.Form != quantity.BySurface {
			t.Errorf("the stated sensor row %+v, want its surface and form, the generated row's", r)
		}
		if at[gpu2Temp+"#/Reading"].Source != "q:gpu2.temp0" || len(b.Overridden) != 2 {
			t.Errorf("the second GPU %+v, %d overridden; want it named, both sensors overridden",
				at[gpu2Temp+"#/Reading"], len(b.Overridden))
		}
		old := statekey.Quantity(gpuTemp + "#/Reading")
		if b.State["q:gpu1.temp0"] != "38.375" || b.State["q:gpu2.temp0"] != "41.5" || b.State[old] != "" ||
			len(b.State) != len(plain.State) {
			t.Errorf("state of the GPUs %q, %q, under the place key %q, %d values; want the names valued alone",
				b.State["q:gpu1.temp0"], b.State["q:gpu2.temp0"], b.State[old], len(b.State))
		}
	})
	t.Run("a place stated apart keeps its own source", func(t *testing.T) {
		b, err := generate.Generate(rs, []platform.StatedRow{each, stated(inReport, "q:other")}, nums)
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]string{}
		for _, r := range b.Rows {
			at[r.Place()] = string(r.Source)
		}
		if at[inReport] != "q:other" || at[listed] != "q:gpu1.temp0" {
			t.Errorf("report entry %s, listed reading %s; want q:other and q:gpu1.temp0", at[inReport], at[listed])
		}
	})
	t.Run("a stated row at another place names it alone, keeping its surface and form", func(t *testing.T) {
		b, err := generate.Generate(rs, []platform.StatedRow{stated(inReport, "q:x")}, nums)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range b.Rows {
			if r.Place() == inReport && (string(r.Source) != "q:x" || r.Surface != profile.Report ||
				r.Form != quantity.BySurface || r.At != stampA) {
				t.Errorf("%+v, want q:x on the report surface, by surface, at its stamp", r)
			}
			if r.Place() == listed && r.Source != quantity.Source(statekey.Quantity(gpuTemp+"#/Reading")) {
				t.Errorf("the listed reading shows %s, want its quantity's own key", r.Source)
			}
		}
	})
	t.Run("one name over two quantities is refused", func(t *testing.T) {
		_, err := generate.Generate(rs, []platform.StatedRow{stated(
			"/redfish/v1/Chassis/RELAY_ACC_{g}/Sensors/RELAY_ACC_{g}_TEMP_0#/Reading", "q:gpu.temp0")}, nums)
		if !errors.Is(err, quantity.ErrQuantity) || !strings.Contains(err.Error(), "row 0 ") {
			t.Errorf("%v, want row 0 refused", err)
		}
		if _, err := generate.Generate(rs, []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:a"),
			stated(gpu2Temp+"#/Reading", "q:b")}, nums); err != nil {
			t.Errorf("a name each: %v", err)
		}
	})
}
