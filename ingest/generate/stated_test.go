// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
)

const (
	thermal  = c1 + "/Thermal"
	gpu2Temp = "/redfish/v1/Chassis/RELAY_ACC_2/Sensors/RELAY_ACC_2_TEMP_0"
	// gpuDetails is the place the family's own copies of the GPU temperatures sit at, under the GPU rollup.
	gpuDetails = `/redfish/v1/Chassis/1/Thermal#/Temperatures/{i:Name="GPU Temp"}/Oem/Vendor/Details/GPU {n} Temp`
)

// details is a capture whose BMC writes its own copies of the relayed controller's GPU temperatures beside their rollup.
var details = map[string]string{
	thermal: `{"@odata.type":"#Thermal.v1_6_2.Thermal","Temperatures":[{"Name":"CPU1 Temp","ReadingCelsius":52},` +
		`{"Name":"GPU Temp","ReadingCelsius":41,"Oem":{"Vendor":{"Details":{"GPU 1 Temp":"38","GPU 2 Temp":"41",` +
		`"HBM 1 Temp":"30","Spare  Temp":"0"}}}},{"Name":"System Temp","ReadingCelsius":28,"Count":"2"}],` +
		`"Oem":{"Labels":{"Name":"GPU Temp","Value":1}}}`,
	report: `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` + entry(gpuTemp, "38.375000", stampA) +
		"," + entry(gpu2Temp, "41.500000", stampA) + "]}",
	"/redfish/v1/Chassis/x~y/Thermal": `{"x~y":1}`,
	gpuTemp:                           sensor("RELAY_ACC_1_TEMP_0", "Temperature", "Cel", "38.375", 0),
	gpu2Temp:                          sensor("RELAY_ACC_2_TEMP_0", "Temperature", "Cel", "41.5", 0),
}

func stated(at, source string) platform.StatedRow {
	return platform.StatedRow{At: at, Stated: true, Source: source}
}

// placed are b's stated rows as place and source.
func placed(b generate.Binding) map[string]string {
	out := map[string]string{}
	for _, r := range b.Rows {
		if r.Rule == generate.StatedRule {
			out[r.Place()] = string(r.Source)
		}
	}
	return out
}

