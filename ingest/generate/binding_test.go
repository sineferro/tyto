// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// crawled is when the synthetic captures were taken.
var crawled = time.Date(2025, 12, 1, 8, 0, 0, 0, time.UTC)

// inputs are s's resources as Generate reads them.
func inputs(s *importer.Store) []quantity.Resource {
	var out []quantity.Resource
	for _, r := range s.Resources() {
		out = append(out, quantity.Resource{Path: r.Path, Body: r.Body, Controller: string(cmp.Or(r.Controller, answerer.BMC))})
	}
	return out
}

// written is the controller binding of b through its adapter, each body tagged by its controller's rule in p.
func written(b generate.Binding, p profile.Profile) controller.Binding {
	at := b.Bounds(p)
	relayed := map[string]bool{}
	for _, r := range b.Rows {
		relayed[r.Path] = r.Controller == string(relayIn(p))
	}
	return controller.Binding{At: func(path string) []controller.BoundProperty { return at[path] },
		Apart: b.Bind(p, func(string) string { return "" }).Apart,
		ETag: func(path string) profile.ETag {
			if relayed[path] {
				return p.Relays[string(relayIn(p))].Bodies.ETag.V
			}
			return p.Bodies.ETag.V
		}}
}

// one is a capture of one answer.
type one struct {
	path string
	res  controller.Resource
}

func (o one) Captured(path string) (controller.Resource, bool) { return o.res, path == o.path }

func (one) Query(string, string) (controller.Resource, bool) { return controller.Resource{}, false }

func (one) Example(profile.Form) (controller.Resource, bool) { return controller.Resource{}, false }

func (one) Head() []wire.Header { return nil }

func answer(r importer.Resource) controller.Resource {
	res := controller.Resource{Status: r.Status, Body: r.Body}
	for _, h := range r.Headers {
		res.Header = append(res.Header, wire.Header{Name: h.Name, Value: h.Value})
	}
	return res
}

