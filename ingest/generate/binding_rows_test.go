// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
)

const (
	sys      = "/redfish/v1/Systems/1"
	procs    = "/redfish/v1/Systems/RELAY_Board_0/Processors"
	proc1    = procs + "/ACC_1"
	proc2    = procs + "/ACC_2"
	gpuChass = "/redfish/v1/Chassis/RELAY_ACC_1"
	bios     = sys + "/Bios"
	def      = "/redfish/v1/TelemetryService/MetricReportDefinitions/D"
	timed    = "/redfish/v1/TelemetryService/MetricReports/Timed"
	cert     = "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"
	psus     = "/redfish/v1/Chassis/1/PowerSubsystem/PowerSupplies"
	legacy   = "/redfish/v1/Chassis/1/Power"
)

// stateCapture holds a case of each rule that binds a state, not a reading: a schema's state names, collection
// membership, serial numbers shown in several places, report definition wildcards, and the settings and power a
// stated row names by its machine key.
var stateCapture = map[string]string{
	sys: `{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem","PowerState":"On","SerialNumber":"SYS-1",` +
		`"Status":{"State":"Enabled","Health":"OK"},"Boot":{"PowerState":"x"}}`,
	procs: `{"@odata.type":"#ProcessorCollection.ProcessorCollection","Members@odata.count":3,"Members":[` +
		`{"@odata.id":"` + proc1 + `"},{"@odata.id":"` + proc2 + `"},{"@odata.id":"/redfish/v1/Nowhere"}]}`,
	proc1: `{"@odata.type":"#Processor.v1_24_0.Processor","Id":"ACC_1","SerialNumber":"GPU-1",` +
		`"Status":{"State":"Enabled"},"LinkStatus":"LinkUp"}`,
	proc2:    `{"@odata.type":"#Processor.v1_24_0.Processor","Id":"ACC_2","SerialNumber":"","Status":{"State":"Absent"}}`,
	gpuChass: `{"@odata.type":"#Chassis.v1_29_0.Chassis","Id":"RELAY_ACC_1","SerialNumber":"GPU-1","PowerState":7}`,
	// A certificate's serial is no part's; placeholders join nothing; two members of one collection with one serial
	// are no one part; a legacy array's member joins the resource of its part.
	cert:        `{"@odata.type":"#Certificate.v1_5_0.Certificate","SerialNumber":"GPU-1"}`,
	psus + "/0": `{"@odata.type":"#PowerSupply.v1_5_0.PowerSupply","SerialNumber":"PSU-0001"}`,
	psus + "/1": `{"@odata.type":"#PowerSupply.v1_5_0.PowerSupply","SerialNumber":"PSU-0001"}`,
	psus + "/7": `{"@odata.type":"#PowerSupply.v1_5_0.PowerSupply","SerialNumber":"PSU-7777"}`,
	legacy: `{"@odata.type":"#Power.v1_7_3.Power","PowerSupplies":[{"SerialNumber":"PSU-7777"},` +
		`{"SerialNumber":"N/A"},{"SerialNumber":"0000"},{"SerialNumber":"AAAAAA"},{"SerialNumber":"A1"}]}`,
	"/redfish/v1/Chassis/X": `{"@odata.type":"#Chassis.v1_29_0.Chassis","SerialNumber":"0000"}`,
	bios:                    `{"Attributes":{"QuietBoot":true,"BootMode":"UEFI","Timeout":5,"Unset":null}}`,
	def: `{"@odata.type":"#MetricReportDefinition.v1_4_7.MetricReportDefinition","Schedule":` +
		`{"RecurrenceInterval":"PT10S"},"Wildcards":[{"Name":"G","Values":["ACC_1","ACC_2"]}]}`,
	timed: `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricReportDefinition":{"@odata.id":"` + def + `"},` +
		`"MetricValues":[` + entry(gpuChass+"#/SerialNumber", "GPU-1", stampA) + "," +
		entry(proc1+"#/Status/State", "Enabled", "not a time") + "]}",
}

