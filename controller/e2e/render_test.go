// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// scene is a controller over bodies, by path, writing the places binding binds from a scripted machine holding vals.
type scene struct {
	sim *controller.Sim
	m   *machinetest.Machine
}

func valid(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }

// staged is a scene over bodies, each served under a captured tag, with binding's places at each path.
func staged(t *testing.T, bodies map[string]string, at map[string][]controller.BoundProperty, vals map[statekey.Key]machine.Value,
	opts ...controller.Option) scene {
	t.Helper()
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, vals)
	answers := map[string]controller.Resource{}
	for p, b := range bodies {
		answers[p] = controller.Resource{Status: 200, Body: []byte(b), Header: hdr("ETag", capturedTag)}
	}
	b := controller.Binding{ETag: func(string) profile.ETag { return lower24 },
		At: func(path string) []controller.BoundProperty { return at[path] }, Drops: drops(at)}
	s, err := controller.New(held{answers: answers, head: own}, wrapped, m, clk, append([]controller.Option{
		controller.WithBinding(b)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return scene{s, m}
}

// drops says whether a bound of at may leave its resource out.
func drops(at map[string][]controller.BoundProperty) bool {
	for _, bs := range at {
		for _, b := range bs {
			if b.Invalid.Resource == profile.Dropped || b.Invalid.Resource == profile.Unlisted {
				return true
			}
		}
	}
	return false
}

func (c scene) body(t *testing.T, path string) string {
	t.Helper()
	a := get(c.sim, path)
	if a.Status != 200 {
		t.Fatalf("%s answers %d", path, a.Status)
	}
	return string(a.Body)
}

const one = "/redfish/v1/Thing"

// Bools, strings and numbers in exponent form are written from the machine in the form each place was captured in.
func TestRenderValues(t *testing.T) {
	body := `{"B":false,"R":"0","S":"false","E":"Normal","D":"PT1M2.5S","X":1.2346e+09,"Y":3.5E-2,"P":38.375,` +
		`"Big":9007199254740993,"N":null,"Q":7}`
	cases := []struct {
		name  string
		bound controller.BoundProperty
		value string
		want  string // the member as written; the body otherwise as captured
	}{
		{"a JSON bool", controller.BoundProperty{Pointer: "/B", Key: "k", Kind: controller.Bool}, "true", `"B":true`},
		{"a bool spelt 0 or 1", controller.BoundProperty{Pointer: "/R", Key: "k", Kind: controller.Bool}, "true", `"R":"1"`},
		{"a bool spelt as a word", controller.BoundProperty{Pointer: "/S", Key: "k", Kind: controller.Bool}, "true",
			`"S":"true"`},
		{"a bool from 1", controller.BoundProperty{Pointer: "/B", Key: "k", Kind: controller.Bool}, "1", `"B":true`},
		{"an enum, escaped", controller.BoundProperty{Pointer: "/E", Key: "k", Kind: controller.Text}, `Over"Temp`,
			`"E":"Over\"Temp"`},
		{"a duration", controller.BoundProperty{Pointer: "/D", Key: "k", Kind: controller.Text}, "PT3M", `"D":"PT3M"`},
		{"an exponent as captured", controller.BoundProperty{Pointer: "/X", Key: "k"}, "1234567890123", `"X":1.2346e+12`},
		{"an exponent rounded half away from zero", controller.BoundProperty{Pointer: "/X", Key: "k"}, "-1234550000",
			`"X":-1.2346e+09`},
		{"an exponent from an exponent", controller.BoundProperty{Pointer: "/X", Key: "k"}, "9.99996e8", `"X":1.0000e+09`},
		{"a small exponent, its case kept", controller.BoundProperty{Pointer: "/Y", Key: "k"}, "0.0425", `"Y":4.3E-2`},
		{"an exponent shortest", controller.BoundProperty{Pointer: "/X", Key: "k", Number: profile.Shortest}, "1200000000",
			`"X":1.2e+09`},
		{"a plain place from an exponent", controller.BoundProperty{Pointer: "/P", Key: "k"}, "4.2e1", `"P":42.000`},
		{"a plain place from a small exponent", controller.BoundProperty{Pointer: "/P", Key: "k"}, "4.25e-2", `"P":0.043`},
		{"a counter above 2^53", controller.BoundProperty{Pointer: "/Big", Key: "k"}, "9007199254740995",
			`"Big":9007199254740995`},
		{"an unreadable value written null", controller.BoundProperty{Pointer: "/Q", Key: "u", Null: true}, "", `"Q":null`},
		{"a number captured as null", controller.BoundProperty{Pointer: "/N", Key: "k"}, "4.50", `"N":4.50`},
		{"a number captured as null, shortest", controller.BoundProperty{Pointer: "/N", Key: "k", Number: profile.Shortest},
			"4.50", `"N":4.5`},
		{"a fixed signal at a number captured as null", controller.BoundProperty{Pointer: "/N", Key: "k"}, "1.50e-254",
			`"N":1.50e-254`},
		{"a fixed signal at a number captured as null, shortest", controller.BoundProperty{Pointer: "/N", Key: "k",
			Number: profile.Shortest}, "7.50E+300", `"N":7.50E+300`},
		{"a fixed signal at a plain place, shortest", controller.BoundProperty{Pointer: "/P", Key: "k", Number: profile.Shortest},
			"1.50e-254", `"P":1.50e-254`},
		{"a fixed signal at an exponent place, shortest",
			controller.BoundProperty{Pointer: "/X", Key: "k", Number: profile.Shortest},
			"1.50e-254", `"X":1.5e-254`},
		{"a fixed signal at a plain place, in its decimals", controller.BoundProperty{Pointer: "/P", Key: "k"}, "7.5e+30",
			`"P":7500000000000000000000000000000.000`},
		{"a fixed signal rounded down at a plain place, shortest", controller.BoundProperty{Pointer: "/P", Key: "k",
			Number: profile.Shortest, Floor: true}, "-1.5e-9", `"P":-1`},
		{"a fixed signal as an integer string over null", controller.BoundProperty{Pointer: "/N", Key: "k",
			Number: profile.IntString}, "2.5e+01", `"N":"25"`},
		{"an exponent that no signal is fixed at, shortest", controller.BoundProperty{Pointer: "/P", Key: "k",
			Number: profile.Shortest}, "012.50e1", `"P":125`},
		{"an integer string unreadable", controller.BoundProperty{Pointer: "/R", Key: "u", Number: profile.IntString,
			Null: true}, "", `"R":null`},
	}
	for _, c := range cases {
		vals := map[statekey.Key]machine.Value{"k": valid(c.value), "u": {Text: "8", Validity: machine.Unpowered}}
		got := staged(t, map[string]string{one: body}, map[string][]controller.BoundProperty{one: {c.bound}}, vals).body(t, one)
		member := c.want[:strings.IndexByte(c.want, ':')+1]
		i := strings.Index(body, member)
		end := i + len(member) + strings.IndexAny(body[i+len(member):], ",}")
		if want := body[:i] + c.want + body[end:]; got != want {
			t.Errorf("%s: %s,\nwant %s", c.name, got, want)
		}
	}
	t.Run("a value no form writes there leaves the place as captured", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			bound controller.BoundProperty
			value string
		}{
			{"a bool over a number", controller.BoundProperty{Pointer: "/Q", Key: "k", Kind: controller.Bool}, "true"},
			{"a bool that is no bool", controller.BoundProperty{Pointer: "/B", Key: "k", Kind: controller.Bool}, "maybe"},
			{"a string over null", controller.BoundProperty{Pointer: "/N", Key: "k", Kind: controller.Text}, "x"},
			{"a string over a bool", controller.BoundProperty{Pointer: "/B", Key: "k", Kind: controller.Text}, "x"},
			{"a number over a word", controller.BoundProperty{Pointer: "/E", Key: "k"}, "5"},
			{"an exponent past its bound", controller.BoundProperty{Pointer: "/X", Key: "k"}, "1e99999"},
			{"an exponent signed twice", controller.BoundProperty{Pointer: "/X", Key: "k"}, "1e++5"},
			{"an unreadable value, null not asked", controller.BoundProperty{Pointer: "/Q", Key: "u"}, ""},
			{"null asked of a readable value that is no number", controller.BoundProperty{Pointer: "/Q", Key: "k", Null: true},
				"abc"},
			{"null asked of a bool", controller.BoundProperty{Pointer: "/Q", Key: "u", Kind: controller.Bool, Null: true}, ""},
			{"a part's absence over a number", controller.BoundProperty{Pointer: "/Q", Part: "gpu1", Kind: controller.Text}, ""},
			{"a place whose resource names another", controller.BoundProperty{Pointer: "/Q", Key: "other"}, ""},
		} {
			vals := map[statekey.Key]machine.Value{"k": valid(c.value), "u": {Text: "8", Validity: machine.Unpowered},
				statekey.Faulted("gpu1", statekey.FaultAbsent): valid(""), "other": valid("9")}
			at := map[string][]controller.BoundProperty{one: {c.bound}}
			if c.bound.Key == "other" {
				// The resource's own @odata.id names no path of the binding's but its own.
				at = map[string][]controller.BoundProperty{"/redfish/v1/Other": {c.bound}}
			}
			got := staged(t, map[string]string{one: `{"@odata.id":"/redfish/v1/Other",` + body[1:]}, at, vals)
			if a := get(got.sim, one); string(a.Body) != `{"@odata.id":"/redfish/v1/Other",`+body[1:] ||
				tagOf(a.Header) != capturedTag {
				t.Errorf("%s: %s %v, want the capture", c.name, a.Body, a.Header)
			}
		}
	})
}

