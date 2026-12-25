// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// q is the key of the quantity whose authoritative place is place.
func q(place string) string { return statekey.Quantity(place).String() }

// counterOf is the first bound counter of the machine from a relayed controller, as its place and the key of its
// quantity; a machine with none fails the test.
func counterOf(t *testing.T, r *rig) (path, pointer, source string) {
	t.Helper()
	for _, row := range r.b.Rows {
		if row.Kind == quantity.Counter && row.Surface == 0 && r.owner(row.Path) == relayIn(r.p) {
			return row.Path, row.Pointer, string(row.Source)
		}
	}
	t.Fatal("the binding shows no counter to write")
	return "", "", ""
}

// inletOf is the quantity the platform's machine holds a machine's first sensor at, from the binding of its reading.
func inletOf(t *testing.T, r *rig, m *machines.M) (signal string) {
	t.Helper()
	place := m.Path("Sensor", 0) + "#/Reading"
	for _, row := range r.b.Rows {
		if row.Place() == place {
			return strings.TrimPrefix(string(row.Source), "q:")
		}
	}
	t.Fatalf("machine %s: no row binds %s", m.Name, place)
	return ""
}

// A bound integer, float and counter above 2^53, driven through new values, are written in the number form and
// the whitespace they were captured in.
func TestCapturedForm(t *testing.T) {
	t.Run("T-MODEL-004", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			r := scripted(t, craftedRecipe(t, capture))
			was := r.crawl(t)
			r.set(q(c1+"/Sensors/FanA#/Reading"), "4321", q(cpuTemp+"#/Reading"), "36.75",
				q(c1+"/Power#/Voltages/0/ReadingVolts"), "13.456", q(port+"#/RXBytes"), "9007199254741999")
			r.clk.Advance(time.Second)
			is := r.crawl(t)
			for _, c := range []struct{ path, pointer, want string }{
				{c1 + "/Sensors/FanA", "/Reading", "4321"},
				{c1 + "/Thermal", "/Fans/0/Reading", "4321"},
				{cpuTemp, "/Reading", "37"},
				{c1 + "/Thermal", "/Temperatures/0/ReadingCelsius", "37"},
				{c1 + "/Power", "/Voltages/0/ReadingVolts", "13.46"},
				{port, "/RXBytes", "9007199254741999"},
			} {
				if got := literal(t, is[c.path].Body, c.pointer); got != c.want {
					t.Errorf("%s#%s = %s, want %s", c.path, c.pointer, got, c.want)
				}
			}
			if got := literal(t, is[report].Body, "/MetricValues/3/MetricValue"); got != `"9007199254741999"` {
				t.Errorf("the report's counter %s, want the integer string", got)
			}
			// Every other byte of each body is as captured: the whitespace and every literal but those written.
			for path, a := range was {
				want, got := is[path].Body, a.Body
				ps, ok := moved(got, want)
				if !ok {
					t.Errorf("%s changed shape", path)
				}
				for _, p := range ps {
					if !strings.HasSuffix(p, "/Reading") && !strings.HasSuffix(p, "ReadingCelsius") &&
						!strings.HasSuffix(p, "ReadingVolts") && p != "/RXBytes" && !strings.HasPrefix(p, "/MetricValues/") &&
						p != "/@odata.etag" && !strings.HasPrefix(p, "/TemperatureReadingsCelsius/") {
						t.Errorf("%s#%s moved", path, p)
					}
				}
				if len(ps) > 0 && len(want)-len(got) != lengthMoved(got, want, ps) {
					t.Errorf("%s: bytes beyond the moved literals changed", path)
				}
			}
		})
	})
}