func TestStated(t *testing.T) {
	rs := resources(details, nil)
	t.Run("a template expands to every captured place it matches, its source to each match", func(t *testing.T) {
		for _, c := range []struct {
			name string
			rows []platform.StatedRow
			want map[string]string
		}{
			{"a selected member and a hole in a name", []platform.StatedRow{stated(gpuDetails, "q:gpu{n}.temp0")},
				map[string]string{
					thermal + "#/Temperatures/1/Oem/Vendor/Details/GPU 1 Temp": "q:gpu1.temp0",
					thermal + "#/Temperatures/1/Oem/Vendor/Details/GPU 2 Temp": "q:gpu2.temp0"}},
			{"a hole in the path and a selected index", []platform.StatedRow{stated(
				`/redfish/v1/Chassis/{c}/Thermal#/Temperatures/{i:Name="CPU1 Temp"}/ReadingCelsius`, "q:cpu.{c}.{i}")},
				map[string]string{thermal + "#/Temperatures/0/ReadingCelsius": "q:cpu.1.0"}},
			{"a hole named twice binds one text", []platform.StatedRow{stated(
				`/redfish/v1/Chassis/{n}/Thermal#/Temperatures/{n}/ReadingCelsius`, "q:x{n}")},
				map[string]string{thermal + "#/Temperatures/1/ReadingCelsius": "q:x1"}},
			{"a report entry selected by the property it names, slashes and all", []platform.StatedRow{stated(
				report+`#/MetricValues/{i:MetricProperty="`+gpu2Temp+`"}/MetricValue`, "q:r{i}")},
				map[string]string{report + "#/MetricValues/1/MetricValue": "q:r1"}},
			{"a hole binds a pointer's text unescaped", []platform.StatedRow{stated(
				"/redfish/v1/Chassis/{k}/Thermal#/{k}", "q:k")},
				map[string]string{"/redfish/v1/Chassis/x~y/Thermal#/x~0y": "q:k"}},
			{"a literal place", []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:gpu1.temp0")},
				map[string]string{gpuTemp + "#/Reading": "q:gpu1.temp0"}},
			{"holes across sensors", []platform.StatedRow{stated(
				"/redfish/v1/Chassis/RELAY_ACC_{g}/Sensors/RELAY_ACC_{g}_TEMP_0#/Reading", "q:gpu{g}.temp0")},
				map[string]string{gpuTemp + "#/Reading": "q:gpu1.temp0", gpu2Temp + "#/Reading": "q:gpu2.temp0"}},
		} {
			b, err := generate.Generate(rs, c.rows, nums)
			if got := placed(b); err != nil || !maps.Equal(got, c.want) {
				t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
			}
		}
	})
	t.Run("a template matches only what it names", func(t *testing.T) {
		for name, at := range map[string]string{
			"a selector compares a string member, not a number": `/redfish/v1/Chassis/1/Thermal#/Temperatures/` +
				`{i:ReadingCelsius="52"}/Name`,
			"a selector takes an array index, not a member's name": `/redfish/v1/Chassis/1/Thermal#/Oem/` +
				`{i:Name="GPU Temp"}/Value`,
			"a hole binds no empty text":       thermal + "#/Temperatures/1/Oem/Vendor/Details/Spare {n} Temp",
			"a place that is not a scalar":     thermal + "#/Temperatures/1/Oem",
			"a path nothing was captured at":   "/redfish/v1/Chassis/9/Thermal#/Temperatures/0/ReadingCelsius",
			"a template longer than any place": thermal + "#/Temperatures/{i}/ReadingCelsius/More",
			"a selector on a member it lacks":  `/redfish/v1/Chassis/1/Thermal#/Temperatures/{i:Label="GPU Temp"}/Name`,
		} {
			_, err := generate.Generate(rs, []platform.StatedRow{stated(at, "q:x")}, nums)
			if !errors.Is(err, generate.ErrUnplaced) {
				t.Errorf("%s: %v, want it to match no place", name, err)
			}
		}
	})
	t.Run("a row out of the grammar is refused, its index named and no text of it", func(t *testing.T) {
		const canary = "Zq9canary"
		ok := thermal + "#/Temperatures/{i}/Name" + canary
		for name, r := range map[string]platform.StatedRow{
			"no pointer":                    stated(thermal+canary, "q:x"),
			"a relative path":               stated("redfish"+canary+"#/a", "q:x"),
			"a relative pointer":            stated(thermal+"#a"+canary, "q:x"),
			"an unclosed hole":              stated(thermal+"#/Temperatures/{i"+canary, "q:x"),
			"two holes in a segment":        stated(thermal+"#/{i}{j}/"+canary, "q:x"),
			"an upper-case hole":            stated(thermal+"#/{I}/"+canary, "q:x"),
			"a selector value unquoted":     stated(thermal+"#/{i:Name=GPU}/"+canary, "q:x"),
			"a selector with no member":     stated(thermal+`#/{i:="GPU"}/`+canary, "q:x"),
			"a selector in the path":        stated(`/redfish/v1/{i:Name="x"}#/`+canary, "q:x"),
			"a stray brace":                 stated(thermal+"#/x}y/"+canary, "q:x"),
			"a source not a quantity":       stated(ok, "gpu1"+canary),
			"a source hole the place lacks": stated(ok, "q:gpu{m}"+canary),
			"an unclosed source hole":       stated(ok, "q:gpu{i"+canary),
			"an unknown transform":          {At: ok, Stated: true, Source: "q:x", Transform: "ceil" + canary},
			"an unknown form":               {At: ok, Stated: true, Source: "q:x", Form: "hex" + canary},
			"a row not marked stated":       {At: ok, Source: "q:x"},
			"a selector value with a quote": stated(thermal+`#/Temperatures/{i:Name="a"b"}`, "q:x"+canary),
			"a selector value unclosed":     stated(thermal+`#/Temperatures/{i:Name="x/y}/`+canary, "q:x"),
		} {
			_, err := generate.Generate(rs, []platform.StatedRow{stated(thermal+"#/Temperatures/0/Name", "q:a"), r}, nums)
			if !errors.Is(err, generate.ErrRow) || !strings.Contains(err.Error(), "row 1 ") ||
				strings.Contains(err.Error(), canary) {
				t.Errorf("%s: %v; want row 1 refused in the grammar, quoting none of it", name, err)
			}
		}
	})
	t.Run("a source hole that binds more than a name's characters is refused", func(t *testing.T) {
		at := `/redfish/v1/Chassis/1/Thermal#/Temperatures/{i:Name="GPU Temp"}/Oem/Vendor/Details/{d}`
		_, err := generate.Generate(rs, []platform.StatedRow{stated(at, "q:{d}")}, nums)
		if !errors.Is(err, generate.ErrRow) || !strings.Contains(err.Error(), "row 0 ") {
			t.Errorf("a source bound to text with a space: %v, want row 0 refused", err)
		}
		if _, err := generate.Generate(rs, []platform.StatedRow{stated(at, "q:x")}, nums); err != nil {
			t.Errorf("the same place with a source of no hole: %v", err)
		}
	})
	t.Run("a source of a character no name holds is refused", func(t *testing.T) {
		at := thermal + "#/Temperatures/0/Name"
		if _, err := generate.Generate(rs, []platform.StatedRow{stated(at, "host.setting.a b")}, nums); !errors.Is(err,
			generate.ErrRow) {
			t.Errorf("a setting named with a space: %v, want %v", err, generate.ErrRow)
		}
		if _, err := generate.Generate(rs, []platform.StatedRow{stated(at, "host.setting.a_b")}, nums); err != nil {
			t.Errorf("a setting named in a name's characters: %v", err)
		}
	})
	t.Run("a captured word is held as the machine's, and one it has none for is refused, quoting none of it", func(t *testing.T) {
		const sys = "/redfish/v1/Systems/1"
		rows := []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
			stated(sys+"#/Boot/BootSourceOverrideEnabled", "host.boot-enabled")}
		served := func(power string) []generate.Resource {
			return resources(map[string]string{sys: `{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem",` +
				`"PowerState":"` + power + `","Boot":{"BootSourceOverrideEnabled":"Once"}}`}, nil)
		}
		b, err := generate.Generate(served("PoweringOn"), rows, nums)
		if err != nil || b.State[machine.Region("host", machine.PowerRegion)] != machine.PoweringOn ||
			b.State[machine.Region("host", machine.BootEnabled)] != machine.Once {
			t.Errorf("Generate = %v, %v; want the machine's words held", b.State, err)
		}
		for _, w := range []string{"Paused", machine.PowerOn} {
			_, err := generate.Generate(served(w), rows, nums)
			if !errors.Is(err, generate.ErrWord) || !strings.Contains(err.Error(), "row 0 ") ||
				strings.Contains(err.Error(), "Paused") {
				t.Errorf("PowerState %s: %v, want row 0 refused as %v, quoting nothing", w, err, generate.ErrWord)
			}
		}
	})
	t.Run("a setting named from two holes is refused as a quantity apart from its places", func(t *testing.T) {
		_, err := generate.Generate(rs, []platform.StatedRow{stated(thermal+"#/Temperatures/{a}/{b}", "a.setting.{a}")}, nums)
		if !errors.Is(err, generate.ErrQuantity) {
			t.Errorf("%v, want %v", err, generate.ErrQuantity)
		}
	})
	t.Run("two rows that bind one place are refused", func(t *testing.T) {
		_, err := generate.Generate(rs, []platform.StatedRow{stated(thermal+"#/Temperatures/0/ReadingCelsius", "q:a"),
			stated(`/redfish/v1/Chassis/1/Thermal#/Temperatures/{i:Name="CPU1 Temp"}/ReadingCelsius`, "q:b")}, nums)
		if !errors.Is(err, generate.ErrConflict) {
			t.Errorf("%v, want the second row refused", err)
		}
	})
	t.Run("rows past their bounds are refused", func(t *testing.T) {
		long := thermal + "#/Temperatures/0/" + strings.Repeat("n", 1<<10)
		holes := thermal + "#/" + strings.Repeat("{a}/", 9) + "x"
		name0 := stated(thermal+"#/Temperatures/0/Name", "q:a")
		for name, rows := range map[string][]platform.StatedRow{
			"a place over 1 KiB":       {stated(long, "q:x")},
			"a source over 1 KiB":      {stated(thermal+"#/Temperatures/0/Name", "q:"+strings.Repeat("s", 1<<10))},
			"more than eight holes":    {stated(holes, "q:x")},
			"more rows than the bound": slices.Repeat([]platform.StatedRow{name0}, 1<<15+1),
		} {
			if _, err := generate.Generate(rs, rows, nums); !errors.Is(err, generate.ErrTooLarge) {
				t.Errorf("%s: %v, want it over the bound", name, err)
			}
		}
		_, err := generate.Generate(rs, slices.Repeat([]platform.StatedRow{name0}, 1<<15+1), nums)
		if !errors.Is(err, generate.ErrManyRows) {
			t.Errorf("more rows than the bound: %v, want them more than the bound on rows", err)
		}
		if _, err := generate.Generate(rs, slices.Repeat([]platform.StatedRow{name0}, 1<<15), nums); errors.Is(err,
			generate.ErrManyRows) || !errors.Is(err, generate.ErrConflict) {
			t.Errorf("as many rows as the bound: %v, want them read, the second binding the first's place", err)
		}
		// A source that expands past 1 KiB is over it too, however short as written.
		wide := map[string]string{thermal: `{"` + strings.Repeat("k", 900) + `":1}`}
		_, err = generate.Generate(resources(wide, nil), []platform.StatedRow{stated(thermal+"#/{k}", "q:{k}{k}")}, nums)
		if !errors.Is(err, generate.ErrTooLarge) {
			t.Errorf("a source expanded past 1 KiB: %v, want it over the bound", err)
		}
	})
}

