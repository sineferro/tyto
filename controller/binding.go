// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/literal"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/machine"
)

// BoundProperty is one property a controller writes from the machine: where it sits in its resource, the key of the
// machine value it shows, the form its surface writes a number in, and whether it shows the value's floor.
type BoundProperty struct {
	Pointer string
	Key     statekey.Key
	Number  profile.Number
	// Unheld is the key whose value the place shows while the machine holds none at Key; "" for none.
	Unheld statekey.Key
	Floor  bool // the value is floored to an integer before it is written
	Kind   Kind
	Part   string // the component whose presence the place shows, by its platform id; "" for none
	Null   bool   // a value the machine holds but cannot read is written null
	// Invalid is the form of a value the machine holds but cannot read, where its surface states one; it wins over Null.
	Invalid profile.Invalid
	// Entry names the metric report entry the place shows, read through the binding's Report, and Stamp is the
	// pointer of that entry's Timestamp; an entry the Report does not know shows the machine's value at Key. Forms
	// are how the entry's value is written beyond its number form, and where its stale mark sits within the entry.
	Entry, Stamp string
	Forms        profile.EntryForms
	// Apart marks a place read at another instant of the capture than its quantity, so showing another value: it shows
	// its captured literal until the quantity first moves from the value the binding's Apart gives it, then the machine's.
	Apart bool
	// Words are what the place shows for words of the machine, in place of the ones they are shown as elsewhere.
	Words map[string]string
	// Else is what the place shows while While does not hold, whatever the machine holds at Key; "" for a place of no guard.
	While platform.Guard
	Else  string
	// LimitsOf is the signal whose passed limits give the health that the place shows, in place of a Key; "" for none. The health
	// is no better than Least, "" for any.
	LimitsOf, Least string
	// Literal is what the place shows, as JSON, whatever the machine holds; nil for none.
	Literal []byte
}

// value is what snap holds for the place: the value at its key, or the worst health that a limit of its signal gives.
func (b BoundProperty) value(snap machine.Instant) (machine.Value, bool) {
	if b.LimitsOf == "" {
		return snap.Value(b.Key)
	}
	worst := max(0, slices.Index(statekey.Healths, b.Least))
	for _, limit := range statekey.Limits {
		if _, passed := snap.Value(statekey.Limit(b.LimitsOf, limit)); passed {
			worst = max(worst, slices.Index(statekey.Healths, statekey.LimitHealth(limit)))
		}
	}
	return machine.Value{Text: statekey.Healths[worst], Validity: machine.Valid}, true
}

// Kind is what a bound place shows.
type Kind int

const (
	Number Kind = iota // a number, in its form
	Bool               // true or false, spelt as the place was captured: a JSON literal, "true" or "false", "0" or "1"
	Text               // a string
	Member             // an array member, listed while the part it names is present
)

// Binding is what a controller writes from the machine: the bound properties of the resource at each path, and how
// the controller that owns each path tags a body they changed. Report reads a metric report entry as of its last
// refresh, and when that was on the controller's clock; nil reads none. Drops says whether a bound of At may leave its
// resource out; where none may, no read looks for one.
type Binding struct {
	Drops  bool
	At     func(path string) []BoundProperty
	ETag   func(path string) profile.ETag
	Report func(id string) (machine.Value, time.Time, bool)
	// Apart is the value each quantity of a place held apart was captured with.
	Apart map[statekey.Key]string
	// Numbers are the places of the resource at a path that show a number no row binds there, each with the key that the
	// machine holds it by once it was given another. Until then the place is as if nothing bound it. None is no such place.
	Numbers func(path string) []BoundProperty
	// Kept is the path that the capture has a resource under, for one that it answers under others too; nil where each is
	// its own.
	Kept func(path string) string
}