// A bound property on a relayed resource is written in the relay's form, under the relay's head and Date and the
// relayed controller's own fresh ETag, forwarded.
func TestRelayedForm(t *testing.T) {
	t.Run("T-MODEL-005", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			r := scripted(t, craftedRecipe(t, capture))
			was := r.get(t, gpuTemp)
			for _, v := range []struct{ value, want string }{{"33.75", "33.75"}, {"34.0", "34"}} {
				r.set(q(gpuTemp+"#/Reading"), v.value)
				got := r.get(t, gpuTemp)
				if lit := literal(t, got.Body, "/Reading"); lit != v.want {
					t.Errorf("%s: Reading %s, want the relay's shortest %s", v.value, lit, v.want)
				}
				want := bytes.Replace(was.Body, []byte(`"Reading":38.375`), []byte(`"Reading":`+v.want), 1)
				if !bytes.Equal(got.Body, want) {
					t.Errorf("%s: %s,\nwant %s", v.value, got.Body, want)
				}
				own := r.relayCtl.Do(t.Context(), &controller.Request{Method: "GET", Path: gpuTemp})
				tag := tagOf(got.Header)
				fresh := regexp.MustCompile(`^"[0-9A-F]{10}"$`).MatchString(tag)
				if !fresh || tag == tagOf(was.Header) || tag != tagOf(own.Header) {
					t.Errorf("%s: tag %s (captured %s, the relayed controller's %s), want its fresh tag forwarded", v.value, tag,
						tagOf(was.Header), tagOf(own.Header))
				}
				wantDate := r.clk.Now().Add(-r.p.Relays[string(relayIn(r.p))].Skew.V).UTC().Format(http.TimeFormat)
				if d := header(got.Header, "Date"); d != wantDate {
					t.Errorf("%s: Date %s, want the relay's %s", v.value, d, wantDate)
				}
				if !slices.Equal(names(got.Header), names(was.Header)) {
					t.Errorf("%s: head %v, want the captured relay head %v", v.value, names(got.Header), names(was.Header))
				}
			}
		})
		// The relayed controller's counter, written, carries its ETag as the machine file forms it, and the skew it says.
		machines.Each(t, []string{"relay", "ports", "host-off"}, func(t *testing.T, m *machines.M) {
			sp := machineRecipe(t, m)
			sp.pl = nil
			r := scripted(t, sp)
			path, _, source := counterOf(t, r)
			if len(m.Machine.HostOff.Dark) == 0 || m.Machine.Styles[m.Machine.HostOff.Dark[0]].Skew == nil {
				t.Fatalf("machine %s declares no relayed controller or no skew", m.Name)
			}
			tags := m.Machine.Styles[m.Machine.HostOff.Dark[0]].ETag
			if tags == nil {
				t.Fatalf("machine %s gives its relayed controller no ETag form", m.Name)
			}
			digits := map[bool]string{false: "0-9a-f", true: "0-9A-F"}[tags.Upper]
			form := regexp.MustCompile(fmt.Sprintf(`^"[%s]{%d}"$`, digits, tags.Digits))
			was := r.get(t, path)
			r.set(source, "9007199254749999")
			got := r.get(t, path)
			own := r.relayCtl.Do(t.Context(), &controller.Request{Method: "GET", Path: path})
			if tag := tagOf(got.Header); !form.MatchString(tag) || tag == tagOf(was.Header) || tag != tagOf(own.Header) {
				t.Errorf("tag %s (captured %s, the relayed controller's %s), want its fresh tag as the machine forms it",
					tag, tagOf(was.Header), tagOf(own.Header))
			}
			skew := m.Skew(t, m.Machine.HostOff.Dark[0], m.RelayID(t))
			if d, want := header(got.Header, "Date"), r.clk.Now().Add(-skew).UTC().Format(http.TimeFormat); d != want {
				t.Errorf("Date %s, want the skew the machine declares or its family's provisional one: %s", d, want)
			}
			if !slices.Equal(names(got.Header), names(was.Header)) {
				t.Errorf("head %v, want the captured relay head %v", names(got.Header), names(was.Header))
			}
		})
	})
}