func tagOf(h []wire.Header) string {
	for _, x := range h {
		if strings.EqualFold(x.Name, "ETag") {
			return x.Value
		}
	}
	return ""
}

const (
	gpus     = "/redfish/v1/Systems/Board/Processors"
	gpusBody = `{"@odata.id":"/redfish/v1/Systems/Board/Processors","Members":[{"@odata.id":"/g/1"},` +
		` {"@odata.id":"/g/2"}, {"@odata.id":"/g/3"}],"Members@odata.count":3,"Name":"GPUs"}`
)

// A collection lists a member while what it names is present; an absent one is left out and the count follows.
func TestRenderMembers(t *testing.T) {
	absent := func(part string) map[statekey.Key]machine.Value {
		return map[statekey.Key]machine.Value{statekey.Faulted(part, statekey.FaultAbsent): valid(""), "s": valid("Absent")}
	}
	member := func(i int, part string, key statekey.Key) controller.BoundProperty {
		return controller.BoundProperty{Pointer: "/Members/" + string(rune('0'+i)), Key: key, Part: part, Kind: controller.Member}
	}
	for _, c := range []struct {
		name  string
		bound controller.BoundProperty
		vals  map[statekey.Key]machine.Value
		want  string
	}{
		{"the middle one absent", member(1, "gpu2", ""), absent("gpu2"),
			`{"@odata.id":"/g/1"}, {"@odata.id":"/g/3"}],"Members@odata.count":2`},
		{"the first one absent", member(0, "gpu1", ""), absent("gpu1"),
			`{"@odata.id":"/g/2"}, {"@odata.id":"/g/3"}],"Members@odata.count":2`},
		{"the last one absent", member(2, "gpu3", ""), absent("gpu3"),
			`{"@odata.id":"/g/1"}, {"@odata.id":"/g/2"}],"Members@odata.count":2`},
	} {
		got := staged(t, map[string]string{gpus: gpusBody}, map[string][]controller.BoundProperty{gpus: {c.bound}}, c.vals)
		a := get(got.sim, gpus)
		want := `{"@odata.id":"/redfish/v1/Systems/Board/Processors","Members":[` + c.want + `,"Name":"GPUs"}`
		if string(a.Body) != want || !json.Valid(a.Body) || tagOf(a.Header) == capturedTag {
			t.Errorf("%s: %s %v,\nwant %s, retagged", c.name, a.Body, a.Header, want)
		}
	}
	t.Run("a member present is listed, its own state Absent or not", func(t *testing.T) {
		for _, b := range []controller.BoundProperty{member(1, "gpu2", ""), member(1, "", "s")} {
			got := staged(t, map[string]string{gpus: gpusBody}, map[string][]controller.BoundProperty{gpus: {b}},
				map[statekey.Key]machine.Value{statekey.Faulted("gpu1", statekey.FaultAbsent): valid(""), "s": valid("Absent")})
			if a := get(got.sim, gpus); string(a.Body) != gpusBody || tagOf(a.Header) != capturedTag {
				t.Errorf("%+v: %s, want the capture", b, a.Body)
			}
		}
	})
	t.Run("a state shown by a part reads Absent while it is absent, and as captured while it is present", func(t *testing.T) {
		const gpu = `{"Id":"GPU_3","Status":{"State":"Enabled","Health":"OK"}}`
		state := controller.BoundProperty{Pointer: "/Status/State", Part: "gpu3", Kind: controller.Text}
		got := staged(t, map[string]string{one: gpu}, map[string][]controller.BoundProperty{one: {state}}, absent("gpu3"))
		if b := got.body(t, one); b != `{"Id":"GPU_3","Status":{"State":"Absent","Health":"OK"}}` {
			t.Errorf("absent: %s", b)
		}
		got = staged(t, map[string]string{one: gpu}, map[string][]controller.BoundProperty{one: {state}}, absent("gpu2"))
		if b := got.body(t, one); b != gpu {
			t.Errorf("present: %s", b)
		}
	})
}