// render is the answer captured at path served through binding with the machine holding state.
func render(t testing.TB, path string, captured controller.Resource, binding controller.Binding,
	state map[statekey.Key]string) controller.Answer {
	t.Helper()
	vals := map[statekey.Key]machine.Value{}
	for k, v := range state {
		vals[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	clk := clock.NewDriven(crawled)
	s, err := controller.New(one{path, captured}, profile.Errors{}, machinetest.New(clk, vals), clk,
		controller.WithBinding(binding))
	if err != nil {
		t.Fatal(err)
	}
	return s.Do(context.Background(), &controller.Request{Method: "GET", Path: path})
}

// scalars are body's scalars by pointer, each its JSON kind and its literal.
func scalars(body []byte) (map[string]string, bool) {
	out := map[string]string{}
	err := jsondoc.VisitScalars(body, 1<<20, func(p []byte, kind byte, at jsondoc.Span) error {
		out[string(p)] = string(kind) + string(body[at.Start:at.End])
		return nil
	})
	return out, err == nil
}

// moved are the pointers whose literal differs between two bodies of the same shape, and whether they have it: the
// same scalars at the same pointers, each of the same JSON kind, true and false one kind.
func moved(was, is []byte) ([]string, bool) {
	a, okA := scalars(was)
	b, okB := scalars(is)
	if !okA || !okB || len(a) != len(b) {
		return nil, bytes.Equal(was, is)
	}
	var out []string
	for p, lit := range a {
		got, ok := b[p]
		if !ok {
			return nil, false
		}
		bools := strings.ContainsRune("tf", rune(got[0])) && strings.ContainsRune("tf", rune(lit[0]))
		if got[0] != lit[0] && !bools {
			return nil, false
		}
		if got != lit {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, true
}

func tagOf(h []wire.Header) string {
	for _, x := range h {
		if strings.EqualFold(x.Name, "ETag") {
			return x.Value
		}
	}
	return ""
}

// roundTrip renders every answer of answers through b with its extracted state and holds the round trip to every byte as
// captured: a place read at another instant than its quantity shows what it was captured at. It returns how many
// answers differ.
func roundTrip(t testing.TB, answers []one, b generate.Binding) int {
	t.Helper()
	cb := written(b, tierOne(0))
	differ := 0
	for _, a := range answers {
		got := render(t, a.path, a.res, cb, b.State)
		switch {
		case got.Status != a.res.Status:
			t.Errorf("%s answers %d, captured %d", a.path, got.Status, a.res.Status)
		case !bytes.Equal(got.Body, a.res.Body):
			differ++
			ps, ok := moved(a.res.Body, got.Body)
			t.Errorf("%s differs from its capture (%d places moved, same shape %v)", a.path, len(ps), ok)
		case tagOf(got.Header) != tagOf(a.res.Header):
			t.Errorf("%s: an unchanged body retagged", a.path)
		}
	}
	return differ
}

// answersOf are the answers a store holds, each as captured.
func answersOf(s *importer.Store) []one {
	var out []one
	for _, r := range s.Resources() {
		out = append(out, one{r.Path, answer(r)})
	}
	return out
}

// craftedAnswers are bodies as captured, by path.
func craftedAnswers(bodies map[string]string) []one {
	var out []one
	for _, p := range slices.Sorted(maps.Keys(bodies)) {
		out = append(out, one{p, controller.Resource{Status: 200, Body: []byte(bodies[p])}})
	}
	return out
}

// roundTripOf generates the binding of rs, requires rows on each of the surfaces, and holds the round trip over answers.
func roundTripOf(t *testing.T, rs []quantity.Resource, answers []one, surfaces ...profile.Surface) {
	t.Helper()
	b, err := generate.Generate(rs, nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	held := map[profile.Surface]bool{}
	for _, r := range b.Rows {
		held[r.Surface] = true
	}
	if len(b.State) == 0 || slices.ContainsFunc(surfaces, func(s profile.Surface) bool { return !held[s] }) {
		t.Fatalf("%d rows on surfaces %v, %d values: want state and rows on surfaces %v", len(b.Rows),
			slices.Collect(maps.Keys(held)), len(b.State), surfaces)
	}
	n := roundTrip(t, answers, b)
	t.Logf("%d answers, %d rows, %d differ at measured places", len(answers), len(b.Rows), n)
}

func TestRoundTrip(t *testing.T) {
	t.Run("T-MODEL-001", func(t *testing.T) {
		t.Run("a crafted capture", func(t *testing.T) {
			roundTripOf(t, resources(capture, nil), craftedAnswers(capture), sensorAt, legacyAt, reportAt)
		})
		machines.Each(t, []string{"sensors", "metric-report"}, func(t *testing.T, m *machines.M) {
			s, _ := capturedStore(t, m, fixtures.CrawlDir)
			roundTripOf(t, inputs(s), answersOf(s), sensorAt, reportAt)
		})
	})
	t.Run("T-MODEL-002", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			s, _ := capturedStore(t, m, fixtures.CaptureDirPasses)
			capturedRoundTrip(t, s)
		})
	})
	t.Run("T-MODEL-003", func(t *testing.T) {
		check := func(t *testing.T, rs []quantity.Resource, answers []one) map[string]int {
			b, err := generate.Generate(rs, nil, nums)
			if err != nil {
				t.Fatal(err)
			}
			kinds := map[statekey.Key]quantity.Kind{}
			for _, r := range b.Rows {
				k, _ := r.Source.Key()
				kinds[k] = r.Kind
			}
			changed := map[statekey.Key]string{}
			for k, v := range b.State {
				changed[k] = other(kinds[k], v)
			}
			cb := written(b, tierOne(0))
			unbound, movedAt, exempt := 0, 0, 0
			movedKinds := map[string]int{}
			for _, a := range answers {
				got := render(t, a.path, a.res, cb, changed)
				ps, ok := moved(a.res.Body, got.Body)
				if !ok {
					t.Errorf("%s changed shape", a.path)
					continue
				}
				rows := map[string]quantity.Row{}
				for _, row := range b.Rows {
					if row.Path == a.path {
						rows[row.Pointer] = row
					}
				}
				if len(rows) == 0 {
					unbound++
					if !bytes.Equal(got.Body, a.res.Body) || tagOf(got.Header) != tagOf(a.res.Header) {
						t.Errorf("%s, with no bound place, is not as captured", a.path)
					}
					continue
				}
				for _, p := range ps {
					if _, ok := rows[p]; !ok && p != "/@odata.etag" {
						t.Errorf("%s#%s, no bound place, moved", a.path, p)
					}
				}
				was, _ := scalars(a.res.Body)
				for p, row := range rows {
					// A place whose quantity holds no value has nothing to write, a member shows its state only by being
					// listed, and a bool's report entry spelt as no bool is (a count where the body has a flag) is left
					// as captured.
					rowKey, _ := row.Source.Key()
					_, valued := b.State[rowKey]
					spelt := row.Kind != quantity.Bool || slices.Contains([]string{"true", "false", `"0"`, `"1"`, `"true"`,
						`"false"`}, was[p][1:])
					if !valued || !spelt || row.Rule == quantity.MemberRule || row.Rule == quantity.WildcardRule {
						exempt++
						continue
					}
					if !slices.Contains(ps, p) {
						t.Errorf("%s#%s, bound to a value that changed, did not move", a.path, p)
						continue
					}
					movedAt++
					k := string(kinds[rowKey])
					if strings.ContainsAny(was[p], "eE") && (k == string(quantity.Gauge) || k == string(quantity.Counter)) {
						k = "exponent"
					}
					movedKinds[k]++
				}
			}
			if unbound == 0 || movedAt == 0 {
				t.Errorf("%d bodies with no bound place, %d bound places moved; want each", unbound, movedAt)
			}
			for _, k := range []string{string(quantity.Gauge), string(quantity.Counter)} {
				if movedKinds[k] == 0 {
					t.Errorf("no bound %s place moved; want one", k)
				}
			}
			t.Logf("%d bound places moved %v; %d with no value to write or listed members", movedAt, movedKinds, exempt)
			return movedKinds
		}
		t.Run("a crafted capture of every kind", func(t *testing.T) {
			bodies := maps.Clone(capture)
			maps.Copy(bodies, everyKind)
			moved := check(t, resources(bodies, nil), craftedAnswers(bodies))
			// Each kind that is no gauge or counter, and an exponent, moves too.
			for _, k := range []string{string(quantity.Bool), string(quantity.Enum), string(quantity.Duration), "exponent"} {
				if moved[k] == 0 {
					t.Errorf("no bound %s place moved; want one", k)
				}
			}
		})
		machines.Each(t, []string{"sensors", "metric-report"}, func(t *testing.T, m *machines.M) {
			s, _ := capturedStore(t, m, fixtures.CrawlDir)
			check(t, inputs(s), answersOf(s))
		})
	})
}

// everyKind are the bodies whose places are of the kinds the sensors and counters are not: a flag, a state, a duration
// and a number written with an exponent, each in a metrics resource and in the report that lists it.
var everyKind = func() map[string]string {
	metrics := gpu + "/Processors/ACC_1/ProcessorMetrics"
	return map[string]string{
		metrics: `{"Limit":null,"Link":"LinkUp","On":true,"Busy":"PT1S","Speed":1e3,"Bytes":"12"}`,
		report + "2": `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` +
			entry(metrics+"#/Link", "LinkUp", stampA) + "," + entry(metrics+"#/On", "true", stampA) + "," +
			entry(metrics+"#/Busy", "PT1S", stampA) + "," + entry(metrics+"#/Speed", "1000", stampA) + "]}",
	}
}()

// other is a value of kind other than v: a bool's opposite, a string with more text, a number with more digits.
func other(k quantity.Kind, v string) string {
	switch {
	case k == quantity.Bool && v == "true":
		return "false"
	case k == quantity.Bool:
		return "true"
	case k == quantity.Duration && v != "PT9S":
		return "PT9S"
	case k == quantity.Duration:
		return "PT8S"
	case platform.Decimal.MatchString(v):
		return "9" + strings.TrimPrefix(v, "-")
	}
	return v + "X"
}

func TestRows(t *testing.T) {
	var rs []quantity.Resource
	for p, body := range capture {
		c := "bmc"
		if strings.Contains(p, "RELAY_") {
			c = relayID
		}
		rs = append(rs, quantity.Resource{Path: p, Body: []byte(body), Controller: c})
	}
	b, err := generate.Generate(rs, nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("one row per place of every quantity, its rule, surface, source, controller, stamp, held value and kind, by place",
		func(t *testing.T) {
			want := map[string]quantity.Row{}
			for _, q := range quantity.Aliases(rs, nums).Quantities {
				for _, p := range q.Places {
					form := quantity.BySurface
					if p.Surface == 0 {
						form = binding.AsCaptured
					}
					c := "bmc"
					if strings.Contains(p.Path, "RELAY_") {
						c = relayID
					}
					want[p.Path+"#"+p.Pointer] = quantity.Row{Path: p.Path, Pointer: p.Pointer, Controller: c, Rule: p.Rule,
						Source: quantity.Source(statekey.Quantity(q.ID())), Surface: p.Surface, Form: form, At: p.At,
						Held: p.Held,
						Kind: q.Kind}
				}
			}
			if len(b.Rows) != len(want) || len(b.Overridden) != 0 {
				t.Errorf("%d rows, %d overridden; want %d, none", len(b.Rows), len(b.Overridden), len(want))
			}
			for i, r := range b.Rows {
				if w, ok := want[r.Place()]; !ok || r != w {
					t.Errorf("row %+v, want %+v", r, w)
				}
				if i > 0 && b.Rows[i-1].Place() >= r.Place() {
					t.Errorf("row %s after %s; want them by place", r.Place(), b.Rows[i-1].Place())
				}
			}
			rules := map[quantity.Placement]bool{}
			for _, r := range b.Rows {
				rules[r.Rule] = true
			}
			for _, r := range []quantity.Placement{bySensor, byNumber, bySource, byProperty, asTarget, unjoined} {
				if !rules[r] {
					t.Errorf("no row of rule %s", r)
				}
			}
		})
	t.Run("the state is each quantity's authoritative value, a number only where it is decimal", func(t *testing.T) {
		want := map[statekey.Key]string{}
		for _, q := range b.Table.Quantities {
			want[statekey.Quantity(q.ID())] = q.Value
		}
		if !maps.Equal(b.State, want) {
			t.Errorf("state %v,\nwant %v", b.State, want)
		}
	})
}

func TestState(t *testing.T) {
	metrics := gpu + "/Processors/ACC_1/ProcessorMetrics"
	listed := gpu + "/ThermalSubsystem/ThermalMetrics"
	b, err := generate.Generate(resources(map[string]string{
		metrics: `{"Limit":null,"Link":"LinkUp","On":true,"Busy":"PT1S","Speed":1e3,"Bytes":"12"}`,
		listed: `{"@odata.type":"#ThermalMetrics.v1_0_0.ThermalMetrics","TemperatureReadingsCelsius":[` +
			`{"DataSourceUri":"/x","Reading":"nan"},{"DataSourceUri":"/y","Reading":"-4.50"}]}`,
		report: `{"@odata.type":"#MetricReport.v1_5_2.MetricReport","MetricValues":[` +
			entry(metrics+"#/Limit", "nan", stampA) + "," + entry(metrics+"#/Link", "LinkUp", stampA) + "," +
			entry(metrics+"#/On", "true", stampA) + "," + entry(metrics+"#/Busy", "PT1S", stampA) + "," +
			entry(metrics+"#/Speed", "1000", stampA) + "]}",
	}, nil), nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	want := map[statekey.Key]string{
		statekey.Quantity(metrics + "#/Link"): "LinkUp", statekey.Quantity(metrics + "#/On"): "true",
		statekey.Quantity(metrics + "#/Busy"): "PT1S", statekey.Quantity(metrics + "#/Speed"): "1e3",
		statekey.Quantity(listed + "#/TemperatureReadingsCelsius/1/Reading"): "-4.50",
	}
	if !maps.Equal(b.State, want) {
		t.Errorf("state %v,\nwant %v: a null or non-decimal reading has no value", b.State, want)
	}
	if len(b.Table.Quantities) != 7 {
		t.Errorf("%d quantities; want every one, valued or not", len(b.Table.Quantities))
	}
}

// The adapter writes each row in the number form the profile gives its controller's surface, or its own stated
// form, and floors where the row says so.
func TestBounds(t *testing.T) {
	p := tierOne(0)
	b := generate.Binding{Rows: []quantity.Row{
		{Path: "/a", Pointer: "/R", Controller: "bmc", Source: "q:a", Surface: profile.SensorReading, Form: quantity.BySurface},
		{Path: "/b", Pointer: "/R", Controller: relayID, Source: "q:b", Surface: profile.SensorReading, Form: quantity.BySurface},
		{Path: "/b", Pointer: "/S", Controller: relayID, Source: "q:c", Surface: profile.SensorReading,
			Form: binding.AsCaptured},
		{Path: "/c", Pointer: "/D", Controller: "bmc", Source: "q:d", Form: binding.IntString, Transform: binding.Floor},
		{Path: "/c", Pointer: "/E", Controller: "bmc", Source: "q:e", Form: binding.Shortest},
	}}
	want := map[string][]controller.BoundProperty{
		"/a": {{Pointer: "/R", Key: "q:a", Number: profile.AsCaptured, Null: true}},
		"/b": {{Pointer: "/R", Key: "q:b", Number: profile.Shortest, Null: true},
			{Pointer: "/S", Key: "q:c", Number: profile.AsCaptured, Null: true}},
		"/c": {{Pointer: "/D", Key: "q:d", Number: profile.IntString, Floor: true, Null: true},
			{Pointer: "/E", Key: "q:e", Number: profile.Shortest, Null: true}},
	}
	if got := b.Bounds(p); !reflect.DeepEqual(got, want) {
		t.Errorf("bounds %+v,\nwant %+v", got, want)
	}
}

// capturedRoundTrip holds the round trip of capture s and its query and probe answers, every byte as captured.
func capturedRoundTrip(t testing.TB, s *importer.Store) {
	t.Helper()
	b, err := generate.Generate(inputs(s), nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	answers := answersOf(s)
	queried, probed := 0, 0
	// A query's or a probe's answer is read here as a body at its path, so the binding writes only the places of
	// that path it shows at their own pointers. Shaping a query's answer, an expanded member's rows above all, is
	// the view's, rendering through the binding, and its cases are its own.
	for _, r := range s.Queries() {
		answers, queried = append(answers, one{r.Path, answer(r)}), queried+1
	}
	for _, p := range s.Probes() {
		if p.Answer != nil && p.Answer.Status/100 == 2 && len(p.Answer.Body) > 0 {
			path, _, _ := strings.Cut(p.Target, "?")
			answers, probed = append(answers, one{path, answer(*p.Answer)}), probed+1
		}
	}
	if queried == 0 || probed == 0 {
		t.Fatalf("%d queried and %d probed answers; want the capture's probes", queried, probed)
	}
	n := roundTrip(t, answers, b)
	t.Logf("%d answers (%d queried, %d probed), %d differ at measured places", len(answers), queried, probed, n)
}

// A capture whose copies of a reading disagree with their sensor, read at other instants of the crawl, round-trips to
// every byte, and a copy follows its sensor from the sensor's first move, back at its captured value too.
func TestRoundTripOfDisagreeingCopies(t *testing.T) {
	metrics := c1 + "/ThermalSubsystem/ThermalMetrics"
	bodies := maps.Clone(capture)
	bodies[metrics] = strings.Replace(bodies[metrics], `"Reading":52`, `"Reading":57`, 1)
	b, err := generate.Generate(resources(bodies, nil), nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, craftedAnswers(bodies), b)
	vals := map[statekey.Key]machine.Value{}
	for k, v := range b.State {
		vals[k] = machine.Value{Text: v, Validity: machine.Valid}
	}
	clk := clock.NewDriven(crawled)
	m := machinetest.New(clk, vals)
	s, err := controller.New(one{metrics, controller.Resource{Status: 200, Body: []byte(bodies[metrics])}}, profile.Errors{},
		m, clk, controller.WithBinding(written(b, tierOne(0))))
	if err != nil {
		t.Fatal(err)
	}
	sensor := statekey.Quantity(cpuTemp + "#/Reading")
	for _, to := range []string{"60", b.State[sensor]} {
		m.Publish(machine.Command{}, machine.Change{Key: sensor, Value: machine.Value{Text: to, Validity: machine.Valid}})
		got := s.Do(context.Background(), &controller.Request{Method: "GET", Path: metrics})
		if !bytes.Contains(got.Body, []byte(`"Reading":`+to)) {
			t.Errorf("%s once its sensor moved to %s, want the copy at the sensor's value", got.Body, to)
		}
	}
}

// A place that shows its quantity at another value than the quantity's first place, read at another instant of the
// crawl, is held apart, with the value the quantity was captured with; a place that agrees, however it writes the
// value, is not.
func TestApartPlaces(t *testing.T) {
	bodies := map[string]string{}
	for p, b := range capture {
		bodies[p] = b
	}
	thermal, metrics := c1+"/Thermal", c1+"/ThermalSubsystem/ThermalMetrics"
	bodies[thermal] = strings.Replace(bodies[thermal], `"Fans":[{"SensorNumber":31,"Reading":6100}]`,
		`"Fans":[{"SensorNumber":31,"Reading":6000}]`, 1)
	bodies[metrics] = strings.Replace(bodies[metrics], `"Reading":52}`, `"Reading":53.0}`, 1)
	b, err := generate.Generate(resources(bodies, nil), nil, nums)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	until := b.Bind(profile.Profile{}, func(string) string { return "" }).Apart
	for path, bs := range b.Bounds(profile.Profile{}) {
		for _, x := range bs {
			if x.Apart {
				got[path+"#"+x.Pointer] = until[x.Key]
			}
		}
	}
	if len(until) != len(got) {
		t.Errorf("captured values %v, want one for each quantity of a place apart", until)
	}
	want := map[string]string{thermal + "#/Fans/0/Reading": "6100", metrics + "#/TemperatureReadingsCelsius/0/Reading": "52"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("places held apart %v, want %v", got, want)
	}
}
