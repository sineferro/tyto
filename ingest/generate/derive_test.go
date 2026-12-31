// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"errors"
	"fmt"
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
	"github.com/sineferro/tyto/ingest/generate"
)

// hosted is a platform whose BMC powers one computer that has a boot progress, stating what hosts and wiring say.
func hosted(hosts map[string]platform.Host, boot time.Duration) *platform.Platform {
	var stated *time.Duration
	if boot != 0 {
		stated = &boot
	}
	return &platform.Platform{Hardware: platform.Hardware{
		Computers:  map[string]platform.Computer{"host": {}},
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host", Boot: stated}},
		Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion, statekey.BootProgress}}},
		Hosts:      hosts}}
}

func rowsOf(d generate.Derived) map[string]profile.Sourced {
	out := map[string]profile.Sourced{}
	for _, r := range append(d.Rows, d.Boot) {
		out[r.Name] = r
	}
	return out
}

func TestDeriveDefaults(t *testing.T) {
	t.Run("what the platform states is a manual row, and the host runs on it", func(t *testing.T) {
		stated := map[string]platform.Host{"host": {Post: []platform.PostStep{{State: "PrimaryProcessorInitializationStarted",
			For: 2 * time.Second}, {State: "MemoryInitializationStarted", For: 2 * time.Second}},
			ShutdownTime: new(3 * time.Second), PowerTime: new(4 * time.Second)}}
		d, err := generate.Derive(generate.Inputs{Platform: hosted(stated, 7*time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(d)
		for name, want := range map[string]profile.Sourced{
			"host POST sequence": {Name: "host POST sequence", From: profile.Manual,
				Value: "PrimaryProcessorInitializationStarted, MemoryInitializationStarted, boot complete, 2s each"},
			"host OS response": {Name: "host OS response", From: profile.Manual, Value: "honours after 3s"},
			"host power delay": {Name: "host power delay", From: profile.Manual, Value: "4s"},
			"controller boot":  {Name: "controller boot", From: profile.Manual, Value: "7s"},
		} {
			if got := rows[name]; got != want {
				t.Errorf("%s = %+v, want %+v", name, got, want)
			}
		}
		if h := d.Hosts["host"]; h.Shutdown != 3*time.Second || len(h.Post) != 3 || h.Post[0].For != 2*time.Second {
			t.Errorf("the host = %+v, want the stated POST and shutdown", h)
		}
		if dl := d.Delays["host"]; dl.On != 4*time.Second || dl.Off != 4*time.Second {
			t.Errorf("the host's delays = %+v, want 4s each way", d.Delays["host"])
		}
	})
	t.Run("what it does not state is a provisional row at the default", func(t *testing.T) {
		d, err := generate.Derive(generate.Inputs{Platform: hosted(nil, 0)})
		if err != nil {
			t.Fatal(err)
		}
		rows := rowsOf(d)
		for name, want := range map[string]string{
			"host POST sequence": "PrimaryProcessorInitializationStarted, MemoryInitializationStarted, boot complete, 1s each",
			"host OS response":   "honours after 1s", "host power delay": "2s", "controller boot": "30s",
		} {
			if got := rows[name]; got.Value != want || got.From != profile.Provisional {
				t.Errorf("%s = %+v, want %q provisional", name, got, want)
			}
		}
		if dl := d.Delays["host"]; dl.On != 2*time.Second || dl.Off != 2*time.Second {
			t.Errorf("the host's delays = %+v, want 2s each way", d.Delays["host"])
		}
	})
}

// The host-off readings are listed for the signals the host's power gates, and not when none is; a report phase is
// listed only where the capture holds a report entry.
func TestDeriveRows(t *testing.T) {
	power := statekey.Region("host", statekey.PowerRegion)
	pl := hosted(nil, 0)
	pl.Hardware.Signals = map[string]platform.Signal{"cpu1.temp0": {From: "on(" + power.String() + ", 40, 0)"},
		"fan1": {From: "1"}}
	d, err := generate.Derive(generate.Inputs{Platform: pl})
	if err != nil {
		t.Fatal(err)
	}
	got := rowsOf(d)["host-off readings"]
	text, _ := got.Value.(string)
	if !strings.Contains(text, "cpu1.temp0") || strings.Contains(text, "fan1") ||
		got.From != profile.Provisional {
		t.Errorf("host-off readings = %+v, want the gated signal alone, provisional", got)
	}
	pl.Hardware.Signals = map[string]platform.Signal{"fan1": {From: "1"}}
	d, err = generate.Derive(generate.Inputs{Platform: pl})
	if err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(d)
	for _, name := range []string{"host-off readings", "report phase"} {
		if got, ok := rows[name]; ok {
			t.Errorf("with nothing to list the node lists %s as %+v", name, got)
		}
	}
}

// A host whose no-boot state is a word the controller shows for another of the machine's is refused.
func TestDeriveNoBoot(t *testing.T) {
	for state, ok := range map[string]bool{"SetupEntered": true, "None": false} {
		_, err := generate.Derive(generate.Inputs{Platform: hosted(map[string]platform.Host{"host": {NoBoot: state}}, 0)})
		if (err == nil) != ok {
			t.Errorf("a no-boot state %s: %v, want taken %v", state, err, ok)
		}
	}
}

// So is a host that an image installs in such a state, or in one of the POST that it has where the platform states none.
func TestDeriveInstall(t *testing.T) {
	for state, ok := range map[string]bool{"Installing": true, "None": false, "SystemHardwareInitializationComplete": false} {
		_, err := generate.Derive(generate.Inputs{Platform: hosted(map[string]platform.Host{"host": {
			Install: &platform.HostInstall{Part: "disk", State: state, For: time.Minute}}}, 0)})
		if (err == nil) != ok || err != nil && !errors.Is(err, generate.ErrHost) {
			t.Errorf("an install that shows %s: %v, want taken %v", state, err, ok)
		}
	}
}

// A stated row refused is named by the set that states it and its index there, never by its text; rows over a bound
// only together name none.
func TestDeriveStatedAt(t *testing.T) {
	rs := resources(details, nil)
	set := func(id string, rows ...platform.StatedRow) *platform.Set {
		return &platform.Set{ID: id, ControllerSet: platform.ControllerSet{Stated: rows}}
	}
	pl := hosted(nil, 0)
	pl.Sets = map[string]*platform.Set{
		"acc": set("acc/L1", stated(gpuTemp+"#/Reading", "q:gpu1.temp0"), stated(gpu2Temp+"#/Reading", "q:gpu2.temp0")),
		"bmc": set("bmc/L2", stated(thermal+"#/Temperatures/0/ReadingCelsius", "q:cpu1.temp0"),
			stated(thermal+"#/Temperatures/0/Missing", "q:zq9canary")),
	}
	_, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
	at, ok := errors.AsType[*quantity.StatedError](err)
	if !ok || at.Set != "bmc/L2" || at.Row != 1 || !errors.Is(err, quantity.ErrUnplaced) ||
		strings.Contains(err.Error(), "zq9canary") || strings.Contains(err.Error(), "Missing") {
		t.Errorf("Derive = %v, want row 1 of bmc/L2 matching no captured place, quoting none of it", err)
	}
	pl.Sets["bmc"].Stated = pl.Sets["bmc"].Stated[:1]
	if _, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl}); err != nil {
		t.Errorf("Derive without the row = %v, want it taken", err)
	}
	pl.Sets["bmc"].Stated = slices.Repeat(pl.Sets["bmc"].Stated, 1<<15)
	_, err = generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
	if _, named := errors.AsType[*quantity.StatedError](err); named || !errors.Is(err, binding.ErrTooLarge) {
		t.Errorf("Derive of rows over the bound together = %v, want them over it, naming no row", err)
	}
}

// A quantity no row names is refused, where a row elsewhere gives its key another value, by that row: not by the first, which
// has no part in it, nor by one that no set states.
func TestDeriveStatedElsewhere(t *testing.T) {
	const first, last = c1 + "/Sensors/A", c1 + "/Sensors/Z"
	rs := resources(map[string]string{first: sensor("A", "Temperature", "Cel", "30", 0),
		last:       sensor("Z", "Temperature", "Cel", "40", 0),
		"/r/other": `{"AssetTag":"x"}`}, nil)
	pl := hosted(nil, 0)
	pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{Stated: []platform.StatedRow{
		stated("/r/other#/AssetTag", "host.setting.tag"), stated(first+"#/Reading", "q:"+last+"#/Reading")}}}}
	_, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
	if at, ok := errors.AsType[*quantity.StatedError](err); !ok || at.Set != "bmc/L1" || at.Row != 1 ||
		!errors.Is(err, quantity.ErrQuantity) {
		t.Errorf("Derive = %v, want row 1 of bmc/L1, which gives the last sensor's quantity the first's value", err)
	}

	const system = "/redfish/v1/Systems/1"
	rs = resources(map[string]string{system: `{"PowerState":"On","BootProgress":{"LastState":"OSBootStarted"}}`,
		"/redfish/v1/A": `{"State":"OSRunning"}`}, nil)
	pl.Sets["bmc"].Stated = []platform.StatedRow{stated(system+"#/PowerState", "host.power"),
		stated("/redfish/v1/A#/State", statekey.Region("host", statekey.BootProgress).String())}
	_, err = generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
	if !errors.Is(err, quantity.ErrQuantity) || strings.Contains(err.Error(), "stated row") {
		t.Errorf("Derive = %v, want the derived row refused, naming no stated one", err)
	}
}