// A part a flash left dark is gone as an absent one is; one it left on its other image is still there, and shows it.
func TestRenderOutcomes(t *testing.T) {
	const gpu = `{"Id":"GPU_3","Status":{"State":"Enabled","Health":"OK"}}`
	dark := map[statekey.Key]machine.Value{statekey.Faulted("gpu3", statekey.FaultDark): valid("")}
	marked := map[statekey.Key]machine.Value{statekey.Faulted("gpu3", statekey.FaultFallback): valid("fallback")}
	state := controller.BoundProperty{Pointer: "/Status/State", Part: "gpu3", Kind: controller.Text}
	member := controller.BoundProperty{Pointer: "/Members/2", Part: "gpu3", Kind: controller.Member}
	health := controller.BoundProperty{Pointer: "/Status/Health", Key: statekey.Faulted("gpu3", statekey.FaultFallback),
		Kind: controller.Text}
	t.Run("a part marked as on its other image shows the mark", func(t *testing.T) {
		for _, c := range []struct {
			name string
			vals map[statekey.Key]machine.Value
			want string
		}{
			{"a part on its other image shows what its row says", marked,
				`{"Id":"GPU_3","Status":{"State":"Enabled","Health":"fallback"}}`},
			{"a part on its original image shows the capture", nil, gpu},
		} {
			got := staged(t, map[string]string{one: gpu}, map[string][]controller.BoundProperty{one: {health}}, c.vals)
			if b := got.body(t, one); b != c.want {
				t.Errorf("%s: %s, want %s", c.name, b, c.want)
			}
		}
		t.Run("it keeps the part listed and its state", func(t *testing.T) {
			got := staged(t, map[string]string{gpus: gpusBody}, map[string][]controller.BoundProperty{gpus: {member}}, marked)
			if a := get(got.sim, gpus); string(a.Body) != gpusBody {
				t.Errorf("%s, want the capture", a.Body)
			}
			got = staged(t, map[string]string{one: gpu}, map[string][]controller.BoundProperty{one: {state}}, marked)
			if b := got.body(t, one); b != gpu {
				t.Errorf("%s, want the capture", b)
			}
		})
	})
	t.Run("a dark part is left out of its collection and reads Absent, as an absent one does", func(t *testing.T) {
		got := staged(t, map[string]string{gpus: gpusBody}, map[string][]controller.BoundProperty{gpus: {member}}, dark)
		want := `{"@odata.id":"/redfish/v1/Systems/Board/Processors","Members":[{"@odata.id":"/g/1"},` +
			` {"@odata.id":"/g/2"}],"Members@odata.count":2,"Name":"GPUs"}`
		if a := get(got.sim, gpus); string(a.Body) != want {
			t.Errorf("%s, want %s", a.Body, want)
		}
		got = staged(t, map[string]string{one: gpu}, map[string][]controller.BoundProperty{one: {state}}, dark)
		if b := got.body(t, one); b != `{"Id":"GPU_3","Status":{"State":"Absent","Health":"OK"}}` {
			t.Errorf("%s", b)
		}
	})
}