// alarmed are the places that the alarms which stand in snap set, by path and pointer: of two at one place, that which has stood
// for the shorter time, and then the last by name.
func (b *Binding) alarmed(snap machine.Instant) map[string]map[string][]byte {
	var out map[string]map[string][]byte
	since := map[[2]string]time.Time{}
	all := snap.Alarms()
	if !slices.ContainsFunc(all, func(a machine.Alarm) bool { return len(a.Set) > 0 }) {
		return nil
	}
	for _, fact := range snap.Standing() {
		i := slices.IndexFunc(all, func(a machine.Alarm) bool { return a.Name == fact.Owner() })
		if i < 0 {
			continue
		}
		v, _ := snap.Value(fact)
		at, _, _ := statekey.Since(v.Text)
		for _, set := range all[i].Set {
			path, pointer := set.Place(all[i].Alarm, statekey.Key(fact.Name()))
			place := [2]string{path, pointer}
			if was, set := since[place]; set && at.Before(was) {
				continue
			}
			since[place] = at
			if out == nil {
				out = map[string]map[string][]byte{}
			}
			if out[path] == nil {
				out[path] = map[string][]byte{}
			}
			out[path][pointer] = set.To.RawMessage
		}
	}
	return out
}

// maxScalars bounds the scalars of a body the controller writes into.
const maxScalars = 1 << 20

// asServed is res, captured at path, as the pins, the store and what the family shows, then the binding as of view
// make it, with the pointers of the pins applied, whether the store or the family changed it, and whether anything but the
// clock did. A pin wins over the store, the family and the binding at its place and below it. A body changed is tagged by the
// rule of the controller that owns it, once. A defect is as captured, since nothing reads it.
func (s *Sim) asServed(path string, res Resource, view View) (_ Resource, pinned []string, kept, changed bool) {
	ks, _ := s.keptAt(path, view)
	return s.asServedWith(path, res, ks, view)
}

// asServedWith is asServed with ks as what the controller holds for path.
func (s *Sim) asServedWith(path string, res Resource, ks []StoredValue, view View) (_ Resource, pinned []string,
	kept, changed bool) {
	if res.Defect {
		return res, nil, false, false
	}
	was := res.Body
	if s.pins != nil {
		res.Body, pinned = s.pins.Over(path, res.Body)
	}
	res.Body, kept = s.stored(path, res.Body, ks, pinned, view)
	res = s.tagged(path, res, was, s.withReadings(path, res.Body, view, pinned), view)
	changed = !bytes.Equal(res.Body, was)
	res.Body = s.run(path, res.Body, pinned, view)
	return res, pinned, kept, changed
}

// rendered is res, the capture's answer at path to a query, with the binding written as of view into the resource
// and into every object within it that names a bound resource, tagged once where that changed it. A defect is as captured.
func (s *Sim) rendered(path string, res Resource, view View) Resource {
	if res.Defect {
		return res
	}
	res = s.tagged(path, res, res.Body, s.withReadings(path, res.Body, view, nil), view)
	res.Body = s.run(path, res.Body, nil, view)
	return res
}

// renumbered are the places of path whose number the machine was given and no row binds, but for those that a client has set
// since.
func (s *Sim) renumbered(path string, view View) []BoundProperty {
	if s.binding.Numbers == nil {
		return nil
	}
	given := slices.DeleteFunc(slices.Clone(s.binding.Numbers(path)), func(b BoundProperty) bool {
		_, held := view.Machine.Value(b.Key)
		return !held
	})
	if len(given) == 0 {
		return nil
	}
	ks, _ := s.keptAt(path, view)
	return slices.DeleteFunc(given, func(b BoundProperty) bool {
		return slices.ContainsFunc(ks, func(k StoredValue) bool { return meets(k.Pointer, []string{b.Pointer}) })
	})
}

const idSuffix = "/@odata.id"

