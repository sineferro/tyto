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

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/binding"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// Binding is a capture's binding: its generated rows and its stated rows, the alias table they came from and the
// initial state read from it.
type Binding struct {
	// Rows are by place: every generated row, each in place of which a stated row stands at its place, and the
	// stated rows at places nothing was generated for, each of the kind of the quantity it names, else of the kind
	// its literal reads.
	Rows []quantity.Row
	// Overridden are the generated rows stated rows replaced, as inferred.
	Overridden []quantity.Row
	Table      quantity.Table
	// State is each quantity's value at its authoritative alias, by machine key: a gauge, counter or discrete
	// reading only where it is decimal text; and each region or setting a stated row binds, as captured at its place.
	// A component's presence holds none: the machine's absent fault says it.
	State   map[statekey.Key]string
	keys    map[string]quantity.Source // each quantity's machine key, by ID
	every   map[string]time.Duration   // each metric report's interval, by path, where its definition gives one
	entries []entry                    // the firmware entries Firmware may bind
	// readings are what State was read from, as captured, in the order it was read; held are the values of report entries, by
	// place, that a node shows in place of the captured ones.
	readings []reading
	held     map[string]string
	sensors  []sensor                      // limit.go
	unstaged map[statekey.Key]statekey.Key // the active value of each choice, by its staged one
	stated   map[string]platform.StatedRow // the stated row at each place
}

// reading is one place of a body that gives a machine key its value.
type reading struct {
	key           statekey.Key
	path, pointer string
	text          string
	decimal       bool              // the key holds it only where it is decimal text
	index         int               // the stated row that a refusal of it names, or one of those below
	words         map[string]string // what the row shows for words of the machine in place of those shown elsewhere
}

// The index of a reading that no stated row is at.
const (
	firmwareRow = -1 // a firmware entry's
	unstatedRow = -2 // a quantity's, which a row elsewhere may name
	choiceRow   = -3 // that of a place of a controller's choices
)