// A body that is a bare scalar or not JSON binds nothing; one over its bounds, or built to cost what its size does
// not, refuses the first row that matches its path. Either is read once however many rows match it.
func TestStatedBodies(t *testing.T) {
	name := strings.Repeat("n", 1000)
	deep := strings.Repeat(`{"`+name+`":`, 60) + "[" + strings.Repeat("0,", 30000) + "0]" + strings.Repeat("}", 60)
	wide := `{"Pad":[` + strings.Repeat("0,", 1<<16) + "0]}"
	key := strings.Repeat("k", 990)
	for what, body := range map[string]string{"a number": "1", "not JSON": "{",
		"deep": deep, "wide": wide, "a pointer over 1 KiB": `{"` + strings.Repeat("k", 1<<10) + `":1}`,
		"pointers over 16 MiB in all": `{"` + key + `":[` + strings.Repeat("0,", 20000) + "0]}"} {
		rs := resources(map[string]string{thermal: body, gpuTemp: details[gpuTemp]}, nil)
		rows := []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:a")}
		for i := range 64 {
			rows = append(rows, stated(fmt.Sprintf("/redfish/v1/Chassis/{c%d}/Thermal#/{p}", i), "q:x"),
				stated(fmt.Sprintf("/redfish/v1/Chassis/{c%d}/Thermal#/{p}/{i}", i), "q:x"))
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := generate.Generate(rs, rows, nums)
		runtime.ReadMemStats(&after)
		want := generate.ErrTooLarge
		if len(body) < 8 {
			want = generate.ErrUnplaced
		}
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "row 1 ") ||
			after.TotalAlloc-before.TotalAlloc > 256<<20 {
			t.Errorf("%s: %v after allocating %d bytes; want row 1 refused (%v), under 256 MiB", what, err,
				after.TotalAlloc-before.TotalAlloc, want)
		}
	}
}