const (
	report     = "/redfish/v1/TelemetryService/MetricReports/R"
	reportBody = `{"MetricValues":[{"MetricValue":"44.500000","Timestamp":"2026-01-01T00:00:00.000+00:00"},` +
		`{"MetricValue":"7","Timestamp":"2026-01-01T00:00:00Z"}]}`
)

// A report entry shows its value and its refresh instant as the binding's report reads them, each in the form its
// place was captured in.
func TestRenderEntries(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 250_000_000, time.UTC)
	entries := map[string]machine.Value{"e0": valid("40.25"), "e1": valid("9")}
	read := func(id string) (machine.Value, time.Time, bool) { v, ok := entries[id]; return v, at, ok }
	rows := []controller.BoundProperty{
		{Pointer: "/MetricValues/0/MetricValue", Key: "q:a", Entry: "e0", Stamp: "/MetricValues/0/Timestamp"},
		{Pointer: "/MetricValues/1/MetricValue", Key: "q:b", Entry: "e1", Stamp: "/MetricValues/1/Timestamp"},
	}
	src := held{answers: map[string]controller.Resource{report: {Status: 200, Body: []byte(reportBody)}}, head: own}
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{"q:a": valid("1"), "q:b": valid("2")})
	bind := func(r func(string) (machine.Value, time.Time, bool)) *controller.Sim {
		s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(controller.Binding{Report: r,
			At: func(path string) []controller.BoundProperty {
				return map[string][]controller.BoundProperty{report: rows}[path]
			}}))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := `{"MetricValues":[{"MetricValue":"40.250000","Timestamp":"2026-03-04T05:06:07.250+00:00"},` +
		`{"MetricValue":"9","Timestamp":"2026-03-04T05:06:07Z"}]}`
	if got := get(bind(read), report); string(got.Body) != want {
		t.Errorf("%s,\nwant %s", got.Body, want)
	}
	t.Run("an entry inlined in another body shows its value and its refresh instant there", func(t *testing.T) {
		const outer = "/redfish/v1/Outer"
		body := `{"Members":[{"@odata.id":"` + report + `",` + reportBody[1:] + `]}`
		src := held{answers: map[string]controller.Resource{outer: {Status: 200, Body: []byte(body)}}, head: own}
		s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(controller.Binding{Report: read,
			At: func(path string) []controller.BoundProperty {
				return map[string][]controller.BoundProperty{report: rows}[path]
			}}))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(get(s, outer).Body), `{"Members":[{"@odata.id":"`+report+`",`+want[1:]+`]}`; got != want {
			t.Errorf("%s,\nwant %s", got, want)
		}
	})
	t.Run("an entry the report does not know shows the machine's value and keeps its stamp", func(t *testing.T) {
		want := `{"MetricValues":[{"MetricValue":"1.000000","Timestamp":"2026-01-01T00:00:00.000+00:00"},` +
			`{"MetricValue":"2","Timestamp":"2026-01-01T00:00:00Z"}]}`
		none := func(string) (machine.Value, time.Time, bool) { return machine.Value{}, time.Time{}, false }
		for _, r := range []func(string) (machine.Value, time.Time, bool){nil, none} {
			if got := get(bind(r), report); string(got.Body) != want {
				t.Errorf("%s,\nwant %s", got.Body, want)
			}
		}
	})
}