// withReadings is body, captured at path, with each place the binding holds there written from view, but those at or
// below a pinned pointer, and a report entry a pin meets left whole. The places are the resource's own, and those of
// each resource an object below its top names by its @odata.id, an expanded member say, at that object; where two
// claim one place, the resource's own or the outer object's is written. Each resource's places are looked up once,
// and only for an object that holds more than its reference; where the binding may leave a resource out, each array
// element that links one is looked up too, to leave out those left out, and a collection's count is lessened by those
// on its other pages. A report entry's stale mark is written where its forms place one and the entry was captured
// holding it as true or false. A body the controller cannot read is left as it is.
func (s *Sim) withReadings(path string, body []byte, view View, pinned []string) []byte {
	if s.binding == nil || s.binding.At == nil {
		return body
	}
	report := s.binding.Report
	if view.Copy != nil {
		report = func(id string) (machine.Value, time.Time, bool) {
			held, ok := view.Copy.Samples[id]
			return held.Value, held.At, ok
		}
	}
	alarmed := s.binding.alarmed(view.Machine)
	byID := map[string]map[string]BoundProperty{}
	places := func(id string) map[string]BoundProperty {
		m, ok := byID[id]
		if !ok {
			for _, b := range s.binding.At(id) {
				if m == nil {
					m = map[string]BoundProperty{}
				}
				m[b.Pointer] = b
			}
			for _, b := range s.renumbered(id, view) {
				if m == nil {
					m = map[string]BoundProperty{}
				}
				m[b.Pointer] = b
			}
			kept := id
			if s.binding.Kept != nil {
				kept = s.binding.Kept(id)
			}
			for pointer, text := range alarmed[kept] {
				if m == nil {
					m = map[string]BoundProperty{}
				}
				m[pointer] = BoundProperty{Pointer: pointer, Literal: text}
			}
			byID[id] = m
		}
		return m
	}
	own := places(path)
	named := map[string]string{} // the resource each object below the top names, by the object's pointer
	type scalar struct {
		pointer string
		at      jsondoc.Span
	}
	var scalars []scalar
	err := jsondoc.VisitTrusted(body, maxScalars, func(raw []byte, kind byte, at jsondoc.Span) error {
		pointer := string(raw)
		scalars = append(scalars, scalar{pointer, at})
		prefix, ok := strings.CutSuffix(pointer, idSuffix)
		if !ok || prefix == "" || kind != '"' {
			return nil
		}
		if id, err := jsontext.AppendUnquote(nil, body[at.Start:at.End]); err == nil {
			named[prefix] = string(id)
		}
		return nil
	})
	if err != nil {
		return body
	}
	var cuts []overwrite
	held := map[string]string{}        // the objects below the top that hold more than their reference
	stamps := map[string]time.Time{}   // each entry's Timestamp to write, by pointer
	marks := map[string]bool{}         // each entry's stale mark to write, by pointer
	spans := map[string]jsondoc.Span{} // each Timestamp's place, and each Status's State and Health
	lits := map[string][]byte{}        // and its literal
	words := map[string]string{}       // each Status's State and Health to write, by pointer
	var omit []string                  // the places whose member is left out
	var listed []BoundProperty         // members left out of their arrays: of parts absent, or holding a reading dropped
	for _, sc := range scalars {
		pointer, at := sc.pointer, sc.at
		lit := body[at.Start:at.End]
		if strings.HasSuffix(pointer, "/Timestamp") || strings.HasSuffix(pointer, "/Status/State") ||
			strings.HasSuffix(pointer, "/Status/Health") {
			spans[pointer], lits[pointer] = at, lit
		}
		of := path
		b, found := own[pointer]
		for i := 1; i < len(pointer); i++ {
			if pointer[i] != '/' {
				continue
			}
			id, ok := named[pointer[:i]]
			if !ok || pointer[i:] == idSuffix {
				continue
			}
			held[pointer[:i]] = id
			if !found {
				if nb, ok := places(id)[pointer[i:]]; ok {
					b, found, of = nb, true, id
					b.Pointer = pointer
					if b.Stamp != "" {
						b.Stamp = pointer[:i] + b.Stamp
					}
				}
			}
		}
		if !found || b.Kind == Member || slices.ContainsFunc(pinned, func(p string) bool { return under(pointer, p) }) {
			continue
		}
		if b.Literal != nil {
			cuts = append(cuts, overwrite{at: at, text: b.Literal})
			continue
		}
		v, ok := b.value(view.Machine)
		if !ok && b.Unheld != "" {
			v, ok = view.Machine.Value(b.Unheld)
		}
		if b.Entry != "" && report != nil {
			entry := pointer[:max(strings.LastIndexByte(pointer, '/'), 0)]
			if meets(entry, pinned) {
				continue
			}
			if ev, t, known := report(b.Entry); known {
				v, ok = ev, true
				if b.Stamp != "" {
					stamps[b.Stamp] = t
				}
			}
			if b.Forms.Stale != "" && ok {
				marks[entry+b.Forms.Stale] = v.Validity != machine.Valid
			}
		}
		if ok && v.Validity != machine.Valid && b.Key != "" {
			parent := pointer[:strings.LastIndexByte(pointer, '/')]
			for member, word := range map[string]string{"/Status/State": b.Invalid.State, "/Status/Health": b.Invalid.Health} {
				if word != "" {
					words[parent+member] = word
				}
			}
			leaves := b.Invalid.Resource == profile.Dropped || b.Invalid.Resource == profile.Unlisted
			if el, ok := element(pointer); ok && leaves && !meets(el, pinned) {
				listed = append(listed, BoundProperty{Pointer: el})
			}
			if b.Invalid.Reading == profile.Omitted {
				omit = append(omit, pointer)
				continue
			}
		}
		v.Text = s.shownText(of, b.Key, lit, v.Text, view)
		if text, written := s.placed(b, lit, v, ok, view); written {
			cuts = append(cuts, overwrite{at, text, b.Part != ""})
		}
	}
	for p, t := range stamps {
		if at, ok := spans[p]; ok {
			if text, ok := stamped(lits[p], t); ok {
				cuts = append(cuts, overwrite{at: at, text: text})
			}
		}
	}
	if len(marks) > 0 {
		at := slices.Sorted(maps.Keys(marks))
		addrs := make([]redfish.Address, len(at))
		for i, p := range at {
			addrs[i] = redfish.Address{Pointer: p}
		}
		if places, found, err := redfish.LocateAddresses(body, addrs); err == nil {
			for i, p := range at {
				if lit := string(body[places[i].Start:places[i].End]); found[i] && (lit == "true" || lit == "false") {
					cuts = append(cuts, overwrite{places[i], []byte(strconv.FormatBool(marks[p])), false})
				}
			}
		}
	}
	for p, word := range words {
		at, ok := spans[p]
		if !ok || lits[p][0] != '"' || meets(p, pinned) {
			continue
		}
		i := slices.IndexFunc(cuts, func(c overwrite) bool { return c.at.Start == at.Start })
		if q, err := jsontext.AppendQuote(nil, word); err == nil && (i < 0 || !cuts[i].part) {
			cuts = slices.DeleteFunc(cuts, func(c overwrite) bool { return c.at.Start == at.Start })
			cuts = append(cuts, overwrite{at: at, text: q})
		}
	}
	member := func(prefix string, m map[string]BoundProperty) {
		for _, b := range m {
			b.Pointer = prefix + b.Pointer
			if b.Kind == Member && !meets(b.Pointer, pinned) && s.gone(b, view.Machine) {
				listed = append(listed, b)
			}
		}
	}
	member("", own)
	for prefix, id := range held {
		member(prefix, places(id))
	}
	if s.binding.Drops {
		for at, id := range named {
			if indexed(at) && !meets(at, pinned) && s.unlisting(id, view.Machine) != 0 {
				listed = append(listed, BoundProperty{Pointer: at})
			}
		}
	}
	// A stale mark stated over a bound place yields to the place's own value, which was cut first.
	return unlisted(omitted(splice(body, cuts), omit), listed, s.elsewhere(path, body, view.Machine))
}