// The rules that bind states give each place a quantity of the kind its value is, every place of one state
// together, and the state's captured value.
func TestStateRows(t *testing.T) {
	b, err := generate.Generate(resources(stateCapture, nil), nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]wantQ{
		sys + "#/PowerState": {quantity.Enum, "On", []string{place(sys, "/PowerState", 0, quantity.StateRule)}},
		sys + "#/Status/State": {quantity.Enum, "Enabled",
			[]string{place(sys, "/Status/State", 0, quantity.StateRule)}},
		sys + "#/SerialNumber": {quantity.Enum, "SYS-1",
			[]string{place(sys, "/SerialNumber", 0, quantity.IdentityRule)}},
		proc1 + "#/Status/State": {quantity.Enum, "Enabled", []string{
			place(proc1, "/Status/State", 0, quantity.StateRule), place(procs, "/Members/0", 0, quantity.MemberRule),
			place(timed, "/MetricValues/1/MetricValue", reportAt, byProperty, "not a time")}},
		proc1 + "#/LinkStatus": {quantity.Enum, "LinkUp",
			[]string{place(proc1, "/LinkStatus", 0, quantity.StateRule)}},
		proc2 + "#/Status/State": {quantity.Enum, "Absent", []string{
			place(proc2, "/Status/State", 0, quantity.StateRule), place(procs, "/Members/1", 0, quantity.MemberRule)}},
		gpuChass + "#/SerialNumber": {quantity.Enum, "GPU-1", []string{
			place(gpuChass, "/SerialNumber", 0, quantity.IdentityRule),
			place(proc1, "/SerialNumber", 0, quantity.IdentityRule),
			place(timed, "/MetricValues/0/MetricValue", reportAt, byProperty, stampA)}},
		legacy + "#/PowerSupplies/0/SerialNumber": {quantity.Enum, "PSU-7777", []string{
			place(legacy, "/PowerSupplies/0/SerialNumber", 0, quantity.IdentityRule),
			place(psus+"/7", "/SerialNumber", 0, quantity.IdentityRule)}},
		def + "#/Wildcards/0/Values/0": {quantity.Enum, "ACC_1",
			[]string{place(def, "/Wildcards/0/Values/0", 0, quantity.WildcardRule)}},
		def + "#/Wildcards/0/Values/1": {quantity.Enum, "ACC_2",
			[]string{place(def, "/Wildcards/0/Values/1", 0, quantity.WildcardRule)}},
	}
	got := tableOf(b.Table)
	if !reflect.DeepEqual(got, want) {
		for id, w := range want {
			if g := got[id]; !reflect.DeepEqual(g, w) {
				t.Errorf("%s:\n got %+v\nwant %+v", id, g, w)
			}
		}
		for id := range got {
			if _, ok := want[id]; !ok {
				t.Errorf("a quantity %s, want none: a state no rule names, a state below the top, an empty serial, "+
					"a number where a state is named, a member with no state, a certificate's serial, a placeholder, "+
					"one serial on two members of a collection", id)
			}
		}
	}
	for id, w := range want {
		if v, ok := b.State[statekey.Quantity(id)]; !ok || v != w.value {
			t.Errorf("state of %s %q (%v), want %q", id, v, ok, w.value)
		}
	}
	t.Run("each place is written as what it shows: a state's text, a member listed while it is present", func(t *testing.T) {
		at := b.Bounds(profile.Profile{})
		kinds := map[string]controller.Kind{}
		for path, bs := range at {
			for _, x := range bs {
				kinds[path+"#"+x.Pointer] = x.Kind
			}
		}
		for place, k := range map[string]controller.Kind{sys + "#/PowerState": controller.Text,
			procs + "#/Members/0": controller.Member, def + "#/Wildcards/0/Values/1": controller.Member,
			proc1 + "#/SerialNumber": controller.Text, timed + "#/MetricValues/0/MetricValue": controller.Text} {
			if kinds[place] != k {
				t.Errorf("%s written as %d, want %d", place, kinds[place], k)
			}
		}
	})
}