// reader is a capture's reads beyond a controller's own answers: every resource, captured query answers and
// conditional answers, and the paths the relay answers.
type reader struct {
	bodies   map[string]string
	asked    map[string]string // by path?query
	relayed  map[string]bool
	notReady map[string]string
	codings  map[string]string // the coding each body came in, by path
}

func (r reader) Resource(path string) (controller.Resource, bool) {
	b, ok := r.bodies[path]
	return controller.Resource{Status: 200, Body: []byte(b), Header: hdr("ETag", capturedTag), Coding: r.codings[path]}, ok
}

func (r reader) NotReady(path string) ([]byte, bool) {
	b, ok := r.notReady[path]
	return []byte(b), ok
}

func (reader) Expands() []controller.QueryAnswer { return nil }

func (r reader) Asked(path, raw string) (controller.Resource, bool) {
	b, ok := r.asked[path+"?"+raw]
	return controller.Resource{Status: 200, Body: []byte(b), Header: hdr("ETag", capturedTag)}, ok
}

func (reader) Conditional(path, tag string) (controller.Resource, bool) {
	return controller.Resource{Status: 304, Header: hdr("ETag", tag)}, tag == capturedTag
}

// reads are the query rules of a family that expands two levels and pages nothing.
func reads(r reader) controller.Option {
	served := profile.Value[profile.Rule]{V: profile.Rule{Support: profile.Served}}
	return controller.WithQueries(controller.Reads{From: r,
		Bounds: redfish.ExpandLimits{Bodies: 64, Bytes: 1 << 20}, Bounded: func() {},
		Queries: profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{"": {V: profile.Expansion{Levels: 2}}},
			Select: served, Only: served}})
}

const (
	sensors     = "/redfish/v1/Chassis/1/Sensors"
	sensorsBody = `{"@odata.id":"/redfish/v1/Chassis/1/Sensors","Members":[{"@odata.id":"/s/1"},{"@odata.id":"/s/2"}]}`
	expanded    = `{"@odata.id":"/redfish/v1/Chassis/1/Sensors","Members":[{"@odata.id":"/s/1","Reading":31},` +
		`{"@odata.id":"/s/2","Reading":40,"Thresholds":{"@odata.id":"/s/1","Reading":31}},` +
		`{"@odata.id":"/s/1#/x","Reading":31}]}`
)

