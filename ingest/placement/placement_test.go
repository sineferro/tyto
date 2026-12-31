// SPDX-License-Identifier: BSD-3-Clause

package placement

import (
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/ingest/recorded"
)

// held is a store of one chassis and one answer that expands it.
type held struct{ chassis, expanded string }

const (
	trayPath  = "/redfish/v1/Chassis/Tray"
	trayBody  = `{"@odata.id":"` + trayPath + `","Oem":{"Index":7,"Slot":8,"Rack":"R1","Rate":8.5},"Tail":[8,7]}`
	listPath  = "/redfish/v1/Chassis"
	listQuery = "$expand=."
	listBody  = `{"@odata.id":"/redfish/v1/Chassis","Oem":{"Slot":8},"Members":[{"@odata.id":"/redfish/v1/Chassis/Else",` +
		`"Oem":{"Slot":8}},{"@odata.id":"\/redfish\/v1\/Chassis\/Tray\/","Oem":{"Slot":8}},{"@odata.id":"` + trayPath + `"}]}`
)

func (h held) one() importer.Resource {
	return importer.Resource{Path: trayPath, Status: 200, Body: []byte(h.chassis)}
}

func (h held) query() importer.Resource {
	return importer.Resource{Path: listPath, Query: listQuery, Status: 200, Body: []byte(h.expanded)}
}

func (h held) Resources() []importer.Resource    { return []importer.Resource{h.one()} }
func (h held) Lent() iter.Seq[importer.Resource] { return slices.Values(h.Resources()) }
func (h held) Resource(path string) (importer.Resource, bool) {
	if path != trayPath {
		return importer.Resource{}, false
	}
	return h.one(), true
}
func (held) Failures() []importer.Resource                 { return nil }
func (held) Failure(string) (importer.Resource, bool)      { return importer.Resource{}, false }
func (held) Alias(string) (string, bool)                   { return "", false }
func (held) Defects() map[string]jsondoc.Fault             { return nil }
func (h held) Query(_, _ string) (importer.Resource, bool) { return h.query(), true }
func (h held) Queries() []importer.Resource                { return []importer.Resource{h.query()} }
func (h held) Probes() []importer.Probe {
	r := h.one()
	return []importer.Probe{{Target: trayPath, Answer: &r}}
}

func tray() *recorded.Tree { return recorded.New(held{trayBody, listBody}) }

func declared(at ...string) platform.Placement {
	return platform.Placement{Entries: map[string]platform.Place{
		"slot": {Type: platform.PlaceInteger, Min: 1, Max: 27, At: at},
		"rack": {Type: platform.PlaceString, Min: 1, Max: 4, At: []string{trayPath + "#/Oem/Rack"}},
	}}
}

func TestUnder(t *testing.T) {
	p, err := New(declared(trayPath+"/#/Oem/Slot"), map[string]string{"slot": "12", "rack": "R-12"})
	if err != nil {
		t.Fatal(err)
	}
	placed := p.Under(tray())
	s := placed.Store()
	want := strings.NewReplacer(`"Slot":8`, `"Slot":12`, "R1", "R-12").Replace(trayBody)
	one, _ := s.Resource(trayPath)
	bodies := map[string]string{"Resource": string(one.Body), "Resources": string(s.Resources()[0].Body),
		"Probes": string(s.Probes()[0].Answer.Body)}
	for r := range s.Lent() {
		bodies["Lent"] = string(r.Body)
	}
	for from, got := range bodies {
		if got != want {
			t.Errorf("%s gives %s, want %s", from, got, want)
		}
	}
	// The second member alone is the resource: another's slot, and the collection's, are their own.
	list := strings.Replace(listBody, `Tray\/","Oem":{"Slot":8}`, `Tray\/","Oem":{"Slot":12}`, 1)
	query, _ := s.Query(listPath, listQuery)
	for from, got := range map[string]string{"Query": string(query.Body), "Queries": string(s.Queries()[0].Body)} {
		if got != list {
			t.Errorf("%s gives %s, want %s", from, got, list)
		}
	}

	shown := func(p *Placement, t *recorded.Tree) (out []string) {
		for _, s := range p.Shown(t) {
			from := " captured"
			if s.Given {
				from = " given"
			}
			out = append(out, s.Name+" "+string(s.Value)+from)
		}
		return out
	}
	if got, want := shown(p, placed), []string{`rack "R-12" given`, "slot 12 given"}; !slices.Equal(got, want) {
		t.Errorf("shows %q, want %q", got, want)
	}
	if p, err = New(declared(trayPath+"#/Oem/Slot"), nil); err != nil {
		t.Fatal(err)
	}
	if got, want := shown(p, p.Under(tray())), []string{`rack "R1" captured`, "slot 8 captured"}; !slices.Equal(got, want) {
		t.Errorf("with none given, shows %q, want %q", got, want)
	}
}

