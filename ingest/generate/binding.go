// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/rfbody"
	"github.com/sineferro/tyto/machine"
)

// Form is how a row writes its value, in the words a stated row's form and a binding file hold. It is
// profile.Number as those files spell it, with BySurface for the number form the profile gives the row's surface.
type Form string

const (
	BySurface  Form = "surface"     // by the number form the family profile gives the row's surface
	AsCaptured Form = "as-captured" // keeping the captured literal's JSON type and count of decimals
	Shortest   Form = "shortest"    // in the fewest digits, an integral value as an integer
	IntString  Form = "int-string"  // as a string of an integer
)

// Transform is what a stated row does to its source's value before writing it.
type Transform string

// Floor takes the greatest integer not above the value.
const Floor Transform = "floor"

// Row binds one place of a captured body to the machine value of a quantity.
type Row struct {
	Path, Pointer string
	Controller    string // the controller that answers the place's body
	Rule          Placement
	Source        Source          // the machine key of the value shown, or the component whose presence it shows
	Surface       profile.Surface // the place's surface; none for a stated row
	Form          Form
	Transform     Transform
	At, Held      string // a report entry's captured Timestamp and value, and empty elsewhere
	Kind          Kind   // what its quantity is; a stated row bound where no quantity is, as its literal reads
	Apart         bool   // the place was captured reading another value than its quantity's first place
}

// Place is the row's place, path#pointer.
func (r Row) Place() string { return r.Path + "#" + r.Pointer }

// Binding is a capture's binding: its generated rows and its stated rows, the alias table they came from and the
// initial state read from it.
type Binding struct {
	// Rows are by place: every generated row, each in place of which a stated row stands at its place, and the
	// stated rows at places nothing was generated for, each of the kind of the quantity it names, else of the kind
	// its literal reads.
	Rows []Row
	// Overridden are the generated rows stated rows replaced, as inferred.
	Overridden []Row
	Table      Table
	// State is each quantity's value at its authoritative alias, by machine key: a gauge, counter or discrete
	// reading only where it is decimal text; and each region or setting a stated row binds, as captured at its place.
	// A component's presence holds none: the machine's absent fault says it.
	State   map[machine.Key]string
	keys    map[string]Source        // each quantity's machine key, by ID
	every   map[string]time.Duration // each metric report's interval, by path, where its definition gives one
	entries []entry                  // the firmware entries Firmware may bind
	// readings are what State was read from, as captured, in the order it was read; held are the values of report entries, by
	// place, that a node shows in place of the captured ones.
	readings []reading
	held     map[string]string
}

// reading is one place of a body that gives a machine key its value.
type reading struct {
	key           machine.Key
	path, pointer string
	text          string
	decimal       bool // the key holds it only where it is decimal text
	index         int  // the stated row that a refusal of it names, or one of those below
}

// The index of a reading that no stated row is at.
const (
	firmwareRow = -1 // a firmware entry's
	unstatedRow = -2 // a quantity's, which a row elsewhere may name
)