// A stated row may bind a place to a region or a setting of the machine by its key, or to a component's presence;
// the state is read from the place the row binds, and a presence holds none.
func TestStatedKeys(t *testing.T) {
	rows := []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
		stated(bios+"#/Attributes/{name*}", "host.setting.{name}"), stated(procs+"/ACC_{n}#/Status/State", "c:gpu{n}")}
	b, err := generate.Generate(resources(stateCapture, nil), rows, nums)
	if err != nil {
		t.Fatal(err)
	}
	wantState := map[statekey.Key]string{"host.power": "on", "host.setting.QuietBoot": "true",
		"host.setting.BootMode": "UEFI", "host.setting.Timeout": "5"}
	for k, v := range wantState {
		if b.State[k] != v {
			t.Errorf("state %s = %q, want %q", k, b.State[k], v)
		}
	}
	for k := range b.State {
		if k == "c:gpu1" || k == "c:gpu2" || k == "host.setting.Unset" {
			t.Errorf("state holds %s: a presence holds no state, nor does a null", k)
		}
	}
	at := b.Bounds(profile.Profile{})
	got := map[string]controller.BoundProperty{}
	for path, bs := range at {
		for _, x := range bs {
			got[path+"#"+x.Pointer] = x
		}
	}
	for place, w := range map[string]controller.BoundProperty{
		sys + "#/PowerState": {Pointer: "/PowerState", Key: "host.power", Kind: controller.Text},
		bios + "#/Attributes/QuietBoot": {Pointer: "/Attributes/QuietBoot", Key: "host.setting.QuietBoot",
			Kind: controller.Bool},
		bios + "#/Attributes/BootMode": {Pointer: "/Attributes/BootMode",
			Key: "host.setting.BootMode", Kind: controller.Text},
		bios + "#/Attributes/Timeout": {Pointer: "/Attributes/Timeout", Key: "host.setting.Timeout"},
		proc1 + "#/Status/State":      {Pointer: "/Status/State", Part: "gpu1", Kind: controller.Text},
		procs + "#/Members/1":         {Pointer: "/Members/1", Part: "gpu2", Kind: controller.Member},
	} {
		if g, ok := got[place]; !ok || !reflect.DeepEqual(g, w) {
			t.Errorf("%s: %+v (%v), want %+v", place, g, ok, w)
		}
	}
	t.Run("a source that names no key is refused", func(t *testing.T) {
		for _, src := range []string{"c:", "power", "host.Power", ".power", "host.", "c:gpu{n}x{m}", "q:"} {
			_, err := generate.Generate(resources(stateCapture, nil), []platform.StatedRow{stated(sys+"#/PowerState", src)}, nums)
			if !errors.Is(err, binding.ErrRow) {
				t.Errorf("source %q: %v, want %v", src, err, binding.ErrRow)
			}
		}
	})
}

