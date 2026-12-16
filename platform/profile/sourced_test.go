// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// lines are rows as the golden holds them, sorted.
func lines(rows []Sourced) []string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s | %s | %s", r.Name, r.Value, r.From))
	}
	slices.Sort(out)
	return out
}

func names(rows []Sourced) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

// The rows a fully populated profile gives, with the relay it serves and its bodies rebound, are the rows the
// hand-written lists gave before the walk, name for name and value for value.
func TestSourcedNamesPinned(t *testing.T) {
	data, err := os.ReadFile("testdata/sourced-rows.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	every := Scope{Modelled: true, IPMI: true, Relays: []string{"rly"}}
	if got := lines(filled(Manual).Sourced(every)); !slices.Equal(got, want) {
		t.Errorf("rows differ from the golden:\n got %q\nwant %q", got, want)
	}
}

// census counts the values of v a row can be given for: every Value, a map's one for each entry, and the relay served
// alone.
func census(v reflect.Value, relay string) int {
	n := 0
	switch {
	case v.Type().Implements(valueType):
		return 1
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			n += census(v.Field(i), relay)
		}
	case v.Kind() == reflect.Map:
		for _, k := range v.MapKeys() {
			if v.Type().Elem().Kind() == reflect.Struct && !v.Type().Elem().Implements(valueType) && k.String() != relay {
				continue
			}
			n += census(v.MapIndex(k), relay)
		}
	}
	return n
}

func TestSourcedCoversEveryValue(t *testing.T) {
	p := filled(Manual)
	rows := p.Sourced(Scope{Modelled: true, IPMI: true, Relays: []string{"rly"}})
	if want, got := census(reflect.ValueOf(p), "rly")-1, len(rows); want != got || got == 0 { // the zero answer to every query
		t.Errorf("%d rows for %d values", got, want)
	}
	if rows := filled(Capture).Sourced(Scope{Modelled: true, IPMI: true, Relays: []string{"rly"}}); len(rows) != 0 {
		t.Errorf("values from the capture gave rows %v", names(rows))
	}
}

func TestSourcedScope(t *testing.T) {
	t.Run("each relay served gives its rows, named by its id, and a relay not served gives none", func(t *testing.T) {
		p := Profile{Relays: map[string]Relay{"a": {Skew: Value[time.Duration]{V: time.Second, From: Manual}},
			"b": {Skew: Value[time.Duration]{V: 2 * time.Second, From: Manual}},
			"c": {Skew: Value[time.Duration]{V: 3 * time.Second, From: Manual}}}}
		want := []Sourced{{"relay date skew", "1s", Manual, "a"}, {"relay date skew", "2s", Manual, "b"}}
		if got := p.Sourced(Scope{Relays: []string{"b", "a", "absent"}}); !slices.Equal(got, want) {
			t.Errorf("rows %v, want %v", got, want)
		}
	})
	p := filled(Manual)
	has := func(rows []Sourced, name string) bool { return slices.Contains(names(rows), name) }
	replay := p.Sourced(Scope{})
	for _, name := range []string{"write applied", "etag form", "relay date skew", "relayed etag form"} {
		if has(replay, name) {
			t.Errorf("a scope of neither the model nor a relay gave %q", name)
		}
	}
	if !has(replay, "not-found form") || !has(replay, "session cap") || !has(replay, "select") {
		t.Errorf("the errors, sessions and queries are always in use: %v", names(replay))
	}
	modelled := p.Sourced(Scope{Modelled: true})
	if !has(modelled, "write applied") || !has(modelled, "etag form") || has(modelled, "relay date skew") {
		t.Errorf("a modelled scope gave %v", names(modelled))
	}
	relayed := p.Sourced(Scope{Relays: []string{"rly"}})
	if !has(relayed, "relay date skew") || !has(relayed, "relayed etag form") || has(relayed, "write applied") {
		t.Errorf("a relay scope gave %v", names(relayed))
	}
	if rows := p.Sourced(Scope{Relays: []string{"absent"}}); has(rows, "relay date skew") {
		t.Error("a relay the profile lacks gave rows")
	}
}

