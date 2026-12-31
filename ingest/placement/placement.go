// SPDX-License-Identifier: BSD-3-Clause

// Package placement serves a capture as a machine that stands elsewhere: at each place that its platform declares, the value
// that a start gave in place of the captured one. The values are a view over the captured bodies, as a node's own identity is,
// so no state of the machine holds them: what a node restores or restarts from never moves it.
package placement

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"

	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/ingest/recorded"
)

// ValueError is a value given for a place that the platform does not have, where Place is nil, or that the place cannot take.
type ValueError struct {
	Name  string
	Place *platform.Place
}

func (e *ValueError) Error() string {
	switch {
	case e.Place == nil:
		return "the node's platform declares no such place"
	case e.Place.Type == platform.PlaceString:
		return fmt.Sprintf("the place takes %d to %d characters of printable ASCII, none of them a comma", e.Place.Min,
			e.Place.Max)
	}
	return fmt.Sprintf("the place takes an integer from %d to %d", e.Place.Min, e.Place.Max)
}

// PointerError is one of the places that show a value, by its index in the tree's list, that the capture does not bear out.
type PointerError struct {
	Name string
	At   int
	Err  error
}

func (e *PointerError) Error() string {
	return fmt.Sprintf("placement.yaml: /entries/%s/at/%d: %v", e.Name, e.At, e.Err)
}

func (e *PointerError) Unwrap() error { return e.Err }

// Why the capture does not bear out a place.
var (
	ErrAbsent = errors.New("a place the capture does not hold")
	ErrType   = errors.New("a place where the capture holds no value of the type")
	ErrValue  = errors.New("a place where the capture holds another value than at the first")
	ErrBound  = errors.New("a place whose value the machine writes")
)

// Shown is what a node shows at a place: the value, and whether a start gave it.
type Shown struct {
	Name  string
	Value json.RawMessage
	Given bool
}

// Placement is a platform's places with the values that a start gave.
type Placement struct {
	places map[string]platform.Place
	given  map[string][]byte // as JSON
}

// New is the places that p declares with the values given, by name. It refuses, with a *ValueError, a name that p lacks and a
// value that its place cannot take.
func New(p platform.Placement, given map[string]string) (*Placement, error) {
	out := &Placement{places: p.Entries, given: map[string][]byte{}}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		place, ok := p.Entries[name]
		if !ok {
			return nil, &ValueError{Name: name}
		}
		if out.given[name], ok = place.Value(given[name]); !ok {
			return nil, &ValueError{Name: name, Place: &place}
		}
	}
	return out, nil
}

// Prove holds each place that p declares to the capture t: every one of its pointers is there, with a value of its type, and
// all of them with the same one, however each writes it. bound says whether the machine writes a place of a path, which no
// view can then hold. Where partial, a controller did not answer in the capture, and what it holds nothing of is let go.
func Prove(p platform.Placement, t *recorded.Tree, partial bool, bound func(path, pointer string) bool) error {
	for _, name := range slices.Sorted(maps.Keys(p.Entries)) {
		place := p.Entries[name]
		var first any
		for i := range place.At {
			refused := func(err error) error { return &PointerError{name, i, err} }
			path, pointer := platform.PlaceOf(&place.At[i])
			res, ok := t.Store().Resource(t.Kept(path))
			if !ok && partial {
				continue
			}
			literal, held := valueAt(res, pointer)
			v, typed := meaning(place.Type, literal)
			switch {
			case !ok || !held:
				return refused(ErrAbsent)
			case !typed:
				return refused(ErrType)
			case bound(t.Kept(path), pointer):
				return refused(ErrBound)
			case first != nil && first != v:
				return refused(ErrValue)
			}
			first = v
		}
	}
	return nil
}

// valueAt is the literal at a pointer of a resource, not held where the resource is none or its body is a defect.
func valueAt(r importer.Resource, pointer string) ([]byte, bool) {
	if r.Defect != "" {
		return nil, false
	}
	at, err := jsondoc.Locate(r.Body, pointer)
	if err != nil {
		return nil, false
	}
	return r.Body[at.Start:at.End], true
}

// meaning is the string or the int64 that a literal writes, and whether it is one of the type.
func meaning(as platform.PlaceType, literal []byte) (any, bool) {
	if as == platform.PlaceString {
		var s *string
		if json.Unmarshal(literal, &s) != nil || s == nil {
			return nil, false
		}
		return *s, true
	}
	n, err := strconv.ParseInt(string(literal), 10, 64)
	return n, err == nil
}

// Shown is what a node shows that serves t, by name: the value given, or else the captured one. A place that t holds nothing
// of is left out.
func (p *Placement) Shown(t *recorded.Tree) []Shown {
	var out []Shown
	for _, name := range slices.Sorted(maps.Keys(p.places)) {
		for i := range p.places[name].At {
			path, pointer := platform.PlaceOf(&p.places[name].At[i])
			if res, ok := t.Store().Resource(t.Kept(path)); ok {
				if v, held := valueAt(res, pointer); held {
					out = append(out, Shown{Name: name, Value: slices.Clone(v), Given: p.given[name] != nil})
					break
				}
			}
		}
	}
	return out
}