// The report entries a controller refreshes: those whose quantity holds a value and whose Timestamp reads, each on
// its definition's interval, holding the value the capture shows where its quantity can hold it.
func TestEntries(t *testing.T) {
	bodies := maps.Clone(stateCapture)
	bodies[report] = `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` +
		entry(gpuTemp, "38.375000", stampA) + "," + entry(cpuTemp+"#/Reading", "nan", stampB) + "]}"
	bodies[gpuTemp] = sensor("RELAY_ACC_1_TEMP_0", "Temperature", "Cel", "38.375", 0)
	bodies[cpuTemp] = sensor("ProcTempA", "Temperature", "Cel", "null", 1)
	b, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:gpu1.temp0")}, nums)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := time.Parse(time.RFC3339, stampA)
	want := []controller.Entry{
		{ID: report + "#/MetricValues/0/MetricValue", Of: "gpu1.temp0", Every: time.Second, Captured: a,
			Held: machine.Value{Text: "38.375000", Validity: machine.Valid}},
		{ID: timed + "#/MetricValues/0/MetricValue", Of: gpuChass + "#/SerialNumber", Every: 10 * time.Second, Captured: a,
			Held: machine.Value{Text: "GPU-1", Validity: machine.Valid}},
	}
	got := b.Entries()
	slices.SortFunc(got, func(x, y controller.Entry) int { return strings.Compare(x.ID, y.ID) })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries %+v,\nwant %+v", got, want)
	}
	t.Run("an entry captured holding no value its quantity can hold holds none", func(t *testing.T) {
		bodies := maps.Clone(bodies)
		bodies[report] = strings.Replace(bodies[report], `"38.375000"`, `"nan"`, 1)
		b, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:gpu1.temp0")},
			nums)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(b.Entries(), func(e controller.Entry) bool { return e.Of == "gpu1.temp0" })
		if i < 0 || b.Entries()[i].Held != (machine.Value{}) {
			t.Errorf("entries %+v, want the temperature's holding no value", b.Entries())
		}
	})
	t.Run("a stated row at an entry's place keeps the value it was captured holding", func(t *testing.T) {
		b, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:gpu1.temp0"),
			stated(report+"#/MetricValues/0/MetricValue", "q:gpu1.temp0")}, nums)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(b.Entries(), func(e controller.Entry) bool { return e.ID == want[0].ID })
		if i < 0 || b.Entries()[i] != want[0] {
			t.Errorf("entries %+v, want %+v among them", b.Entries(), want[0])
		}
	})
	t.Run("an entry's place names its entry and its stamp", func(t *testing.T) {
		for _, x := range b.Bounds(profile.Profile{})[report] {
			if x.Pointer == "/MetricValues/0/MetricValue" && (x.Entry != want[0].ID || x.Stamp != "/MetricValues/0/Timestamp") {
				t.Errorf("%+v, want its entry and stamp", x)
			}
		}
	})
	t.Run("an entry's place takes its controller's report entry forms, and no other place takes any", func(t *testing.T) {
		own, relayed := profile.EntryForms{Bools: profile.Digits, Invalid: "nan", Stale: "/S"}, profile.EntryForms{Invalid: "x"}
		formed := func(f profile.EntryForms) profile.Bodies {
			return profile.Bodies{Report: profile.Value[profile.EntryForms]{V: f}}
		}
		p := profile.Profile{Bodies: formed(own), Relays: map[string]profile.Relay{"relay": {Bodies: formed(relayed)}}}
		rs := resources(bodies, nil)
		for i := range rs {
			rs[i].Controller = map[bool]string{true: "relay", false: "bmc"}[rs[i].Path == report]
		}
		b, err := generate.Generate(rs, []platform.StatedRow{stated(gpuTemp+"#/Reading", "q:gpu1.temp0")}, nums)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for path, xs := range b.Bounds(p) {
			for _, x := range xs {
				want := map[bool]profile.EntryForms{true: own}[x.Entry != ""]
				if path == report && x.Entry != "" {
					want = relayed
				}
				if x.Forms != want {
					t.Errorf("%s#%s takes the forms %+v, want %+v", path, x.Pointer, x.Forms, want)
				}
				seen[path] = seen[path] || x.Entry != ""
			}
		}
		if !seen[report] || !seen[timed] {
			t.Fatalf("entries bound in %v, want in both reports", seen)
		}
	})
	t.Run("an interval past what a duration holds is no interval: the entry refreshes every second", func(t *testing.T) {
		bodies := maps.Clone(stateCapture)
		bodies[def] = strings.Replace(bodies[def], "PT10S", "P213504D", 1)
		b, err := generate.Generate(resources(bodies, nil), nil, nums)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range b.Entries() {
			if e.Every != time.Second {
				t.Errorf("%+v, want every second", e)
			}
		}
	})
}