// Generate binds rs: a row for each place of each quantity of its alias table, and over them the stated rows, each
// expanded to the captured places it matches. A quantity's machine key is its authoritative place's, or the name a
// stated row gives that place, which every other place of it then shows; one name stands for several quantities
// only where every row naming them but one is marked shared, and their values agree. Stated text that gives a key
// two values is refused. A stated row at a generated row's place stands in its place, with its
// surface, stamp and, where it states none, its form. The family's aliases say where its sensors give their numbers.
func Generate(rs []Resource, stated []platform.StatedRow, aliases profile.Aliases) (Binding, error) {
	over, err := expand(rs, stated)
	if err != nil {
		return Binding{}, err
	}
	b := Binding{Table: Aliases(rs, aliases), State: map[machine.Key]string{}, keys: map[string]Source{}, every: intervals(rs),
		entries: entries(rs)}
	unmarked := map[Source]int{} // by name, the rows naming a quantity's authoritative place that are not marked shared
	for _, q := range b.Table.Quantities {
		key, index := sourceOf(machine.Quantity(q.ID())), unstatedRow
		s, ok := over[q.ID()]
		if ok {
			index = s.index
		}
		if ok && s.Source != key {
			if !s.shared {
				unmarked[s.Source]++
			}
			if unmarked[s.Source] > 1 {
				return Binding{}, rowErr(s.index, ErrQuantity)
			}
			key = s.Source
		}
		b.keys[q.ID()] = key
		k, isKey := key.Key()
		if !isKey {
			continue
		}
		if err := b.read(reading{key: k, path: q.Places[0].Path, pointer: q.Places[0].Pointer, text: q.Value,
			decimal: measured(q.Kind), index: index}); err != nil {
			return Binding{}, err
		}
	}
	controllers := map[string]string{}
	for _, r := range rs {
		controllers[r.Path] = r.Controller
	}
	for _, q := range b.Table.Quantities {
		for _, p := range q.Places {
			r := Row{Path: p.Path, Pointer: p.Pointer, Controller: controllers[p.Path], Rule: p.Rule,
				Source: sourceOf(machine.Quantity(q.ID())), Surface: p.Surface, Form: BySurface, At: p.At, Held: p.Held,
				Kind: q.Kind, Apart: p.Apart}
			if p.Surface == 0 {
				r.Form = AsCaptured
			}
			s, ok := over[r.Place()]
			if !ok {
				r.Source = b.keys[q.ID()]
				b.Rows = append(b.Rows, r)
				continue
			}
			b.Overridden = append(b.Overridden, r)
			s.Surface, s.At, s.Held, s.Form, s.Kind = r.Surface, r.At, r.Held, cmp.Or(s.Form, r.Form), r.Kind
			b.Rows = append(b.Rows, s.Row)
			delete(over, r.Place())
		}
	}
	kinds := map[Source]Kind{}
	for _, q := range b.Table.Quantities {
		kinds[b.keys[q.ID()]] = q.Kind
	}
	for _, place := range slices.Sorted(maps.Keys(over)) {
		s := over[place]
		s.Form = cmp.Or(s.Form, AsCaptured)
		s.Kind = cmp.Or(kinds[s.Source], map[byte]Kind{'"': Enum, 't': Bool, 'f': Bool}[s.lit.kind], Gauge)
		if k, isKey := s.Source.Key(); isKey && k.Class() != machine.QuantityKey && s.lit.kind != 'n' {
			if err := b.read(reading{key: k, path: s.Path, pointer: s.Pointer, text: s.lit.text, index: s.index}); err != nil {
				return Binding{}, err
			}
		}
		b.Rows = append(b.Rows, s.Row)
	}
	b.sort()
	return b, nil
}

// sort puts the rows in order of their places.
func (b *Binding) sort() {
	for _, rows := range [][]Row{b.Rows, b.Overridden} {
		slices.SortFunc(rows, func(x, y Row) int {
			return cmp.Or(strings.Compare(x.Path, y.Path), strings.Compare(x.Pointer, y.Pointer))
		})
	}
}

// read takes x into the state and keeps it as one of the readings.
func (b *Binding) read(x reading) error {
	b.readings = append(b.readings, x)
	return b.set(x)
}

// set gives x's key its value, unless the machine cannot hold it; no two readings give a key two values.
func (b *Binding) set(x reading) error {
	if x.decimal && !platform.Decimal.MatchString(x.text) {
		return nil
	}
	refused := func(err error) error {
		index := x.index
		if index == unstatedRow {
			// The row at fault is the one that gave the key its other value.
			if i := slices.IndexFunc(b.readings, func(r reading) bool { return r.key == x.key && r.index >= 0 }); i >= 0 {
				index = b.readings[i].index
			}
		}
		switch index {
		case firmwareRow:
			return fmt.Errorf("generate: a firmware row %w", err)
		case unstatedRow:
			return fmt.Errorf("generate: a captured reading %w", err)
		}
		return rowErr(index, err)
	}
	value, err := controller.MachineWord(x.key, x.text)
	if err != nil {
		return refused(ErrWord)
	}
	if was, set := b.State[x.key]; set && was != value {
		return refused(ErrQuantity)
	}
	b.State[x.key] = value
	return nil
}

// measured says whether a quantity of kind k is a measure or a state number, which the machine holds only as decimal text.
func measured(k Kind) bool { return k != Enum && k != Bool && k != Duration }