// A level that answers every query alike uses none of the other query rules, its relays' included, so the status lists
// only what answers, and the page sizes, which page a collection read with no query.
func TestSourcedAllQueries(t *testing.T) {
	p := filled(Manual)
	p.Queries.All = Value[Refusal]{V: Refusal{Status: 503, Message: "Busy"}, From: Manual}
	all := p.Sourced(Scope{Relays: []string{"rly"}})
	rows := names(all)
	if !slices.Contains(lines(all), "every query | 503 Busy | manual") {
		t.Errorf("a level answering every query alike gave %v", lines(all))
	}
	for _, name := range []string{"every query answered after", "page size of PortCollection",
		"relayed page size of PortCollection", "not-found form", "relayed not-found form"} {
		if !slices.Contains(rows, name) {
			t.Errorf("a level answering every query alike lacks the row %q: %v", name, rows)
		}
	}
	for _, name := range []string{"select", "top and skip", "only", "unknown parameter", "malformed parameter",
		"count out of range", "combination of parameters", "expand levels of PortCollection", "relayed select",
		"relayed every query", "relayed every query answered after", "relayed expand levels of PortCollection"} {
		if slices.Contains(rows, name) {
			t.Errorf("a level answering every query alike lists %q", name)
		}
	}
	p.Queries.All = Value[Refusal]{}
	rows = names(p.Sourced(Scope{Relays: []string{"rly"}}))
	for _, name := range []string{"select", "expand levels of PortCollection", "page size of PortCollection",
		"relayed select", "relayed every query"} {
		if !slices.Contains(rows, name) {
			t.Errorf("a level with no answer for every query lacks the row %q: %v", name, rows)
		}
	}
	if slices.Contains(rows, "every query") {
		t.Errorf("a level with no answer for every query lists it: %v", rows)
	}
}

// The BMC's own body forms are in use where bodies are rebound, and a skew is a row only with a source.
func TestSourcedOwnBodiesAndSkew(t *testing.T) {
	var p Profile
	p.Bodies.ETag = Value[ETag]{V: ETag{Digits: 12}, From: Provisional}
	has := func(p Profile, s Scope, name string) bool { return slices.Contains(names(p.Sourced(s)), name) }
	if !has(p, Scope{Modelled: true}, "etag form") {
		t.Error("a modelled node on a provisional ETag form does not report it")
	}
	if has(p, Scope{}, "etag form") {
		t.Error("a replay node reports a form it does not serve")
	}
	p.Bodies.ETag.From = Capture
	if has(p, Scope{Modelled: true}, "etag form") {
		t.Error("a captured form was reported")
	}
	for from, want := range map[From]bool{Manual: true, Capture: false, "": false} {
		q := Profile{Relays: map[string]Relay{"r": {Skew: Value[time.Duration]{V: time.Second, From: from}}}}
		if got := has(q, Scope{Relays: []string{"r"}}, "relay date skew"); got != want {
			t.Errorf("a skew from %q listed %v, want %v", from, got, want)
		}
	}
}

func TestWritesForms(t *testing.T) {
	var w Writes
	fill(reflect.ValueOf(&w).Elem(), Manual)
	forms := w.Forms()
	if len(forms) != 14 {
		t.Fatalf("%d forms, want the 14 refusals", len(forms))
	}
	var optional []Refusal
	for _, f := range forms {
		if f.Refusal != (Refusal{Status: 1, Form: 1, Message: "s", Location: "s"}) {
			t.Errorf("form %+v is not a refusal of the writes", f)
		}
		if f.Optional {
			optional = append(optional, f.Refusal)
		}
	}
	if len(optional) != 1 {
		t.Errorf("%d optional forms, want the precondition's alone", len(optional))
	}
	w.Done.V = Refusal{Status: 204}
	w.Precondition.V = Refusal{Status: 412}
	if forms := w.Forms(); forms[0].Refusal.Status != 204 || forms[len(forms)-1].Refusal.Status != 412 ||
		!forms[len(forms)-1].Optional || forms[0].Optional {
		t.Errorf("forms %+v: want done first and the optional precondition last", forms)
	}
}

type relTagged struct {
	Pace Value[int] `sourced:"pace"`
}

type tagged struct {
	Plain Value[int]            `sourced:"plain thing"`
	Zero  Value[time.Duration]  `sourced:"zero thing,omitzero"`
	Page  Value[string]         `sourced:"a page,bytes"`
	Fixed Value[string]         `sourced:"fixed thing,fixed=503"`
	Some  map[string]Value[int] `sourced:"size of {key}"`
	Inner struct {
		Deep Value[bool] `sourced:"deep thing"`
	} `sourced:"inner "`
	Rel map[string]relTagged      `sourced:"rel "`
	Ctl map[string]relTagged      `sourced:"ctl ,controller"`
	By  map[Surface]Value[Number] `sourced:"{key} form"`
}