// The controller's binding writes each path's places as Bounds gives them, tags a relayed body by the relay's rule,
// and writes null for an unreadable reading only where the profile says the controller does.
func TestBind(t *testing.T) {
	p := tierOne(0)
	relayCtl := p.Relays["relay"]
	relayCtl.Bodies.UnreadNull = profile.Value[bool]{V: false}
	p.Bodies.UnreadNull, p.Relays = profile.Value[bool]{V: true}, map[string]profile.Relay{"relay": relayCtl}
	var rs []quantity.Resource
	for path, body := range capture {
		c := "bmc"
		if strings.Contains(path, "RELAY_") {
			c = "relay"
		}
		rs = append(rs, quantity.Resource{Path: path, Body: []byte(body), Controller: c})
	}
	b, err := generate.Generate(rs, nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	owner := func(path string) string {
		if path == gpuTemp {
			return "relay"
		}
		return "bmc"
	}
	cb := b.Bind(p, owner)
	if cb.At == nil || cb.ETag == nil {
		t.Fatal("no places or tags")
	}
	bounds := b.Bounds(p)
	for _, path := range []string{gpuTemp, cpuTemp, report} {
		if !reflect.DeepEqual(cb.At(path), bounds[path]) {
			t.Errorf("%s: %+v, want %+v", path, cb.At(path), bounds[path])
		}
	}
	if cb.ETag(gpuTemp) != p.Relays["relay"].Bodies.ETag.V || cb.ETag(cpuTemp) != p.Bodies.ETag.V {
		t.Errorf("tags %+v and %+v, want the relay's and the BMC's", cb.ETag(gpuTemp), cb.ETag(cpuTemp))
	}
	nulls := map[string]bool{}
	for path, bs := range bounds {
		for _, x := range bs {
			nulls[path+"#"+x.Pointer] = x.Null
		}
	}
	relayCtl.Bodies.UnreadNull = profile.Value[bool]{V: true}
	p.Relays = map[string]profile.Relay{"relay": relayCtl}
	for _, x := range b.Bounds(p)[report] {
		if x.Null {
			t.Errorf("%+v: null for a report entry, which holds its last refresh", x)
		}
	}
	if !nulls[cpuTemp+"#/Reading"] || nulls[gpuTemp+"#/Reading"] || nulls[report+"#/MetricValues/2/MetricValue"] {
		t.Errorf("null at the BMC's sensor %v, the relayed's %v, a report entry %v; want only the BMC's, as its profile says",
			nulls[cpuTemp+"#/Reading"], nulls[gpuTemp+"#/Reading"], nulls[report+"#/MetricValues/2/MetricValue"])
	}
}

// One name may stand at the authoritative places of several quantities where a stated row marks it shared; unmarked,
// or over places that read apart, it is refused.
func TestSharedKey(t *testing.T) {
	const chassis = "/redfish/v1/Chassis/1"
	bodies := maps.Clone(stateCapture)
	bodies[chassis] = `{"@odata.type":"#Chassis.v1_28_0.Chassis","PowerState":"On"}`
	shared := stated(chassis+"#/PowerState", "host.power")
	shared.Shared = true
	b, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
		shared}, nums)
	if err != nil {
		t.Fatal(err)
	}
	if got := placed(b); got[sys+"#/PowerState"] != "host.power" || got[chassis+"#/PowerState"] != "host.power" {
		t.Errorf("rows %v, want both places on host.power", got)
	}
	if b.State["host.power"] != "on" {
		t.Errorf("state %q, want On", b.State["host.power"])
	}
	t.Run("unmarked, one name over two quantities is refused", func(t *testing.T) {
		_, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
			stated(chassis+"#/PowerState", "host.power")}, nums)
		if !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("%v, want %v", err, quantity.ErrQuantity)
		}
	})
	t.Run("marked, a name over places that read apart is refused", func(t *testing.T) {
		bodies := maps.Clone(bodies)
		bodies[chassis] = `{"@odata.type":"#Chassis.v1_28_0.Chassis","PowerState":"Off"}`
		_, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(sys+"#/PowerState", "host.power"),
			shared}, nums)
		if !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("%v, want %v", err, quantity.ErrQuantity)
		}
	})
	t.Run("stated text that names one key twice with two values is refused", func(t *testing.T) {
		bodies := maps.Clone(stateCapture)
		bodies[bios] = `{"Attributes":{"A":"x"},"Pending":{"A":"y"}}`
		_, err := generate.Generate(resources(bodies, nil), []platform.StatedRow{stated(bios+"#/{k*}/A", "host.setting.A")}, nums)
		if !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("%v, want %v", err, quantity.ErrQuantity)
		}
	})
}