// A reading that joins none of the sensors that give its number is listed, unless a stated row binds it.
func TestDeriveClash(t *testing.T) {
	const thermal, name = c1 + "/Thermal", "readings of a number several sensors give"
	rs := resources(map[string]string{c1 + "/Sensors/A": sensor("A", "Rotational", "RPM", "6100", 31),
		c1 + "/Sensors/Z": sensor("Z", "Rotational", "RPM", "900", 31),
		thermal: `{"@odata.type":"#Thermal.v1_6_2.Thermal","Fans":[{"SensorNumber":31,"Reading":6100},` +
			`{"SensorNumber":31,"Reading":7},{"SensorNumber":31,"Reading":8}]}`}, nil)
	pl := hosted(nil, 0)
	rows := func(at ...platform.StatedRow) map[string]profile.Sourced {
		pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{Stated: at}}}
		d, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl, Aliases: nums})
		if err != nil {
			t.Fatal(err)
		}
		return rowsOf(d)
	}
	one, two := thermal+"#/Fans/1/Reading", thermal+"#/Fans/2/Reading"
	if got := rows()[name]; got.From != profile.Provisional || !reflect.DeepEqual(got.Value, []string{one, two}) {
		t.Errorf("the row is %+v, want the two fans no sensor is told for, provisional", got)
	}
	if got := rows(stated(one, "q:fan1"))[name]; !reflect.DeepEqual(got.Value, []string{two}) {
		t.Errorf("with one stated the row is %+v, want the other alone", got)
	}
	if got, ok := rows(stated(one, "q:fan1"), stated(two, "q:fan2"))[name]; ok {
		t.Errorf("with both stated the row is %+v, want none", got)
	}
}