// with is b for a node that serves the bodies own in place of the captured ones of their paths: State and what Entries
// holds are as they show them, and the rest is b's own, shared. Which places show one quantity stays as the capture says,
// for a node's identity changes no more than texts.
func (b Binding) with(own []Resource) (Binding, error) {
	want := map[string]map[string]bool{}
	for _, r := range own {
		want[r.Path] = map[string]bool{}
	}
	for _, x := range b.readings {
		if w := want[x.path]; w != nil {
			w[x.pointer] = true
		}
	}
	for _, r := range b.Rows {
		if w := want[r.Path]; w != nil && r.Surface == profile.Report {
			w[r.Pointer] = true
		}
	}
	texts := map[string]map[string]literal{}
	for _, r := range own {
		if len(want[r.Path]) == 0 {
			continue
		}
		if bd, ok := read(r, want[r.Path]); ok {
			texts[r.Path] = bd.at
		}
	}
	next := b
	next.State, next.held = make(map[machine.Key]string, len(b.State)), map[string]string{}
	for _, x := range b.readings {
		if lit, ok := texts[x.path][x.pointer]; ok {
			x.text = lit.text
		}
		if err := next.set(x); err != nil {
			return Binding{}, err
		}
	}
	for _, r := range b.Rows {
		if lit, ok := texts[r.Path][r.Pointer]; ok && r.Surface == profile.Report && lit.text != r.Held {
			next.held[r.Place()] = lit.text
		}
	}
	return next, nil
}

// Entries are the metric report entries the rows show whose quantities have a value: each named by its place, of
// the quantity its row shows, refreshed on its report definition's interval, or every second where the definition
// gives none, in the phase of its captured Timestamp, and holding its captured value where its quantity can hold it.
func (b Binding) Entries() []controller.Entry {
	var out []controller.Entry
	for _, r := range b.Rows {
		k, isKey := r.Source.Key()
		_, held := b.State[k]
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if r.Surface != profile.Report || !isKey || k.Class() != machine.QuantityKey || !held || err != nil {
			continue
		}
		e := controller.Entry{ID: r.Place(), Of: k.Name(), Every: cmp.Or(b.every[r.Path], time.Second), Captured: at}
		shown := r.Held
		if own, ok := b.held[r.Place()]; ok {
			shown = own
		}
		word, err := controller.MachineWord(k, shown)
		if err == nil && (!measured(r.Kind) || platform.Decimal.MatchString(shown)) {
			e.Held = machine.Value{Text: word, Validity: machine.Valid}
		}
		out = append(out, e)
	}
	return out
}

// Bind is the binding as a controller writes it: the rows by path as Bounds gives them, each body tagged by the
// rule p gives the controller owner names as answering the path.
func (b Binding) Bind(p profile.Profile, owner func(path string) string) controller.Binding {
	at := b.Bounds(p)
	drops := false
	var apart map[machine.Key]string
	for _, bs := range at {
		drops = drops || slices.ContainsFunc(bs, func(x controller.BoundProperty) bool {
			return x.Invalid.Resource == profile.Dropped || x.Invalid.Resource == profile.Unlisted
		})
		for _, x := range bs {
			if x.Apart {
				if apart == nil {
					apart = map[machine.Key]string{}
				}
				apart[x.Key] = b.State[x.Key]
			}
		}
	}
	return controller.Binding{At: func(path string) []controller.BoundProperty { return at[path] }, Drops: drops, Apart: apart,
		ETag: func(path string) profile.ETag { return Bodies(p, owner(path)).ETag.V }}
}

// Bodies are the body rules p gives the controller c: the exposing controller's own, which "" names too, or those
// of the relay of c.
func Bodies(p profile.Profile, c string) profile.Bodies {
	if c == "" || c == string(answerer.BMC) {
		return p.Bodies
	}
	return p.Relays[c].Bodies
}