// A link and the path it names are one resource whichever of the two closes with a slash: a collection's member, a
// report entry's property and a report's definition.
func TestLinksWithClosingSlash(t *testing.T) {
	bodies := maps.Clone(stateCapture)
	bodies[gpuTemp] = sensor("RELAY_ACC_1_TEMP_0", "Temperature", "Cel", "38.375", 0)
	bodies[proc1] = strings.Replace(bodies[proc1], `"Id"`, `"Oem":{"Width":8},"Id"`, 1)
	bodies[timed] = strings.Replace(bodies[timed], `"MetricValues":[`, `"MetricValues":[`+entry(gpuTemp, "38.375", stampA)+","+
		entry(proc1+"#/Oem/Width", "8", stampA)+",", 1)
	listed := gpuChass + "/ThermalSubsystem/ThermalMetrics"
	bodies[listed] = `{"@odata.type":"#ThermalMetrics.v1_0_0.ThermalMetrics",` +
		`"TemperatureReadingsCelsius":[{"DataSourceUri":"` + gpuTemp + `","Reading":38.375}]}`
	generated := func(t *testing.T, bodies map[string]string) generate.Binding {
		t.Helper()
		b, err := generate.Generate(resources(bodies, nil), nil, nums)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	want := generated(t, bodies)
	t.Run("the links close with a slash the captured paths do not", func(t *testing.T) {
		closed := strings.NewReplacer(`"`+proc1+`"}`, `"`+proc1+`/"}`, `"`+def+`"}`, `"`+def+`/"}`, proc1+"#/", proc1+"/#/",
			gpuChass+"#/", gpuChass+"/#/", `"MetricProperty":"`+gpuTemp+`"`, `"MetricProperty":"`+gpuTemp+`/"`,
			`"DataSourceUri":"`+gpuTemp+`"`, `"DataSourceUri":"`+gpuTemp+`/"`)
		linked := map[string]string{}
		for p, b := range bodies {
			linked[p] = closed.Replace(b)
		}
		got := generated(t, linked)
		if !reflect.DeepEqual(tableOf(got.Table), tableOf(want.Table)) {
			t.Errorf("table %+v,\nwant %+v", tableOf(got.Table), tableOf(want.Table))
		}
		every := func(b generate.Binding) map[string]time.Duration {
			out := map[string]time.Duration{}
			for _, e := range b.Entries() {
				out[e.ID] = e.Every
			}
			return out
		}
		if g, w := every(got), every(want); !maps.Equal(g, w) || w[timed+"#/MetricValues/0/MetricValue"] != 10*time.Second {
			t.Errorf("entries refresh every %v, want %v", g, w)
		}
	})
	t.Run("the captured paths close with a slash the links do not", func(t *testing.T) {
		slashed := maps.Clone(bodies)
		for _, p := range []string{proc1, def, gpuTemp} {
			slashed[p+"/"] = slashed[p]
			delete(slashed, p)
		}
		got := generated(t, slashed)
		table := tableOf(got.Table)
		for id, place := range map[string]string{
			proc1 + "/#/Status/State": place(procs, "/Members/0", 0, quantity.MemberRule),
			proc1 + "/#/Oem/Width":    place(timed, "/MetricValues/1/MetricValue", reportAt, byProperty, stampA),
			gpuTemp + "/#/Reading":    place(timed, "/MetricValues/0/MetricValue", reportAt, byProperty, stampA),
		} {
			if !slices.Contains(table[id].places, place) {
				t.Errorf("%s is shown at %q, want %q among them", id, table[id].places, place)
			}
		}
		source := place(listed, "/TemperatureReadingsCelsius/0/Reading", profile.Listed, quantity.SourceRule)
		if id := gpuTemp + "/#/Reading"; !slices.Contains(table[id].places, source) {
			t.Errorf("%s is shown at %q, want its listed reading %q", id, table[id].places, source)
		}
		for _, e := range got.Entries() {
			if e.Every != 10*time.Second {
				t.Errorf("%+v, want its definition's ten seconds", e)
			}
		}
		if len(got.Entries()) == 0 {
			t.Error("no entries")
		}
	})
}