// One temperature set in the machine shows the same value, in each place's form, wherever it is shown, an expand
// included; the report entry shows it as of its Timestamp.
func TestOneFact(t *testing.T) {
	t.Run("T-MODEL-006", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			bodies := maps.Clone(capture)
			bodies[gpu+"/Sensors"] = `{"@odata.type":"#SensorCollection.SensorCollection","Members@odata.count":1,"Members":[` +
				`{"@odata.id":"` + gpuTemp + `"}]}`
			r := scripted(t, craftedRecipe(t, bodies))
			r.hold(t, gpuTemp+"#/Reading", "36.25")
			r.clk.Advance(1500 * time.Millisecond)
			at := r.clk.Now().Truncate(time.Second)
			r.hold(t, gpuTemp+"#/Reading", "37.75") // after the refresh: the report holds the value at its Timestamp
			for _, c := range []struct{ target, pointer, want string }{
				{gpuTemp, "/Reading", "37.75"},
				{gpu + "/ThermalSubsystem/ThermalMetrics", "/TemperatureReadingsCelsius/0/Reading", `"37.750000"`},
				{gpu + "/Sensors?$expand=.", "/Members/0/Reading", "37.75"},
			} {
				if got := literal(t, r.get(t, c.target).Body, c.pointer); got != c.want {
					t.Errorf("%s#%s = %s, want %s", c.target, c.pointer, got, c.want)
				}
			}
			rep := r.get(t, report).Body
			value := literal(t, rep, "/MetricValues/0/MetricValue")
			stamp := literal(t, rep, "/MetricValues/0/Timestamp")
			if wantStamp := `"` + at.Format("2006-01-02T15:04:05.000-07:00") + `"`; value != `"36.250000"` || stamp != wantStamp {
				t.Errorf("report entry %s at %s, want \"36.250000\" at %s: the value at its Timestamp", value, stamp, wantStamp)
			}
		})
		// The platform's machine takes the held signal as the operator sets it, and shows it where its sensor is listed.
		machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
			r := compose(t, machineRecipe(t, m), false, 1)
			sensor := m.Path("Sensor", 0)
			r.hold(t, inletOf(t, r, m), "26.5")
			r.clk.Advance(time.Second)
			if got := literal(t, r.get(t, sensor).Body, "/Reading"); got != "26.5" {
				t.Errorf("%s#/Reading = %s, want the 26.5 held", sensor, got)
			}
			expanded := r.get(t, path.Dir(sensor)+"?$expand=.").Body
			var coll struct {
				Members []struct {
					ID string `json:"@odata.id"`
				}
			}
			if err := json.Unmarshal(expanded, &coll); err != nil {
				t.Fatalf("the expand: %v", err)
			}
			i := slices.IndexFunc(coll.Members, func(x struct {
				ID string `json:"@odata.id"`
			}) bool {
				return x.ID == sensor
			})
			if i < 0 {
				t.Fatalf("the expand lists no %s", sensor)
			}
			if got := literal(t, expanded, fmt.Sprintf("/Members/%d/Reading", i)); got != "26.5" {
				t.Errorf("the expand shows %s, want the 26.5 held", got)
			}
		})
	})
}