// intervals are the metric reports' intervals by path: each report's definition's RecurrenceInterval, where it
// names a definition that gives one in whole seconds.
func intervals(rs []Resource) map[string]time.Duration {
	bodies := map[string][]byte{}
	for _, r := range rs {
		bodies[r.Path] = r.Body
	}
	out := map[string]time.Duration{}
	for _, r := range rs {
		if !mayHold(r.Body, "#MetricReport.") {
			continue
		}
		f, err := rfbody.Fields(r.Body, "/@odata.type", "/MetricReportDefinition/@odata.id")
		typ, def := f["/@odata.type"], f["/MetricReportDefinition/@odata.id"]
		if err != nil || !typ.IsText || !strings.HasPrefix(typ.Text, "#MetricReport.") || !def.IsText {
			continue
		}
		g, err := rfbody.Fields(bodies[linked(bodies, def.Text)], "/Schedule/RecurrenceInterval")
		if every, ok := seconds(g["/Schedule/RecurrenceInterval"].Text); err == nil && ok {
			out[r.Path] = every
		}
	}
	return out
}

// mayHold says whether a string of the JSON body may hold text, of ASCII and no slash, quote or backslash: it does only as
// written or behind a \u escape. It spares the bodies of every other type a walk.
func mayHold(body []byte, text string) bool {
	return bytes.Contains(body, []byte(text)) || bytes.Contains(body, []byte(`\u`))
}

// maxInterval bounds an interval, well within what a duration holds.
const maxInterval = 1 << 31 // seconds

// seconds is an ISO 8601 duration of days, hours, minutes and whole seconds, and whether d is one, positive and
// within maxInterval.
func seconds(d string) (time.Duration, bool) {
	m := interval.FindStringSubmatch(d)
	if m == nil {
		return 0, false
	}
	var total int64
	for i, unit := range []int64{86400, 3600, 60, 1} {
		if m[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i+1])
		if err != nil || n > 1<<20 {
			return 0, false
		}
		total += int64(n) * unit
	}
	return time.Duration(total) * time.Second, total > 0 && total <= maxInterval
}

var interval = regexp.MustCompile(`^P(?:([0-9]+)D)?(?:T(?:([0-9]+)H)?(?:([0-9]+)M)?(?:([0-9]+)S)?)?$`)

// Bounds are the rows by path as a controller writes them: each value in the number form p gives the surface of
// the row's controller, or the row's own, floored where it says so. A
// bool is written as one and an enum or a duration as a string; a member or a wildcard's value is listed while the
// component its row names is present. One no row ties to a component is always listed: the captures list members
// whose own state reads Absent, and the machine holds the presence of components alone. A reading the controller cannot take is
// written null where p says its controller does, outside the reports; a report entry is read as the controller
// refreshes it, its Timestamp beside it, in the entry forms p gives its controller.
func (b Binding) Bounds(p profile.Profile) map[string][]controller.BoundProperty {
	out := map[string][]controller.BoundProperty{}
	for _, r := range b.Rows {
		bodies := Bodies(p, r.Controller)
		n := map[Form]profile.Number{AsCaptured: profile.AsCaptured, Shortest: profile.Shortest,
			IntString: profile.IntString, BySurface: bodies.Numbers[r.Surface].V}[r.Form]
		x := controller.BoundProperty{Pointer: r.Pointer, Number: n, Floor: r.Transform == Floor}
		if part, ok := r.Source.Part(); ok {
			x.Part = part
		} else {
			x.Key, _ = r.Source.Key()
		}
		switch {
		case r.Rule == MemberRule || r.Rule == WildcardRule:
			x.Kind = controller.Member
		case r.Kind == Bool:
			x.Kind = controller.Bool
		case r.Kind == Enum || r.Kind == Duration:
			x.Kind = controller.Text
		}
		x.Null = x.Kind == controller.Number && r.Surface != profile.Report && bodies.UnreadNull.V
		x.Invalid = bodies.Invalid[r.Surface].V // a family states none for the reports, whose entries have forms of their own
		x.Apart = r.Apart && x.Key != ""
		if r.Surface == profile.Report && r.At != "" {
			x.Entry, x.Stamp = r.Place(), r.Pointer[:strings.LastIndexByte(r.Pointer, '/')]+"/Timestamp"
			x.Forms = bodies.Report.V
		}
		out[r.Path] = append(out[r.Path], x)
	}
	return out
}