// Generate binds rs: a row for each place of each quantity of its alias table, and over them the stated rows, each
// expanded to the captured places it matches. A quantity's machine key is its authoritative place's, or the name a
// stated row gives that place, which every other place of it then shows; one name stands for several quantities
// only where every row naming them but one is marked shared, and their values agree. Stated text that gives a key
// two values is refused. A stated row at a generated row's place stands in its place, with its
// surface, stamp and, where it states none, its form. The family's aliases say where its sensors give their numbers.
func Generate(rs []quantity.Resource, stated []platform.StatedRow, aliases profile.Aliases) (Binding, error) {
	over, err := quantity.Expand(rs, stated)
	if err != nil {
		return Binding{}, err
	}
	b := Binding{Table: quantity.Aliases(rs, aliases), State: map[statekey.Key]string{}, keys: map[string]quantity.Source{},
		every: intervals(rs), entries: entries(rs), stated: map[string]platform.StatedRow{}}
	for at, s := range over {
		b.stated[at] = stated[s.Index]
	}
	unmarked := map[quantity.Source]int{} // by name, the rows naming a quantity's authoritative place that are not marked shared
	for _, q := range b.Table.Quantities {
		key, index := quantity.SourceOf(statekey.Quantity(q.ID())), unstatedRow
		s, ok := over[q.ID()]
		if ok {
			index = s.Index
		}
		if ok && s.Source != key {
			if !s.Shared {
				unmarked[s.Source]++
			}
			if unmarked[s.Source] > 1 {
				return Binding{}, &quantity.RowError{Index: s.Index, Err: quantity.ErrQuantity}
			}
			key = s.Source
		}
		b.keys[q.ID()] = key
		k, isKey := key.Key()
		if !isKey {
			continue
		}
		if err := b.read(reading{key: k, path: q.Places[0].Path, pointer: q.Places[0].Pointer, text: q.Value,
			decimal: measured(q.Kind), index: index, words: b.stated[q.ID()].Words}); err != nil {
			return Binding{}, err
		}
	}
	controllers := map[string]string{}
	for _, r := range rs {
		controllers[r.Path] = r.Controller
	}
	for _, q := range b.Table.Quantities {
		for _, p := range q.Places {
			r := quantity.Row{Path: p.Path, Pointer: p.Pointer, Controller: controllers[p.Path], Rule: p.Rule,
				Source: quantity.SourceOf(statekey.Quantity(q.ID())), Surface: p.Surface, Form: quantity.BySurface,
				At: p.At, Held: p.Held, Kind: q.Kind, Apart: p.Apart}
			if p.Surface == 0 {
				r.Form = binding.AsCaptured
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
	kinds := map[quantity.Source]quantity.Kind{}
	for _, q := range b.Table.Quantities {
		kinds[b.keys[q.ID()]] = q.Kind
	}
	for _, place := range slices.Sorted(maps.Keys(over)) {
		s := over[place]
		s.Form = cmp.Or(s.Form, binding.AsCaptured)
		s.Kind = cmp.Or(kinds[s.Source],
			map[byte]quantity.Kind{'"': quantity.Enum, 't': quantity.Bool, 'f': quantity.Bool}[s.Captured.Kind], quantity.Gauge)
		// Whether a computer is halted the machine finds as it starts, whatever its capture shows.
		k, isKey := s.Source.Key()
		if part, _, _ := k.Identity(); isKey && (k.Class() != statekey.QuantityKey || part != "") && !halt(k) &&
			s.Captured.Kind != 'n' {
			x := reading{key: k, path: s.Path, pointer: s.Pointer, text: s.Captured.Text, index: s.Index,
				words: b.stated[place].Words}
			if err := b.read(x); err != nil {
				return Binding{}, err
			}
		}
		b.Rows = append(b.Rows, s.Row)
	}
	b.sort()
	return b, nil
}

// halt says whether k holds what keeps a computer from running.
func halt(k statekey.Key) bool {
	return k.Class() == statekey.RegionKey && k.Name() == statekey.Halted
}

// SharedBy is the key that has the number of k's rows in place of k, which holds none, as the capture has one number for both.
func (b Binding) SharedBy(k statekey.Key) (statekey.Key, bool) {
	for _, r := range b.Rows {
		if r.Source != quantity.SourceOf(k) {
			continue
		}
		for _, was := range b.Overridden {
			if q, _ := was.Source.Key(); was.Place() == r.Place() {
				return b.keys[q.Name()].Key()
			}
		}
	}
	return "", false
}

// Unstaged is the key of the active value of the choice that k holds the staged value of, which a row of k shows while nothing
// is staged; "" for any other key.
func (b *Binding) Unstaged(k statekey.Key) statekey.Key { return b.unstaged[k] }

// sort puts the rows in order of their places.
func (b *Binding) sort() {
	for _, rows := range [][]quantity.Row{b.Rows, b.Overridden} {
		slices.SortFunc(rows, func(x, y quantity.Row) int {
			return cmp.Or(strings.Compare(x.Path, y.Path), strings.Compare(x.Pointer, y.Pointer))
		})
	}
}

// read takes x into the state and keeps it as one of the readings.
func (b *Binding) read(x reading) error {
	b.readings = append(b.readings, x)
	return b.set(x)
}

// set gives x's key its value, unless the machine cannot hold it; no two readings give a key two values, and one number in two
// notations is one, which the key has as it was read first.
func (b *Binding) set(x reading) error {
	if x.decimal && !platform.Decimal.MatchString(x.text) {
		return nil
	}
	value, err := x.word()
	if err != nil {
		return b.refused(x, quantity.ErrWord)
	}
	if _, f, _ := x.key.Identity(); f == statekey.SerialKind || f == statekey.PartNumberKind {
		value = strings.Trim(value, " ") // as a place may pad it with to a width
	}
	if was, set := b.State[x.key]; set {
		if machine.WrittenAs(x.key, was, value) != was {
			return b.refused(x, quantity.ErrQuantity)
		}
		return nil
	}
	b.State[x.key] = value
	return nil
}

// refused is err as the refusal of x: of its stated row, or of what it is a reading of.
func (b *Binding) refused(x reading, err error) error {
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
	case choiceRow:
		return fmt.Errorf("generate: a place of a choice %w", err)
	}
	return &quantity.RowError{Index: index, Err: err}
}

// word is the machine's word for x's text, by the words of its row where it has any.
func (x reading) word() (string, error) {
	if x.words == nil {
		return statekey.MachineWord(x.key, x.text)
	}
	states := statekey.States(x.key)
	if states == nil { // a choice, whose own values Choosing holds what is read to
		states = append(slices.Collect(maps.Keys(x.words)), x.text)
	}
	for _, w := range states {
		text, ok := x.words[w]
		if !ok {
			text = statekey.Rendered(x.key, w)
		}
		if text == x.text {
			return w, nil
		}
	}
	return "", statekey.ErrWord
}

// measured says whether a quantity of kind k is a measure or a state number, which the machine holds only as decimal text.
func measured(k quantity.Kind) bool {
	return k != quantity.Enum && k != quantity.Bool && k != quantity.Duration
}

// with is b for a node that serves the bodies own in place of the captured ones of their paths: State and what Entries
// holds are as they show them, and the rest is b's own, shared. Which places show one quantity stays as the capture says,
// for a node's identity changes no more than texts.
func (b Binding) with(own []quantity.Resource) (Binding, error) {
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
	texts := map[string]map[string]quantity.Scalar{}
	for _, r := range own {
		if len(want[r.Path]) == 0 {
			continue
		}
		if at, ok := quantity.Scalars(r, want[r.Path]); ok {
			texts[r.Path] = at
		}
	}
	next := b
	next.State, next.held = make(map[statekey.Key]string, len(b.State)), map[string]string{}
	for _, x := range b.readings {
		if lit, ok := texts[x.path][x.pointer]; ok {
			x.text = lit.Text
		}
		if err := next.set(x); err != nil {
			return Binding{}, err
		}
	}
	for _, r := range b.Rows {
		if lit, ok := texts[r.Path][r.Pointer]; ok && r.Surface == profile.Report && lit.Text != r.Held {
			next.held[r.Place()] = lit.Text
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
		if r.Surface != profile.Report || !isKey || k.Class() != statekey.QuantityKey || !held || err != nil {
			continue
		}
		e := controller.Entry{ID: r.Place(), Of: k.Name(), Every: cmp.Or(b.every[r.Path], time.Second), Captured: at}
		shown := r.Held
		if own, ok := b.held[r.Place()]; ok {
			shown = own
		}
		word, err := statekey.MachineWord(k, shown)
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
	var apart map[statekey.Key]string
	for _, bs := range at {
		drops = drops || slices.ContainsFunc(bs, func(x controller.BoundProperty) bool {
			return x.Invalid.Resource == profile.Dropped || x.Invalid.Resource == profile.Unlisted
		})
		for _, x := range bs {
			if x.Apart {
				if apart == nil {
					apart = map[statekey.Key]string{}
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
func intervals(rs []quantity.Resource) map[string]time.Duration {
	bodies := map[string][]byte{}
	for _, r := range rs {
		bodies[r.Path] = r.Body
	}
	out := map[string]time.Duration{}
	for _, r := range rs {
		if !mayHold(r.Body, "#MetricReport.") {
			continue
		}
		f, err := jsondoc.Fields(r.Body, "/@odata.type", "/MetricReportDefinition/@odata.id")
		typ, def := f["/@odata.type"], f["/MetricReportDefinition/@odata.id"]
		if err != nil || !typ.IsText || !strings.HasPrefix(typ.Text, "#MetricReport.") || !def.IsText {
			continue
		}
		g, err := jsondoc.Fields(bodies[quantity.Linked(bodies, def.Text)], "/Schedule/RecurrenceInterval")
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
		n := map[binding.Form]profile.Number{binding.AsCaptured: profile.AsCaptured, binding.Shortest: profile.Shortest,
			binding.IntString: profile.IntString, quantity.BySurface: bodies.Numbers[r.Surface].V}[r.Form]
		x := controller.BoundProperty{Pointer: r.Pointer, Number: n, Floor: r.Transform == binding.Floor,
			Words: b.stated[r.Place()].Words, While: b.stated[r.Place()].Guard, Else: b.stated[r.Place()].Else}
		if part, ok := r.Source.Part(); ok {
			x.Part = part
		} else if id, ok := binding.LimitedSignal(string(r.Source)); ok {
			x.LimitsOf, x.Words = id, map[string]string{}
			if i := slices.IndexFunc(b.sensors, func(s sensor) bool { return s.place == r.Place() }); i >= 0 {
				x.Least = b.sensors[i].least()
			}
			for _, health := range []string{statekey.HealthOK, statekey.HealthWarning, statekey.HealthCritical} {
				x.Words[health] = b.stated[r.Place()].Text(health)
			}
		} else {
			x.Key, _ = r.Source.Key()
			x.Unheld = b.Unstaged(x.Key)
		}
		switch {
		case r.Rule == quantity.MemberRule || r.Rule == quantity.WildcardRule:
			x.Kind = controller.Member
		case r.Kind == quantity.Bool:
			x.Kind = controller.Bool
		case r.Kind == quantity.Enum || r.Kind == quantity.Duration:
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