// unlisting is how the resource at path is left out as of snap, or 0 where it is not: its own reading, at its top,
// cannot be read, no pin sets it, and its form leaves it out.
func (s *Sim) unlisting(path string, snap machine.Instant) profile.Listing {
	return s.leaving(path, snap, s.pinned)
}

// leaving is unlisting with pinned as what says whether a pin sets a pointer of the resource, nil for no pin at all.
func (s *Sim) leaving(path string, snap machine.Instant, pinned func(path, pointer string) bool) profile.Listing {
	if s.binding == nil || !s.binding.Drops || s.binding.At == nil {
		return 0
	}
	for _, b := range s.binding.At(path) {
		if l := b.Invalid.Resource; l != profile.Dropped && l != profile.Unlisted || strings.Count(b.Pointer, "/") != 1 ||
			b.Key == "" {
			continue
		}
		if v, held := snap.Value(b.Key); !held || v.Validity == machine.Valid || pinned != nil && pinned(path, b.Pointer) {
			continue
		}
		return b.Invalid.Resource
	}
	return 0
}

// pinned says whether a pin sets pointer, or what holds it, in the resource captured at path.
func (s *Sim) pinned(path, pointer string) bool {
	if s.pins == nil {
		return false
	}
	res, ok := s.src.Captured(path)
	if !ok {
		return false
	}
	_, applied := s.pins.Over(path, res.Body)
	return meets(pointer, applied)
}