// indexed is an error that names a row.
var indexed = regexp.MustCompile(`row [0-9]`)

// overrideHolds holds that a stated row overrides the row inferred at its place, beside which the inferred one is kept,
// and adds a row at a place nothing bound.
func overrideHolds(t *testing.T, rs []generate.Resource) {
	t.Helper()
	plain, err := generate.Generate(rs, nil, nums)
	if err != nil || len(plain.Rows) == 0 {
		t.Fatalf("%d rows: %v", len(plain.Rows), err)
	}
	inferred := plain.Rows[0]
	unbound := inferred.Path + "#/@odata.type"
	b, err := generate.Generate(rs, []platform.StatedRow{
		{At: inferred.Place(), Stated: true, Source: "q:stated.one", Transform: "floor", Form: "int-string"},
		stated(unbound, "q:stated.two")}, nums)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]generate.Row{}
	for _, r := range b.Rows {
		at[r.Place()] = r
	}
	// The override wins at its place, and the inferred row stays beside it for review.
	want := generate.Row{Path: inferred.Path, Pointer: inferred.Pointer, Controller: inferred.Controller,
		Rule: generate.StatedRule, Source: "q:stated.one", Surface: inferred.Surface, Form: generate.IntString,
		Transform: generate.Floor, At: inferred.At, Kind: inferred.Kind}
	if at[inferred.Place()] != want || !slices.Equal(b.Overridden, []generate.Row{inferred}) {
		t.Errorf("at the overridden place %+v, overridden %+v;\nwant %+v and the inferred %+v",
			at[inferred.Place()], b.Overridden, want, inferred)
	}
	// A stated row at a place nothing bound adds a row and overrides nothing.
	if r := at[unbound]; r.Rule != generate.StatedRule || r.Source != "q:stated.two" || r.Form != generate.AsCaptured {
		t.Errorf("at an unbound place %+v, want the stated row as captured", r)
	}
	if len(b.Rows) != len(plain.Rows)+1 {
		t.Errorf("%d rows, want %d: the generated ones with one in place of the other, and one more", len(b.Rows),
			len(plain.Rows)+1)
	}
	for _, r := range plain.Rows[1:] {
		if at[r.Place()] != r {
			t.Errorf("%s: %+v, want the generated %+v", r.Place(), at[r.Place()], r)
		}
	}
	// The overridden rows hold the inferred row as it was inferred, and no stated one.
	var g generate.Row
	found := false
	for _, r := range b.Overridden {
		if r.Place() == inferred.Place() {
			g, found = r, true
		}
		if r.Rule == generate.StatedRule {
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
		at := map[string]generate.Row{}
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
		if r := at[gpuTemp+"#/Reading"]; r.Rule != generate.StatedRule || r.Surface != profile.SensorReading ||
			r.Form != generate.BySurface {
			t.Errorf("the stated sensor row %+v, want its surface and form, the generated row's", r)
		}
		if at[gpu2Temp+"#/Reading"].Source != "q:gpu2.temp0" || len(b.Overridden) != 2 {
			t.Errorf("the second GPU %+v, %d overridden; want it named, both sensors overridden",
				at[gpu2Temp+"#/Reading"], len(b.Overridden))
		}
		old := machine.Quantity(gpuTemp + "#/Reading")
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
				r.Form != generate.BySurface || r.At != stampA) {
				t.Errorf("%+v, want q:x on the report surface, by surface, at its stamp", r)
			}
			if r.Place() == listed && r.Source != generate.Source(machine.Quantity(gpuTemp+"#/Reading")) {
				t.Errorf("the listed reading shows %s, want its quantity's own key", r.Source)
			}
		}
	})
	t.Run("one name over two quantities is refused", func(t *testing.T) {
		_, err := generate.Generate(rs, []platform.StatedRow{stated(
			"/redfish/v1/Chassis/RELAY_ACC_{g}/Sensors/RELAY_ACC_{g}_TEMP_0#/Reading", "q:gpu.temp0")}, nums)
		if !errors.Is(err, generate.ErrQuantity) || !strings.Contains(err.Error(), "row 0 ") {
			t.Errorf("%v, want row 0 refused", err)
		}
		if _, err := generate.Generate(rs, []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:a"),
			stated(gpu2Temp+"#/Reading", "q:b")}, nums); err != nil {
			t.Errorf("a name each: %v", err)
		}
	})
}

// The pointers a stated row may bind are a body's scalars as a row reads them, and none of a body it binds nothing in.
func TestPointers(t *testing.T) {
	if got := generate.Pointers([]byte(`{"Reading":1,"Status":{"State":"Enabled"},"Links":[]}`)); !slices.Equal(got,
		[]string{"/Reading", "/Status/State"}) {
		t.Errorf("Pointers = %q, want the two scalars", got)
	}
	for _, body := range []string{"{", "1", `{"Pad":[` + strings.Repeat("0,", 1<<16) + "0]}"} {
		if got := generate.Pointers([]byte(body)); len(got) != 0 {
			t.Errorf("Pointers of %.8q... = %q, want none", body, got)
		}
	}
}