func TestSourcedWalk(t *testing.T) {
	t.Run("a struct of tagged values, maps and structs has its rows in order, named by its tags", func(t *testing.T) {
		if err := checkSourced(reflect.TypeFor[tagged]()); err != nil {
			t.Fatal(err)
		}
		v := tagged{Plain: Value[int]{V: 4, From: Manual}, Zero: Value[time.Duration]{From: Manual},
			Page: Value[string]{V: "abc", From: Emulated}, Fixed: Value[string]{V: "x", From: Provisional},
			Some: map[string]Value[int]{"b": {V: 2, From: Manual}, "a": {V: 1, From: Manual}, "c": {V: 3, From: Capture}}}
		v.Inner.Deep = Value[bool]{V: true, From: Manual}
		v.Rel = map[string]relTagged{"k": {Pace: Value[int]{V: 7, From: Manual}}}
		v.By = map[Surface]Value[Number]{Legacy: {V: Shortest, From: Manual}}
		want := []Sourced{{"plain thing", "4", Manual, ""}, {"a page", "3 bytes", Emulated, ""},
			{"fixed thing", "503", Provisional, ""},
			{"size of a", "1", Manual, ""}, {"size of b", "2", Manual, ""}, {"inner deep thing", "true", Manual, ""},
			{"rel pace", "7", Manual, ""}, {"legacy form", "shortest", Manual, ""}}
		if got := sourcedRows(reflect.ValueOf(v), ""); !slices.Equal(got, want) {
			t.Errorf("rows %v, want %v", got, want)
		}
	})
	t.Run("a map marked as controllers gives each row the key of its entry, and no other row has one", func(t *testing.T) {
		v := tagged{Plain: Value[int]{V: 4, From: Manual}, Rel: map[string]relTagged{"k": {Pace: Value[int]{V: 7, From: Manual}}},
			Ctl: map[string]relTagged{"b": {Pace: Value[int]{V: 2, From: Manual}}, "a": {Pace: Value[int]{V: 1, From: Manual}}}}
		want := []Sourced{{"plain thing", "4", Manual, ""}, {"rel pace", "7", Manual, ""}, {"ctl pace", "1", Manual, "a"},
			{"ctl pace", "2", Manual, "b"}}
		if got := sourcedRows(reflect.ValueOf(v), ""); !slices.Equal(got, want) {
			t.Errorf("rows %v, want %v", got, want)
		}
	})
	t.Run("a zero value is a row unless its tag skips it", func(t *testing.T) {
		got := sourcedRows(reflect.ValueOf(tagged{Plain: Value[int]{From: Manual}, Zero: Value[time.Duration]{From: Manual}}), "")
		if want := []Sourced{{"plain thing", "0", Manual, ""}}; !slices.Equal(got, want) {
			t.Errorf("rows %v, want %v", got, want)
		}
	})
	for name, typ := range map[string]reflect.Type{
		"an untagged value": reflect.TypeFor[struct{ A Value[int] }](),
		"an int": reflect.TypeFor[struct {
			A int `sourced:"a"`
		}](),
		"a chan": reflect.TypeFor[struct {
			A chan int `sourced:"a"`
		}](),
		"a value of a type the walk cannot render": reflect.TypeFor[struct {
			A Value[[]int] `sourced:"a"`
		}](),
		"an empty map of structs that fail": reflect.TypeFor[struct {
			A map[string]struct{ B int } `sourced:"a "`
		}](),
		"a repeated name": reflect.TypeFor[struct {
			A Value[int] `sourced:"a"`
			B Value[int] `sourced:"a"`
		}](),
		"a map keyed by an int": reflect.TypeFor[struct {
			A map[int]Value[int] `sourced:"a {key}"`
		}](),
		"a pointer": reflect.TypeFor[struct {
			A *Value[int] `sourced:"a"`
		}](),
		"an unexported field": reflect.TypeFor[struct {
			a Value[int] `sourced:"a"`
		}](),
	} {
		t.Run(name+" fails", func(t *testing.T) {
			if err := checkSourced(typ); err == nil {
				t.Error("the walk accepted it")
			}
		})
	}
	t.Run("the real profile walks clean", func(t *testing.T) {
		if err := checkSourced(reflect.TypeFor[Profile]()); err != nil {
			t.Error(err)
		}
	})
}

// A listener value of zero takes the listener's own default, so its row says so rather than showing a cap of none.
func TestSourcedListenerDefault(t *testing.T) {
	var p Profile
	p.Listener.Conns = Value[int]{From: Manual}
	p.Listener.Guard = Value[time.Duration]{V: 5 * time.Second, From: Manual}
	got := lines(p.Sourced(Scope{}))
	want := []string{"listener connection cap | left out | manual", "listener socket guard | 5s | manual"}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}