// The rows a bundle has room for are the bound on stated rows less those it states, and less the boot progress rows a
// system's power row may derive: one more row passes the bound, as Derive reads it, and one fewer does not.
func TestRowsLeft(t *testing.T) {
	const system = "/redfish/v1/Systems/1"
	power := stated(system+"#/PowerState", "host.power")
	if left := quantity.RowsLeft(nil); left != 1<<15 {
		t.Fatalf("RowsLeft of none = %d, want the bound, 32768", left)
	}
	bodies := map[string]string{system: `{"PowerState":"On","BootProgress":{"LastState":"OSRunning",` +
		`"LastStateTime":"2026-01-01T00:00:00Z"}}`}
	left := quantity.RowsLeft([]platform.StatedRow{power})
	rows := []platform.StatedRow{power}
	for i := range left + 1 {
		at := fmt.Sprintf("/redfish/v1/Chassis/1/Sensors/S%05d", i)
		bodies[at] = sensor(fmt.Sprintf("S%05d", i), "Temperature", "Cel", "30", 0)
		rows = append(rows, stated(at+"#/Reading", fmt.Sprintf("q:s%d.temp", i)))
	}
	pl := hosted(nil, 0)
	rs := resources(bodies, nil)
	for n, over := range map[int]bool{left: false, left + 1: true} {
		pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{Stated: rows[:1+n]}}}
		_, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
		if errors.Is(err, binding.ErrTooLarge) != over {
			t.Errorf("%d rows beside the power row, of %d left: %v, want over the bound %v", n, left, err, over)
		}
	}
	if left != 1<<15-3 {
		t.Errorf("RowsLeft of a system's power row = %d, want the bound less it and the two rows it may derive", left)
	}
}