// elsewhere is how many members of the collection at path, left out as of snap, body, a page or a view of it, does
// not hold: those of its other captured pages. Its count, which is the collection's, is lessened by them too.
func (s *Sim) elsewhere(path string, body []byte, snap machine.Instant) int {
	if s.binding == nil || !s.binding.Drops {
		return 0
	}
	all, paged := s.chain(path)
	if !paged {
		return 0
	}
	shown := map[string]bool{}
	for _, it := range memberItems(body) {
		shown[memberID(it)] = true
	}
	n := 0
	for _, it := range all {
		if id := memberID(it); !shown[id] && s.unlisting(id, snap) != 0 {
			n++
		}
	}
	return n
}

// memberItems are the elements of body's Members, where it has them.
func memberItems(body []byte) [][]byte {
	array, ok := topLevel(body, "Members")
	if !ok {
		return nil
	}
	spans, err := jsondoc.Elements(array)
	if err != nil {
		return nil
	}
	out := make([][]byte, len(spans))
	for k, sp := range spans {
		out[k] = array[sp.Start:sp.End]
	}
	return out
}

// memberID is the resource a member names, or "" where it names none.
func memberID(item []byte) string {
	f, err := jsondoc.Fields(item, idSuffix)
	if err != nil || f[idSuffix].Count != 1 {
		return ""
	}
	return f[idSuffix].Text
}

// element is the array element whose member is at pointer, where one holds it.
func element(pointer string) (string, bool) {
	parent := pointer[:strings.LastIndexByte(pointer, '/')]
	return parent, indexed(parent)
}

// indexed says whether pointer names an array's element.
func indexed(pointer string) bool {
	_, err := strconv.Atoi(pointer[strings.LastIndexByte(pointer, '/')+1:])
	return err == nil
}

// omitted is body with the member holding the scalar at each of pointers left out of its object. Each is left out
// from the last back, so that what is left out before it never moves it.
func omitted(body []byte, pointers []string) []byte {
	if len(pointers) == 0 {
		return body
	}
	var at []jsondoc.Span
	err := jsondoc.VisitTrusted(body, maxScalars, func(p []byte, _ byte, span jsondoc.Span) error {
		if slices.Contains(pointers, string(p)) {
			at = append(at, span)
		}
		return nil
	})
	if err != nil {
		return body
	}
	slices.SortFunc(at, func(x, y jsondoc.Span) int { return y.Start - x.Start })
	for _, v := range at {
		body = dropMember(body, v)
	}
	return body
}