// A change of one quantity of each bound class moves exactly the places that show it, and nothing else.
func TestDelta(t *testing.T) {
	t.Run("T-MODEL-010", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			thermal := c1 + "/Thermal"
			for _, c := range []struct {
				name string
				set  []string
				want map[string][]string
			}{
				{"temperature", []string{q(gpuTemp + "#/Reading"), "36.5"}, map[string][]string{gpuTemp: {"/Reading"},
					gpu + "/ThermalSubsystem/ThermalMetrics": {"/TemperatureReadingsCelsius/0/Reading"}}},
				{"fan", []string{q(c1 + "/Sensors/FanA#/Reading"), "4321"}, map[string][]string{
					c1 + "/Sensors/FanA": {"/Reading"}, thermal: {"/Fans/0/Reading"}}},
				{"power", []string{q(power + "#/Reading"), "333.5"}, map[string][]string{power: {"/Reading"},
					gpu + "/EnvironmentMetrics": {"/PowerWatts/Reading"}}},
			} {
				r := scripted(t, craftedRecipe(t, capture))
				was := r.crawl(t)
				r.set(c.set...)
				got := changes(was, r.crawl(t))
				for path, ps := range c.want {
					if !slices.Equal(got[path], ps) {
						t.Errorf("%s: %s moved %v, want %v", c.name, path, got[path], ps)
					}
				}
				for path, ps := range got {
					if _, ok := c.want[path]; !ok {
						t.Errorf("%s: %s moved %v, want nothing", c.name, path, ps)
					}
				}
			}
		})
		// A held reading moves the sensor that shows it, and the legacy entries that give its number, alone: the other resources
		// of the machine stay as they were.
		machines.Each(t, []string{machines.Platform, "sensors"}, func(t *testing.T, m *machines.M) {
			r := compose(t, machineRecipe(t, m), false, 1)
			sensor := m.Path("Sensor", 0)
			was := r.crawl(t)
			r.hold(t, inletOf(t, r, m), "26.5")
			got := changes(was, r.crawl(t))
			if !slices.Equal(got[sensor], []string{"/Reading"}) {
				t.Errorf("%s moved %v, want its /Reading", sensor, got[sensor])
			}
			joined := m.LegacyEntries(t, sensor)
			for path, ps := range got {
				if path == sensor {
					continue
				}
				entry, ok := joined[path]
				outside := func(p string) bool { return !strings.HasPrefix(p, entry+"/") }
				if !ok || len(ps) == 0 || slices.ContainsFunc(ps, outside) {
					t.Errorf("%s moved %v, want only the entry the sensor's number joins: %q", path, ps, entry)
				}
			}
			for path, entry := range joined {
				if _, moved := got[path]; !moved {
					t.Errorf("%s holds the sensor's number at %s and did not move", path, entry)
				}
			}
		})
	})
}

// A component's new serial shows in every place the old one did, in its captured format, and nothing else moves.
func TestReplaced(t *testing.T) {
	t.Run("T-MODEL-011", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			r := scripted(t, craftedRecipe(t, stateCapture))
			was := r.crawl(t)
			r.set(q(gpuChass+"#/SerialNumber"), "SYNTH-ACC-1003")
			got := changes(was, r.crawl(t))
			want := map[string][]string{proc1: {"/SerialNumber"}, gpuChass: {"/SerialNumber"}}
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("moved %v, want %v", got, want)
			}
			for path := range want {
				if lit := literal(t, r.get(t, path).Body, "/SerialNumber"); lit != `"SYNTH-ACC-1003"` {
					t.Errorf("%s serial %s", path, lit)
				}
			}
		})
		// The platform's machine replaces its accelerator: the new serial shows in each place the machine file has the old one,
		// as the platform's own stated rows bind it, and nowhere else moves.
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			sp := machineRecipe(t, m)
			component, bound := machines.Replaceable(t, sp.pl)
			at, _, _ := strings.Cut(bound, "#")
			old := m.Declared(t, at, "/SerialNumber")
			var places []string
			for _, r := range m.Expanded(t).Resources {
				if old != "" && m.Declared(t, r.Path, "/SerialNumber") == old {
					places = append(places, r.Path)
				}
			}
			if len(places) == 0 {
				t.Fatalf("the machine declares no serial %s", old)
			}
			r := compose(t, sp, false, 1)
			was := r.crawl(t)
			r.do(t, machine.Replace{Component: component, Serial: "SYNTH-ACC-2001"})
			want := map[string][]string{}
			for _, place := range places {
				want[place] = []string{"/SerialNumber"}
			}
			if got := changes(was, r.crawl(t)); !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("moved %v, want %v", got, want)
			}
			for _, place := range places {
				if lit := literal(t, r.get(t, place).Body, "/SerialNumber"); lit != `"SYNTH-ACC-2001"` {
					t.Errorf("%s serial %s", place, lit)
				}
			}
		})
	})
}