// A system captured, and its power row written, with a closing slash derives its boot progress rows as any other does.
func TestDeriveProgressOfASlashedSystem(t *testing.T) {
	const system = "/redfish/v1/Systems/1/"
	power := stated(system+"#/PowerState", "host.power")
	pl := hosted(nil, 0)
	pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{
		Stated: []platform.StatedRow{power}}}}
	d, err := generate.Derive(generate.Inputs{Platform: pl, Resources: resources(map[string]string{system: `{"PowerState":"On",` +
		`"BootProgress":{"LastState":"OSRunning","LastStateTime":"2026-01-01T00:00:00Z"}}`}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if d.Systems[system] == "" || d.Systems[strings.TrimSuffix(system, "/")] != d.Systems[system] {
		t.Errorf("systems %v, want %s under either slash form", d.Systems, system)
	}
	var places []string
	for _, r := range d.Binding.Rows {
		places = append(places, r.Path+"#"+r.Pointer)
	}
	for _, want := range []string{"#/BootProgress/LastState", "#/BootProgress/LastStateTime"} {
		if !slices.Contains(places, system+want) {
			t.Errorf("places %q, want %s%s among them", places, system, want)
		}
	}
	if left := quantity.RowsLeft([]platform.StatedRow{power}); left != 1<<15-3 {
		t.Errorf("RowsLeft = %d, want the bound less the row and the two it may derive", left)
	}
}

// A node of an identity of its own starts as the bodies it serves say, wherever the capture's texts that the machine holds
// stand, and leaves what the nodes share as it was.
func TestDerivedWith(t *testing.T) {
	const (
		asset   = "/redfish/v1/Chassis/Own"
		reports = "/redfish/v1/TelemetryService/MetricReports/Own"
	)
	board := func(serial, tag string) string {
		return fmt.Sprintf(`{"@odata.type":"#Chassis.v1_22_0.Chassis","SerialNumber":%q,"AssetTag":%q,"Tag":"T1"}`, serial, tag)
	}
	served := func(serial, tag, version string) []quantity.Resource {
		rs := inventoryResources(relayID)
		i := slices.IndexFunc(rs, func(r quantity.Resource) bool { return r.Path == inventory+"/GPU1" })
		rs[i].Body = []byte(entryBody("GPU1", version, cpus+"GPU_1"))
		return append(rs, quantity.Resource{Path: asset, Body: []byte(board(serial, tag)), Controller: "bmc"},
			quantity.Resource{Path: reports, Controller: "bmc", Body: []byte(`{"@odata.type":"#MetricReport.v1_5_2.` +
				`MetricReport","MetricValues":[` + entry(asset+"#/SerialNumber", serial, stampA) + `]}`)})
	}
	platformOf := func(rows ...platform.StatedRow) *platform.Platform {
		pl := hosted(nil, 0)
		hw := inventoryParts()
		pl.Hardware.Components, pl.Hardware.Wiring = hw.Components, hw.Wiring
		pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc/L1", ControllerSet: platform.ControllerSet{
			Stated: append(slices.Clone(gpuParts), rows...)}}}
		return pl
	}
	derive := func(t *testing.T, rs []quantity.Resource, pl *platform.Platform) generate.Derived {
		t.Helper()
		d, err := generate.Derive(generate.Inputs{Resources: rs, Platform: pl})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	changed := func(from, to []quantity.Resource) []quantity.Resource {
		return slices.DeleteFunc(slices.Clone(to), func(r quantity.Resource) bool {
			return slices.ContainsFunc(from, func(x quantity.Resource) bool {
				return x.Path == r.Path && string(x.Body) == string(r.Body)
			})
		})
	}
	captured, own := served("CAP00001", "T1", "9.1"), served("OWN00002", "T2", "10.4")
	t.Run("as its own bodies derive", func(t *testing.T) {
		pl := platformOf(stated(asset+"#/AssetTag", "host.setting.tag"))
		shared, want := derive(t, captured, pl), derive(t, own, pl)
		if maps.Equal(shared.Values, want.Values) || slices.Equal(shared.Binding.Entries(), want.Binding.Entries()) {
			t.Fatal("the two captures start alike, so the case shows nothing")
		}
		values, state, entries := maps.Clone(shared.Values), maps.Clone(shared.Binding.State), shared.Binding.Entries()
		got, err := shared.With(changed(captured, own))
		if err != nil || !maps.Equal(got.Values, want.Values) || !maps.Equal(got.Binding.State, want.Binding.State) ||
			!slices.Equal(got.Binding.Entries(), want.Binding.Entries()) {
			t.Errorf("With = %v, %v and entries %+v; want %v and %+v", got.Values, err, got.Binding.Entries(), want.Values,
				want.Binding.Entries())
		}
		if !maps.Equal(values, shared.Values) || !maps.Equal(state, shared.Binding.State) ||
			!slices.Equal(entries, shared.Binding.Entries()) {
			t.Error("With changed what it was called on")
		}
	})
	t.Run("two places of one key that no longer agree are refused, by the stated row", func(t *testing.T) {
		shared := derive(t, captured, platformOf(stated(asset+"#/AssetTag", "host.setting.tag"),
			stated(asset+"#/Tag", "host.setting.tag")))
		_, err := shared.With(changed(captured, own))
		at, ok := errors.AsType[*quantity.StatedError](err)
		if !ok || at.Set != "bmc/L1" || !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("With = %v, want the set's row refused for a second value", err)
		}
	})
}