// dropMember is body without the object member whose value is at: from the comma before it, or where it is the first,
// to the comma after it and the space beyond. An array's element has no member to drop, and stays.
func dropMember(body []byte, at jsondoc.Span) []byte {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	i := at.Start - 1
	for i > 0 && space(body[i]) {
		i--
	}
	if i < 0 || body[i] != ':' {
		return body
	}
	i--
	for i > 0 && space(body[i]) {
		i--
	}
	key := i - 1 // the key's closing quote, then back to its opening one
	for key > 0 && (body[key] != '"' || escaped(body, key)) {
		key--
	}
	j := key - 1
	for j > 0 && space(body[j]) {
		j--
	}
	if body[j] == ',' {
		return slices.Delete(body, j, at.End)
	}
	k := at.End
	for k < len(body) && space(body[k]) {
		k++
	}
	if k < len(body) && body[k] == ',' {
		for k++; k < len(body) && space(body[k]); k++ {
		}
	} else {
		k = at.End
	}
	return slices.Delete(body, key, k)
}

// escaped says whether the quote at i is escaped: an odd count of backslashes runs before it.
func escaped(body []byte, i int) bool {
	n := 0
	for j := i - 1; j >= 0 && body[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}

// gone says whether the part b names is absent, by the machine's absent fault, or dark, which a flash left it. A capture
// lists members whose own state reads Absent, so only a part's absence takes a member out.
func (s *Sim) gone(b BoundProperty, snap machine.Instant) bool {
	return b.Part != "" && goneIn(b.Part, snap)
}

func goneIn(part string, snap machine.Instant) bool {
	for _, fault := range []string{statekey.FaultAbsent, statekey.FaultDark} {
		if _, gone := snap.Value(statekey.Faulted(part, fault)); gone {
			return true
		}
	}
	return false
}

// placed is the text b writes over lit, the literal captured at its place, from v, the value at its key where held,
// and whether it writes one. A state shown by a part reads Absent while the part is absent. A value the machine
// cannot read is written as a report entry's forms say, or null where b asks for it over a number; any other is left
// as captured.
func (s *Sim) placed(b BoundProperty, lit []byte, v machine.Value, held bool, view View) ([]byte, bool) {
	if b.Part != "" {
		if lit[0] == '"' && s.gone(b, view.Machine) {
			return []byte(`"Absent"`), true
		}
		if b.Key == "" {
			return nil, false
		}
	}
	switch {
	case !held, b.Apart && s.unmoved(b.Key, view):
		return nil, false
	case v.Validity != machine.Valid && b.Entry != "" && b.Forms.Invalid != "" && lit[0] == '"':
		q, err := jsontext.AppendQuote(nil, b.Forms.Invalid)
		return q, err == nil
	case v.Validity != machine.Valid && b.Invalid.Reading != profile.Last:
		number := lit[0] == '-' || lit[0] >= '0' && lit[0] <= '9' || lit[0] == 'n'
		null := b.Invalid.Reading == profile.Null || b.Invalid.Reading == 0 && b.Null
		if null && b.Kind == Number && (number || b.Number == profile.IntString && lit[0] == '"') {
			return []byte("null"), true
		}
		return nil, false
	}
	shown, worded := b.Words[v.Text]
	if !worded {
		shown = statekey.Rendered(b.Key, v.Text)
	}
	if b.Else != "" && !machine.Met(view.Machine.Value, b.While) {
		shown = b.Else
	}
	switch b.Kind {
	case Bool:
		return boolean(lit, shown, b.Forms.Bools)
	case Text:
		if lit[0] != '"' {
			return nil, false
		}
		if machine.IsNumber(b.Key) {
			if was, err := jsontext.AppendUnquote(nil, lit); err == nil {
				shown = machine.WrittenAs(b.Key, string(was), shown)
			}
		}
		q, err := jsontext.AppendQuote(nil, shown)
		return q, err == nil
	}
	text := v.Text
	if signal, limit, is := statekey.CutLimit(b.Key.Name()); is {
		if _, changed := view.Machine.Value(statekey.MetalLimit(signal, limit)); changed && lit[0] != '"' {
			if text == "" { // it is taken out
				return []byte("null"), true
			}
			lit = []byte("null") // as whoever changed it wrote it, whatever decimals the captured one has
		}
	}
	if b.Floor {
		var ok bool
		if text, ok = literal.Floored(text); !ok {
			return nil, false
		}
	}
	if b.Entry != "" && (lit[0] == '"' || string(lit) == "null") {
		return literal.EntryNumber(b.Number, lit, text)
	}
	return literal.Number(b.Number, lit, text)
}

// boolean is v, true or false, written as lit was: a JSON literal, or a string spelling it "true" and "false" or
// "1" and "0", unless spelt says how a string spells it.
func boolean(lit []byte, v string, spelt profile.Spelling) ([]byte, bool) {
	var on bool
	switch v {
	case "true", "1":
		on = true
	case "false", "0":
	default:
		return nil, false
	}
	words := map[bool]string{true: "true", false: "false"}
	if as, ok := spellings[spelt]; ok && lit[0] == '"' {
		lit = as
	}
	switch string(lit) {
	case "true", "false":
		return []byte(words[on]), true
	case `"true"`, `"false"`:
		return []byte(`"` + words[on] + `"`), true
	case `"1"`, `"0"`:
		return []byte(map[bool]string{true: `"1"`, false: `"0"`}[on]), true
	}
	return nil, false
}

// spellings are the literals boolean writes a string as, for each spelling a family states.
var spellings = map[profile.Spelling][]byte{profile.Words: []byte(`"true"`), profile.Digits: []byte(`"1"`)}

// dateIn is the text of lit, a JSON string, and the date and time that it is, if it is one.
func dateIn(lit []byte) (text string, at time.Time, ok bool) {
	b, err := jsontext.AppendUnquote(nil, lit)
	if err != nil {
		return "", time.Time{}, false
	}
	at, err = time.Parse(time.RFC3339Nano, string(b))
	return string(b), at, err == nil
}

// stamped is t written as lit, a captured timestamp, was: its count of decimals and its offset, Z where it wrote Z.
func stamped(lit []byte, t time.Time) ([]byte, bool) { return stampedIn(lit, t, nil) }

// stampedIn is stamped in zone, in the offset that lit has for nil.
func stampedIn(lit []byte, t time.Time, zone *time.Location) ([]byte, bool) {
	text, was, ok := dateIn(lit)
	if !ok {
		return nil, false
	}
	layout := "2006-01-02T15:04:05"
	if dot := strings.IndexByte(text, '.'); dot >= 0 {
		n := strings.IndexAny(text[dot:], "Zz+-")
		layout += "." + strings.Repeat("0", max(n-1, 0))
	}
	form := "-07:00"
	if strings.HasSuffix(text, "Z") || strings.HasSuffix(text, "z") {
		form = "Z07:00"
	}
	if zone == nil {
		_, offset := was.Zone()
		zone = time.FixedZone("", offset)
	}
	return []byte(`"` + t.In(zone).Format(layout+form) + `"`), true
}

// unlisted is body with each member of listed left out of its array, and the array's count, where it has one
// beside it, lessened by those left out, and the count of its Members by those elsewhere besides. Members of one array
// are rebuilt from those kept, joined as the first two were.
func unlisted(body []byte, listed []BoundProperty, elsewhere int) []byte {
	arrays := map[string][]int{}
	for _, b := range listed {
		i := strings.LastIndexByte(b.Pointer, '/')
		n, err := strconv.Atoi(b.Pointer[i+1:])
		if i <= 0 || err != nil || n < 0 {
			continue
		}
		arrays[b.Pointer[:i]] = append(arrays[b.Pointer[:i]], n)
	}
	if _, ok := arrays["/Members"]; !ok && elsewhere > 0 {
		arrays["/Members"] = nil
	}
	// The deepest arrays first, so leaving out a member never moves an array still to be visited.
	order := slices.SortedFunc(maps.Keys(arrays), func(x, y string) int {
		return cmp.Or(strings.Count(y, "/")-strings.Count(x, "/"), strings.Compare(x, y))
	})
	for _, array := range order {
		spans, found, err := jsondoc.LocateAll(body, []string{array, array + "@odata.count"})
		if err != nil || !found[0] {
			continue
		}
		at := spans[0]
		elems, err := jsondoc.Elements(body[at.Start:at.End])
		if err != nil || len(elems) == 0 {
			continue
		}
		raw := body[at.Start:at.End]
		sep := []byte{}
		if len(elems) > 1 {
			sep = raw[elems[0].End:elems[1].Start]
		}
		var kept [][]byte
		for i, e := range elems {
			if !slices.Contains(arrays[array], i) {
				kept = append(kept, raw[e.Start:e.End])
			}
		}
		dropped := len(elems) - len(kept)
		if array == "/Members" {
			dropped += elsewhere
		}
		if dropped == 0 {
			continue
		}
		rebuilt := slices.Concat(raw[:elems[0].Start], bytes.Join(kept, sep), raw[elems[len(elems)-1].End:])
		count := body[spans[1].Start:spans[1].End]
		n, err := strconv.Atoi(string(count))
		if !found[1] || err != nil || n < dropped || spans[1].Start < at.End && spans[1].End > at.Start {
			body = slices.Concat(body[:at.Start], rebuilt, body[at.End:])
			continue
		}
		fixed := []byte(strconv.Itoa(n - dropped))
		if spans[1].Start < at.Start {
			body = slices.Concat(body[:spans[1].Start], fixed, body[spans[1].End:at.Start], rebuilt, body[at.End:])
		} else {
			body = slices.Concat(body[:at.Start], rebuilt, body[at.End:spans[1].Start], fixed, body[spans[1].End:])
		}
	}
	return body
}

// under says whether pointer is at or below the pointer at.
func under(pointer, at string) bool {
	return pointer == at || strings.HasPrefix(pointer, at+"/") || at == ""
}

// meets says whether pointer is at, below or above one of pinned.
func meets(pointer string, pinned []string) bool {
	return slices.ContainsFunc(pinned, func(at string) bool { return under(pointer, at) || under(at, pointer) })
}

// overwrite is what is written over a place of a body.
type overwrite struct {
	at   jsondoc.Span
	text []byte
	part bool // a part's absence wrote it
}

// splice is body with cuts written over their places, of those that overlap the first.
func splice(body []byte, cuts []overwrite) []byte {
	slices.SortStableFunc(cuts, func(a, b overwrite) int { return a.at.Start - b.at.Start })
	out := make([]byte, 0, len(body))
	from := 0
	for _, c := range cuts {
		if c.at.Start < from {
			continue
		}
		out = append(append(out, body[from:c.at.Start]...), c.text...)
		from = c.at.End
	}
	return append(out, body[from:]...)
}

// topLevel is the value of body's member name, where it has one at its top level.
func topLevel(body []byte, name string) ([]byte, bool) {
	ms, err := jsondoc.Members(body)
	i := jsondoc.Index(ms, name)
	if err != nil || i < 0 {
		return nil, false
	}
	return body[ms[i].Value.Start:ms[i].Value.End], true
}