// Under is t with the values given at their places, in each resource and wherever another answer holds that resource whole or
// in part, as an expand does; t itself where none was given.
func (p *Placement) Under(t *recorded.Tree) *recorded.Tree {
	if len(p.given) == 0 {
		return t
	}
	by := map[string][]written{}
	for name, value := range p.given {
		for i := range p.places[name].At {
			path, pointer := platform.PlaceOf(&p.places[name].At[i])
			path = trimmed(t.Kept(path))
			by[path] = append(by[path], written{pointer, value})
		}
	}
	return under(t, by)
}

// Value is a JSON value for a place.
type Value struct {
	Path, Pointer string
	JSON          []byte
}

// Written is t with the values given, but for one of a place that holds nothing.
func Written(t *recorded.Tree, values ...Value) *recorded.Tree {
	by := map[string][]written{}
	for _, v := range values {
		path := trimmed(t.Kept(v.Path))
		by[path] = append(by[path], written{v.Pointer, v.JSON})
	}
	return under(t, by)
}

func under(t *recorded.Tree, by map[string][]written) *recorded.Tree {
	v := &view{Store: t.Store(), by: by}
	for path := range v.by {
		v.ends = append(v.ends, []byte(path+`"`), []byte(path+`/"`))
	}
	return t.Under(v)
}

// written is a value at a pointer of a resource.
type written struct {
	pointer string
	value   []byte
}

// view is a store whose bodies hold the values given.
type view struct {
	recorded.Store
	by   map[string][]written // by the resource's path, without a trailing slash
	ends [][]byte             // each of those paths as a body's link closes on it
}

func trimmed(path string) string { return strings.TrimSuffix(path, "/") }

// maxScalars bounds the values of a body that is looked through for a resource it holds: a body of more is served with only
// its own places written.
const maxScalars = 1 << 20

// set is r with the values given in its body, which is copied where one is.
func (v *view) set(r importer.Resource) importer.Resource {
	if r.Defect != "" || len(r.Body) == 0 {
		return r
	}
	at := map[string][]byte{} // the value by the pointer in this body
	add := func(prefix, path string) {
		for _, w := range v.by[trimmed(path)] {
			at[prefix+w.pointer] = w.value
		}
	}
	add("", r.Path)
	if v.names(r.Body) {
		_ = jsondoc.VisitTrusted(r.Body, maxScalars, func(pointer []byte, kind byte, s jsondoc.Span) error {
			var path string
			if in, ok := bytes.CutSuffix(pointer, []byte("/@odata.id")); ok && kind == '"' &&
				json.Unmarshal(r.Body[s.Start:s.End], &path) == nil {
				add(string(in), path)
			}
			return nil
		})
	}
	if len(at) == 0 {
		return r
	}
	pointers := slices.Collect(maps.Keys(at))
	as := make([]redfish.Address, len(pointers))
	for i, p := range pointers {
		as[i].Pointer = p
	}
	spans, found, err := redfish.LocateAddresses(r.Body, as)
	if err != nil {
		return r
	}
	order := make([]int, 0, len(as))
	for i := range as {
		if found[i] {
			order = append(order, i)
		}
	}
	slices.SortFunc(order, func(a, b int) int { return spans[a].Start - spans[b].Start })
	var out []byte
	last := 0
	for _, i := range order {
		out = append(append(out, r.Body[last:spans[i].Start]...), at[pointers[i]]...)
		last = spans[i].End
	}
	r.Body = append(out, r.Body[last:]...)
	return r
}

// names says whether body may link one of the resources: it closes a string on its path, or escapes its slashes.
func (v *view) names(body []byte) bool {
	return bytes.Contains(body, []byte(`\/`)) ||
		slices.ContainsFunc(v.ends, func(end []byte) bool { return bytes.Contains(body, end) })
}

func (v *view) all(rs []importer.Resource) []importer.Resource {
	for i := range rs {
		rs[i] = v.set(rs[i])
	}
	return rs
}

func (v *view) Resources() []importer.Resource { return v.all(v.Store.Resources()) }

func (v *view) Queries() []importer.Resource { return v.all(v.Store.Queries()) }

func (v *view) Lent() iter.Seq[importer.Resource] {
	return func(yield func(importer.Resource) bool) {
		for r := range v.Store.Lent() {
			if !yield(v.set(r)) {
				return
			}
		}
	}
}

func (v *view) Resource(path string) (importer.Resource, bool) {
	r, ok := v.Store.Resource(path)
	return v.set(r), ok
}

func (v *view) Query(path, query string) (importer.Resource, bool) {
	r, ok := v.Store.Query(path, query)
	return v.set(r), ok
}

func (v *view) Probes() []importer.Probe {
	ps := v.Store.Probes()
	for i := range ps {
		if ps[i].Answer != nil {
			*ps[i].Answer = v.set(*ps[i].Answer)
		}
	}
	return ps
}