// A query's answer the capture holds is rendered as a body is: each object that names a bound resource has that
// resource's places written; and a body the binding changed is never answered with a captured conditional answer.
func TestRenderQueried(t *testing.T) {
	bodies := map[string]string{sensors: sensorsBody, "/s/1": `{"@odata.id":"/s/1","Reading":31}`,
		"/s/2": `{"@odata.id":"/s/2","Reading":40}`}
	r := reader{bodies: bodies, asked: map[string]string{sensors + "?$expand=.": expanded}}
	at := map[string][]controller.BoundProperty{"/s/1": {{Pointer: "/Reading", Key: "q:1"}},
		"/s/2": {{Pointer: "/Reading", Key: "q:2"}}}
	query := func(c scene, raw string, header ...wire.Header) controller.Answer {
		path, q, _ := strings.Cut(raw, "?")
		return c.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: path, RawQuery: q, Header: header})
	}
	held := staged(t, bodies, at, map[statekey.Key]machine.Value{"q:1": valid("31"), "q:2": valid("40")}, reads(r))
	if a := query(held, sensors+"?$expand=."); string(a.Body) != expanded {
		t.Errorf("as captured: %s", a.Body)
	}
	moved := staged(t, bodies, at, map[statekey.Key]machine.Value{"q:1": valid("35"), "q:2": valid("40")}, reads(r))
	want := strings.ReplaceAll(strings.Replace(expanded, `"/s/1#/x","Reading":31`, `"/s/1#/x","Reading":3x`, 1),
		`"Reading":31`, `"Reading":35`)
	want = strings.Replace(want, "3x", "31", 1)
	if a := query(moved, sensors+"?$expand=."); string(a.Body) != want {
		t.Errorf("moved: %s,\nwant %s", a.Body, want)
	}
	t.Run("where an outer object and one within it claim one place, the outer one's is written", func(t *testing.T) {
		const nested = "/redfish/v1/Nested"
		body := `{"Members":[{"@odata.id":"/o","Inner":{"@odata.id":"/i","Reading":1}}]}`
		c := staged(t, map[string]string{nested: body}, map[string][]controller.BoundProperty{
			"/o": {{Pointer: "/Inner/Reading", Key: "q:outer"}}, "/i": {{Pointer: "/Reading", Key: "q:inner"}}},
			map[statekey.Key]machine.Value{"q:outer": valid("2"), "q:inner": valid("3")})
		if got := c.body(t, nested); got != strings.Replace(body, `"Reading":1`, `"Reading":2`, 1) {
			t.Errorf("%s, want the outer object's place written", got)
		}
	})
	t.Run("a body the binding changed gets no captured conditional answer", func(t *testing.T) {
		if a := query(moved, "/s/1", wire.Header{Name: "If-None-Match", Value: capturedTag}); a.Status != 200 ||
			string(a.Body) != `{"@odata.id":"/s/1","Reading":35}` {
			t.Errorf("%d %s, want the body as written", a.Status, a.Body)
		}
		if a := query(held, "/s/1", wire.Header{Name: "If-None-Match", Value: capturedTag}); a.Status != 304 {
			t.Errorf("as captured: %d, want the captured conditional answer", a.Status)
		}
	})
}

// While the relay is shut, each path it owns answers the relay's not-ready form on the exposing controller's head,
// and an expand inlines each relayed member in that form.
func TestRenderShut(t *testing.T) {
	const notReady = `{"error":{"code":"Base.1.20.ServiceTemporarilyUnavailable","message":"Starting.",` +
		`"@Message.ExtendedInfo":[{"MessageId":"Base.1.20.ServiceTemporarilyUnavailable","MessageArgs":["8"]}]}}`
	const coll = "/redfish/v1/Chassis"
	collBody := `{"@odata.id":"/redfish/v1/Chassis","Members":[{"@odata.id":"/redfish/v1/Chassis/1"},` +
		`{"@odata.id":"/redfish/v1/Chassis/Sat_A"}]}`
	const managers = "/redfish/v1/Managers"
	managersBody := `{"@odata.id":"/redfish/v1/Managers","Members":[{"@odata.id":"/redfish/v1/Managers/Sat_M"}]}`
	bodies := map[string]string{coll: collBody, "/redfish/v1/Chassis/1": `{"Id":"1"}`,
		"/redfish/v1/Chassis/Sat_A": `{"Id":"Sat_A"}`, managers: managersBody,
		managers + "/Sat_M": `{"Id":"Sat_M"}`}
	r := reader{bodies: bodies, relayed: map[string]bool{"/redfish/v1/Chassis/Sat_A": true,
		managers + "/Sat_M": true}}
	relay := &shutRelay{body: []byte(notReady)}
	c := staged(t, map[string]string{coll: collBody, "/redfish/v1/Chassis/1": `{"Id":"1"}`, managers: managersBody}, nil,
		nil, reads(r), relaying(func(p string) bool { return r.relayed[p] }, relay))
	for _, q := range []struct{ path, query string }{{"/redfish/v1/Chassis/Sat_A", ""}, {managers, "only"}} {
		a := c.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: q.path, RawQuery: q.query})
		if a.Status != http.StatusServiceUnavailable || string(a.Body) != notReady ||
			!strings.EqualFold(without(a.Header, "Date")[0].Name, own[0].Name) || relay.asked != 0 {
			t.Errorf("%s?%s: %d %v %s, want 503 in the not-ready form on the own head, never relayed", q.path, q.query,
				a.Status, a.Header, a.Body)
		}
	}
	a := c.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: coll, RawQuery: "$expand=."})
	got := string(a.Body) + string(joined(a.Parts))
	want := `{"@odata.id":"/redfish/v1/Chassis","Members":[{"Id":"1"},` + notReady + `]}`
	if a.Status != 200 || got != want || relay.asked != 0 {
		t.Errorf("expand: %d %s,\nwant %s", a.Status, got, want)
	}
	if a.Done != nil {
		a.Done()
	}
	t.Run("an open relay inlines the relayed member", func(t *testing.T) {
		relay.open = true
		a := c.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: coll, RawQuery: "$expand=."})
		if got := string(a.Body) + string(joined(a.Parts)); !strings.Contains(got, `{"Id":"Sat_A"}`) {
			t.Errorf("expand: %s", got)
		}
		if a.Done != nil {
			a.Done()
		}
	})
}