// With the host off, what the machine file edits takes its host-off value, and the relayed resources answer in the
// not-ready form.
func TestHostOff(t *testing.T) {
	t.Run("T-MODEL-024", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay", "host-off"}, func(t *testing.T, m *machines.M) {
			r := compose(t, machineRecipe(t, m), false, 1)
			r.off(t)
			off := m.Machine.HostOff
			x := m.Expanded(t)
			if len(x.Edits) == 0 {
				t.Fatal("the machine declares no host-off edit")
			}
			for _, e := range x.Edits {
				want := fmt.Sprint(e.Value)
				if _, isText := e.Value.(string); isText {
					want = strconv.Quote(want)
				}
				if e.Value == nil {
					want = "null"
				}
				if got := literal(t, r.get(t, e.Path).Body, e.Pointer); got != want {
					t.Errorf("%s#%s = %s, the machine declares %s with the host off", e.Path, e.Pointer, got, want)
				}
			}
			if a := r.get(t, m.Relayed(0)); a.Status != off.Status || string(a.Body) != r.notReady() {
				t.Errorf("a relayed resource: %d %s, want %d in the not-ready form", a.Status, a.Body, off.Status)
			}
			if a := r.get(t, m.System()); a.Status != http.StatusOK {
				t.Errorf("the BMC's own system: %d, want it answering", a.Status)
			}
		})
	})
}

// With the host off, a BMC collection keeps listing its relayed members, a relayed member answers its error in the
// not-ready form on the BMC's head, and an expand inlines it so; after boot complete the relayed body.
func TestShutRelay(t *testing.T) {
	t.Run("T-MODEL-230", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay", "host-off"}, func(t *testing.T, m *machines.M) {
			r := compose(t, machineRecipe(t, m), false, 1)
			member := m.Relayed(0)
			coll := path.Dir(member)
			listed := r.get(t, coll)
			open := r.get(t, member)
			if open.Status != 200 || !strings.Contains(string(listed.Body), member) {
				t.Fatalf("the relayed member with the host on: %d, listed %v", open.Status,
					strings.Contains(string(listed.Body), member))
			}
			status := m.Machine.HostOff.Status
			shut := func(why string) {
				t.Helper()
				if a := r.get(t, coll); !bytes.Equal(a.Body, listed.Body) {
					t.Errorf("%s: the collection %s, want it listed as captured", why, a.Body)
				}
				a := r.get(t, member)
				if a.Status != status || string(a.Body) != r.notReady() || !slices.Equal(names(a.Header), names(typedHead(r))) {
					t.Errorf("%s: %d %v %s, want %d in the not-ready form on the BMC's head", why, a.Status, a.Header, a.Body,
						status)
				}
				x := r.get(t, coll+"?$expand=.")
				if x.Status != 200 || !bytes.Contains(x.Body, []byte(r.notReady())) || bytes.Contains(x.Body, open.Body) {
					t.Errorf("%s: expand %d %s, want the relayed member inlined in the not-ready form", why, x.Status, x.Body)
				}
			}
			r.off(t)
			shut("host off")
			r.do(t, machine.Power{Computer: "host", Op: machine.On})
			shut("powering on")
			r.clk.Advance(time.Second)
			if r.region("host.boot-progress") == complete {
				t.Fatal("boot complete a second after power on")
			}
			shut("through POST")
			r.clk.Advance(2 * time.Second)
			if r.region("host.boot-progress") != complete {
				t.Fatalf("boot progress %s, want boot complete", r.region("host.boot-progress"))
			}
			if a := r.get(t, member); a.Status != 200 || !bytes.Equal(a.Body, open.Body) {
				t.Errorf("after boot complete: %d %s, want the relayed body", a.Status, a.Body)
			}
		})
	})
}