// A machine starts at the numbers that its capture shows of its limits, in the capture's text, and one that they contradict is
// refused with the row at fault.
func TestDeriveLimits(t *testing.T) {
	const sensor, critical = "/redfish/v1/Chassis/1/Sensors/GPU1", statekey.Key("q:gpu1.temp0.upper-critical")
	derive := func(body, limit string) (generate.Derived, error) {
		number := platform.LimitNumber{Text: limit}
		pl := hosted(nil, 0)
		pl.Hardware.Components = map[string]platform.Component{"gpu1": {Kind: "gpu"}}
		pl.Hardware.Signals = map[string]platform.Signal{"gpu1.temp0": {From: "60.5"}}
		pl.Hardware.Limits = map[string]platform.LimitRule{"hot": {Of: "gpu{i}.temp0", UpperCritical: number}}
		pl.Hardware.Alarms = map[string]platform.Alarm{"hot-part": {
			When:   platform.AlarmCause{Past: "gpu{i}.temp0.upper-critical"},
			Health: &platform.AlarmHealth{Of: "gpu{i}", Is: statekey.HealthCritical}}}
		pl.Sets = map[string]*platform.Set{"bmc": {ID: "bmc", Stated: []platform.StatedRow{
			stated(sensor+"#/Reading", "q:gpu1.temp0"), stated(sensor+"#/Status/Health", "gpu1.health"),
			stated(sensor+"#/Thresholds/UpperCritical/Reading", critical.String())}}}
		return generate.Derive(generate.Inputs{Platform: pl, Resources: resources(map[string]string{sensor: body}, nil),
			Aliases: nums})
	}
	body := func(reading, number string) string {
		return fmt.Sprintf(`{"Reading":%s,"Status":{"Health":"OK"},"Thresholds":{"UpperCritical":{"Reading":%s}}}`,
			reading, number)
	}
	for _, limit := range []string{"90", platform.Captured} {
		d, err := derive(body("60.5", "90.0"), limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Values[critical].Text; got != "90.0" {
			t.Errorf("a limit of %s that the capture shows as 90.0 starts at %q", limit, got)
		}
	}
	// Hot too, as what the healths show is no reason to pass over a number.
	for _, reading := range []string{"60.5", "95"} {
		_, err := derive(body(reading, "80"), "90")
		at, ok := errors.AsType[*quantity.StatedError](err)
		if !ok || !errors.Is(err, quantity.ErrLimitNumber) || at.Set != "bmc" {
			t.Errorf("another number at %s: %v, want %v at a row of the set", reading, err, quantity.ErrLimitNumber)
		}
	}
}