func joined(parts [][]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// shutRelay is a relay shut unless open, which counts what it relays.
type shutRelay struct {
	body  []byte
	open  bool
	asked int
}

func (s *shutRelay) Open(machine.Instant) bool { return s.open }

func (s *shutRelay) Relay(context.Context, *controller.Request, controller.View) controller.Answer {
	s.asked++
	return controller.Answer{Status: 200}
}

func (s *shutRelay) Failure(string, int, controller.View) controller.Answer {
	return controller.Answer{Status: 598}
}

func (s *shutRelay) NotReady() []byte { return s.body }

func (s *shutRelay) Queries() profile.Queries { return profile.Queries{} }

func (*shutRelay) Owner() *controller.Sim { return nil }

// pinnedAt stands in for the operator's pins: at path it serves body, the pins applied at the pointers given.
type pinnedAt struct {
	path, body string
	at         []string
}

func (p pinnedAt) Over(path string, body []byte) ([]byte, []string) {
	if path != p.path {
		return body, nil
	}
	return []byte(p.body), p.at
}

func (pinnedAt) Write(string, []controller.Property) bool { return false }

// A report entry pinned at, above or below its place keeps its captured stamp as well as its value.
func TestRenderEntryPinned(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	read := func(string) (machine.Value, time.Time, bool) { return valid("40"), at, true }
	rows := []controller.BoundProperty{{Pointer: "/MetricValues/0/MetricValue", Key: "q:a", Entry: "e0",
		Stamp: "/MetricValues/0/Timestamp"}}
	for _, pin := range []string{"/MetricValues/0/MetricValue", "/MetricValues/0", "/MetricValues/0/Timestamp",
		"/MetricValues/0/Oem/x"} {
		src := held{answers: map[string]controller.Resource{report: {Status: 200, Body: []byte(reportBody)}}, head: own}
		clk := clock.NewDriven(epoch)
		m := machinetest.New(clk, map[statekey.Key]machine.Value{"q:a": valid("1")})
		s, err := controller.New(src, wrapped, m, clk, controller.WithPins(pinnedAt{report, reportBody, []string{pin}}, false),
			controller.WithBinding(controller.Binding{Report: read,
				At: func(path string) []controller.BoundProperty {
					return map[string][]controller.BoundProperty{report: rows}[path]
				}}))
		if err != nil {
			t.Fatal(err)
		}
		entry, _, _ := strings.Cut(reportBody, "},")
		if got := get(s, report); !strings.HasPrefix(string(got.Body), entry) {
			t.Errorf("pin at %s: %s, want the entry as captured", pin, got.Body)
		}
	}
}

// A body with many references costs work in its scalars: each resource it names is looked up once, and the
// places of a resource a reference only names are not built.
func TestRenderWork(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"Members":[`)
	const refs = 2000
	for i := range refs {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"@odata.id":"/r/%d"}`, i%50)
	}
	b.WriteString(`]}`)
	body := b.String()
	var rows []controller.BoundProperty
	for i := range 200 {
		rows = append(rows, controller.BoundProperty{Pointer: fmt.Sprintf("/P%d", i), Key: "q"})
	}
	var asked atomic.Int64
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, map[statekey.Key]machine.Value{"q": valid("1")})
	s, err := controller.New(held{answers: map[string]controller.Resource{one: {Status: 200, Body: []byte(body)}},
		head: own}, wrapped, m, clk, controller.WithBinding(controller.Binding{At: func(path string) []controller.BoundProperty {
		asked.Add(1)
		if path == one {
			return nil
		}
		return rows
	}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := get(s, one); string(got.Body) != body {
		t.Fatalf("%.100s, want the capture", got.Body)
	}
	if n := asked.Load(); n > 51 {
		t.Errorf("the binding asked %d times for one path and 50 resources, want each once", n)
	}
	if allocs := testing.AllocsPerRun(5, func() { get(s, one) }); allocs > 10*refs {
		t.Errorf("%v allocations for %d references, want work in the scalars, not in the places they name", allocs,
			refs)
	}
}

// Members of arrays within members are left out where their parts are absent, whichever array holds them.
func TestRenderNestedMembers(t *testing.T) {
	const coll = "/redfish/v1/Nested"
	body := `{"Members":[{"@odata.id":"/a"},{"@odata.id":"/c2","Members":[{"@odata.id":"/b"},{"@odata.id":"/d"}],` +
		`"Members@odata.count":2}],"Members@odata.count":2}`
	at := map[string][]controller.BoundProperty{
		coll:  {{Pointer: "/Members/0", Part: "a", Kind: controller.Member}},
		"/c2": {{Pointer: "/Members/0", Part: "b", Kind: controller.Member}},
	}
	gone := func(parts ...string) map[statekey.Key]machine.Value {
		out := map[statekey.Key]machine.Value{}
		for _, p := range parts {
			out[statekey.Faulted(p, statekey.FaultAbsent)] = valid("")
		}
		return out
	}
	c := staged(t, map[string]string{coll: body}, at, gone("a", "b"))
	want := `{"Members":[{"@odata.id":"/c2","Members":[{"@odata.id":"/d"}],"Members@odata.count":1}],` +
		`"Members@odata.count":1}`
	if got := c.body(t, coll); got != want {
		t.Errorf("%s,\nwant %s", got, want)
	}
	t.Run("a part whose absence is cleared is listed again", func(t *testing.T) {
		c := staged(t, map[string]string{coll: body}, at, gone("a"))
		c.m.Publish(machine.Command{From: machine.Source{Kind: machine.Operator}},
			machine.Change{Key: statekey.Faulted("a", statekey.FaultAbsent), Gone: true})
		if got := c.body(t, coll); got != body {
			t.Errorf("%s, want every member listed", got)
		}
	})
}

// A query's captured answer, at a path the pins or the store change, is not served; at a path the capture holds
// only with a query, and at a level that reads no query, the pins apply to it.
func TestRenderQueriedPinned(t *testing.T) {
	bodies := map[string]string{sensors: sensorsBody}
	r := reader{bodies: bodies, asked: map[string]string{sensors + "?$select=Members": sensorsBody}}
	pins := pinnedAt{sensors, `{"@odata.id":"/redfish/v1/Chassis/1/Sensors","Members":[{"@odata.id":"/s/9"}]}`,
		[]string{"/Members"}}
	c := staged(t, bodies, nil, nil, reads(r), controller.WithPins(pins, false))
	a := c.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: sensors, RawQuery: "$select=Members"})
	if !strings.Contains(string(a.Body), "/s/9") || !a.Pinned {
		t.Errorf("%s, want the pinned body selected, not the captured answer", a.Body)
	}
}