// The standby readings render with the signal graph's host-off values, which differ from its host-on values.
func TestStandby(t *testing.T) {
	t.Run("T-MODEL-231", func(t *testing.T) {
		// The graph's host-dependent signal is stated onto the machine's first sensor: its value is what the graph says
		// with the host off, and with it on, as the platform's own file words it.
		machines.Each(t, []string{machines.Platform, "sensors", "host-off"}, func(t *testing.T, m *machines.M) {
			sp := treed(t, machineRecipe(t, m))
			sensor := m.Path("Sensor", 0)
			var signal string
			var off, on float64
			for _, name := range slices.Sorted(maps.Keys(sp.pl.Hardware.Signals)) {
				sig := sp.pl.Hardware.Signals[name]
				if g := regexp.MustCompile(`^on\(host\.power, ([0-9.]+), ([0-9.]+)\)$`).FindStringSubmatch(sig.From); g != nil {
					signal = name
					on, _ = strconv.ParseFloat(g[1], 64)
					off, _ = strconv.ParseFloat(g[2], 64)
					break
				}
			}
			if signal == "" {
				t.Fatal("the platform's graph has no signal that follows the host's power")
			}
			for _, set := range sp.pl.Sets {
				set.Stated = slices.DeleteFunc(set.Stated, func(r platform.StatedRow) bool {
					return r.At == sensor+"#/Reading" || r.Source == "q:"+signal // a name stands at one place alone
				})
			}
			sp.stated = []platform.StatedRow{stated(sensor+"#/Reading", "q:"+signal)}
			r := compose(t, sp, false, 1)
			read := func() float64 {
				v, err := strconv.ParseFloat(literal(t, r.get(t, sensor).Body, "/Reading"), 64)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			r.off(t)
			if got := read(); got != off {
				t.Errorf("host off: %v, want the graph's host-off value %v", got, off)
			}
			r.do(t, machine.Power{Computer: "host", Op: machine.On})
			r.clk.Advance(3 * time.Second)
			if got := read(); got != on {
				t.Errorf("host on: %v, want the graph's host-on value %v", got, on)
			}
		})
	})
}

// The same seed and clock script give byte-identical answers, heads and bodies, over a session.
func TestDeterminism(t *testing.T) {
	t.Run("T-MODEL-041", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "sensors", "host-off"}, func(t *testing.T, m *machines.M) {
			targets := []string{m.Path("Sensor", 0), m.System(), m.Relayed(0), m.Path("PortMetrics", 0),
				m.Chassis() + "?$expand=.", path.Dir(m.System()) + "?$expand=."}
			session := func(seed uint64) []string {
				r := compose(t, machineRecipe(t, m), false, seed)
				var out []string
				step := func(d time.Duration) {
					r.clk.Advance(d)
					for _, target := range targets {
						a := r.get(t, target)
						out = append(out, fmt.Sprintf("%s %d %v %s", target, a.Status, a.Header, a.Body))
					}
				}
				for range 5 {
					step(time.Second)
				}
				r.do(t, machine.Power{Computer: "host", Op: machine.Off})
				step(1500 * time.Millisecond)
				r.do(t, machine.Power{Computer: "host", Op: machine.On})
				for range 4 {
					step(time.Second)
				}
				return out
			}
			a, b := session(9), session(9)
			if !slices.Equal(a, b) {
				for i := range min(len(a), len(b)) {
					if a[i] != b[i] {
						t.Fatalf("answer %d differs:\n%.400s\n%.400s", i, a[i], b[i])
					}
				}
				t.Fatalf("%d answers and %d", len(a), len(b))
			}
			if slices.Equal(a, session(10)) {
				t.Error("another seed answers the same: the session does not exercise the seed")
			}
		})
	})
}