// A link that ends in a slash is of the resource too, in a body that has the path in no other form.
func TestUnderSlashedLink(t *testing.T) {
	const slashed = `{"Members":[{"@odata.id":"` + trayPath + `/","Oem":{"Slot":8}}]}`
	p, err := New(declared(trayPath+"#/Oem/Slot"), map[string]string{"slot": "12"})
	if err != nil {
		t.Fatal(err)
	}
	query, _ := p.Under(recorded.New(held{trayBody, slashed})).Store().Query(listPath, listQuery)
	if want := strings.Replace(slashed, "8", "12", 1); string(query.Body) != want {
		t.Errorf("Query gives %s, want %s", query.Body, want)
	}
}

func TestNew(t *testing.T) {
	for _, c := range []struct{ name, value, want string }{
		{"row", "1", "the node's platform declares no such place"},
		{"slot", "28", "the place takes an integer from 1 to 27"},
		{"rack", "R-123", "the place takes 1 to 4 characters of printable ASCII, none of them a comma"},
		{"rack", "R1,b", "the place takes 1 to 4 characters of printable ASCII, none of them a comma"},
	} {
		_, err := New(declared(trayPath+"#/Oem/Slot"), map[string]string{c.name: c.value})
		if e, ok := errors.AsType[*ValueError](err); !ok || e.Name != c.name || e.Error() != c.want {
			t.Errorf("%s=%s: %v, want %q", c.name, c.value, err, c.want)
		}
	}
}

// Two places show one value where they mean the same, however each writes it.
func TestProveMeaning(t *testing.T) {
	const at, other = trayPath + "#/A", trayPath + "#/B"
	for _, c := range []struct {
		as   platform.PlaceType
		a, b string
		want error
	}{
		{platform.PlaceString, `"R\u002f1"`, `"R\/1"`, nil},
		{platform.PlaceString, `"R/1"`, `"R\\/1"`, ErrValue},
		{platform.PlaceString, `"R1"`, `"r1"`, ErrValue},
		{platform.PlaceInteger, `0`, `-0`, nil},
		{platform.PlaceInteger, `1`, `-1`, ErrValue},
	} {
		p := platform.Placement{Entries: map[string]platform.Place{"x": {Type: c.as, Min: 0, Max: 9, At: []string{at, other}}}}
		tree := recorded.New(held{`{"A":` + c.a + `,"B":` + c.b + `}`, listBody})
		if err := Prove(p, tree, false, func(_, _ string) bool { return false }); !errors.Is(err, c.want) {
			t.Errorf("%s beside %s: %v, want %v", c.a, c.b, err, c.want)
		}
	}
}

// What a capture shows is held to the type alone: a text that no start could give is served as captured.
func TestProveCapturedText(t *testing.T) {
	const captured = `"Row 3, rack 2"`
	tree := recorded.New(held{strings.Replace(trayBody, `"R1"`, captured, 1), listBody})
	p := declared(trayPath + "#/Oem/Slot")
	if err := Prove(p, tree, false, func(_, _ string) bool { return false }); err != nil {
		t.Errorf("Prove = %v, want the captured rack taken", err)
	}
	none, err := New(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := none.Shown(tree); len(got) != 2 || string(got[0].Value) != captured {
		t.Errorf("shows %+v, want the rack %s", got, captured)
	}
}

func TestProve(t *testing.T) {
	bound := func(_, pointer string) bool { return pointer == "/Tail/0" }
	const slot = trayPath + "#/Oem/Slot"
	for _, c := range []struct {
		name    string
		at      []string
		partial bool
		index   int
		want    error
	}{
		{"every place with the one value", []string{slot, trayPath + "/#/Oem/Slot"}, false, 0, nil},
		{"a path the capture lacks", []string{slot, "/redfish/v1/Else#/Slot"}, false, 1, ErrAbsent},
		{"one it lacks as a controller is dark", []string{slot, "/redfish/v1/Else#/Slot"}, true, 0, nil},
		{"a pointer the resource lacks", []string{trayPath + "#/Oem/Row"}, true, 0, ErrAbsent},
		{"a string where an integer is stated", []string{trayPath + "#/Oem/Rack"}, false, 0, ErrType},
		{"a number that is no integer", []string{trayPath + "#/Oem/Rate"}, false, 0, ErrType},
		{"an index beside a slot", []string{slot, trayPath + "#/Oem/Index"}, false, 1, ErrValue},
		{"one the machine writes", []string{slot, trayPath + "#/Tail/0"}, false, 1, ErrBound},
	} {
		err := Prove(declared(c.at...), tray(), c.partial, bound)
		at, _ := errors.AsType[*PointerError](err)
		if !errors.Is(err, c.want) || c.want != nil && (at.Name != "slot" || at.At != c.index) {
			t.Errorf("%s: %v, want %v at %d", c.name, err, c.want, c.index)
		}
	}
}