// A Timestamp is written in the offset it was captured in, whatever zone the host runs in. The host zone is set in a
// child: time.Local is process-wide, and goroutines another test left behind still read it.
func TestRenderStampZone(t *testing.T) {
	const zone = "America/New_York"
	if os.Getenv("TZ") != zone {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRenderStampZone$", "-test.count=1")
		cmd.Env = append(os.Environ(), "TZ="+zone)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the child in a host zone of New York failed: %v\n%s", err, out)
		}
		return
	}
	if time.Local.String() != zone {
		t.Fatalf("the host zone is %s, want %s", time.Local, zone)
	}
	at := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	const body = `{"MetricValues":[{"MetricValue":"1","Timestamp":"2026-01-01T00:00:00-05:00"}]}`
	src := held{answers: map[string]controller.Resource{report: {Status: 200, Body: []byte(body)}}, head: own}
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, nil)
	s, err := controller.New(src, wrapped, m, clk, controller.WithBinding(controller.Binding{
		Report: func(string) (machine.Value, time.Time, bool) { return valid("2"), at, true },
		At: func(string) []controller.BoundProperty {
			return []controller.BoundProperty{{Pointer: "/MetricValues/0/MetricValue", Entry: "e",
				Stamp: "/MetricValues/0/Timestamp"}}
		}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(get(s, report).Body); !strings.Contains(got, `"2026-07-04T07:00:00-05:00"`) {
		t.Errorf("%s, want the stamp at the captured offset", got)
	}
}
