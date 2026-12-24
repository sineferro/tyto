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

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/platform/profile"
)

// Bound is one property a controller writes from the machine: where it sits in its resource, the key of the
// machine value it shows, the form its surface writes a number in, and whether it shows the value's floor.
type Bound struct {
	Pointer string
	Key     machine.Key
	Number  profile.Number
	Floor   bool // the value is floored to an integer before it is written
	Kind    Kind
	Part    string // the component whose presence the place shows, by its platform id; "" for none
	Null    bool   // a value the machine holds but cannot read is written null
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
	At     func(path string) []Bound
	ETag   func(path string) profile.ETag
	Report func(id string) (machine.Value, time.Time, bool)
	// Apart is the value each quantity of a place held apart was captured with.
	Apart map[machine.Key]string
}

// Sampled is a view that holds the metric report entries as they stood when it was taken, which a read of it shows in
// place of the entries' present values.
type Sampled interface {
	Sample(id string) (machine.Value, time.Time, bool)
}

// WithBinding has the controller write the properties b binds from the machine as of each request's view, and
// tag by b a body they or the pins changed. A binding with no At binds nothing, and one with no ETag tags nothing.
func WithBinding(b Binding) Option { return func(s *settings) { s.binding = &b } }

// maxScalars bounds the scalars of a body the controller writes into.
const maxScalars = 1 << 20

// asServed is res, captured at path, as the pins, the store and what the family shows, then the binding as of snap
// make it, with the pointers of the pins applied, whether the store or the family changed it, and whether anything but the
// clock did. A pin wins over the store, the family and the binding at its place and below it. A body changed is tagged by the
// rule of the controller that owns it, once.
func (s *Sim) asServed(path string, res Resource, snap machine.Instant) (_ Resource, pinned []string, kept, changed bool) {
	if m := s.remembered(snap); m != nil {
		return s.asServedWith(path, res, heldAt(m.store, path), snap)
	}
	ks, _ := s.keptAt(path, snap.Now())
	return s.asServedWith(path, res, ks, snap)
}

// asServedWith is asServed with ks as what the controller holds for path.
func (s *Sim) asServedWith(path string, res Resource, ks []Kept, snap machine.Instant) (_ Resource, pinned []string,
	kept, changed bool) {
	was := res.Body
	if s.pins != nil {
		res.Body, pinned = s.pins.Over(path, res.Body)
	}
	res.Body, kept = s.stored(path, res.Body, ks, pinned, snap)
	res = s.tagged(path, res, was, s.withReadings(path, res.Body, snap, pinned), snap)
	changed = !bytes.Equal(res.Body, was)
	res.Body = s.run(path, res.Body, pinned, snap)
	return res, pinned, kept, changed
}

// rendered is res, the capture's answer at path to a query, with the binding written as of snap into the resource
// and into every object within it that names a bound resource, tagged once where that changed it.
func (s *Sim) rendered(path string, res Resource, snap machine.Instant) Resource {
	res = s.tagged(path, res, res.Body, s.withReadings(path, res.Body, snap, nil), snap)
	res.Body = s.run(path, res.Body, nil, snap)
	return res
}

// tagged is res with body in place of was, the body it was captured with, tagged by the rule of path's controller
// where they differ, as of snap.
func (s *Sim) tagged(path string, res Resource, was, body []byte, snap machine.Instant) Resource {
	if bytes.Equal(body, was) {
		return res
	}
	res.Body = body
	if s.binding == nil || s.binding.ETag == nil {
		return res
	}
	tag := ""
	at := -1
	for i, h := range res.Header {
		if strings.EqualFold(h.Name, "ETag") {
			tag, at = h.Value, i
			break
		}
	}
	key := s.tagKey()
	if m := s.remembered(snap); m != nil {
		key = m.tagKey
	}
	rule := s.binding.ETag(path)
	fresh := rule.Tag(key, path, tag, was, body)
	res.Header = slices.Clone(res.Header)
	switch {
	case at < 0 && rule.InBody != 0:
		res.Body = withoutTag(body)
	case at < 0:
	case fresh == "":
		res.Header = slices.Delete(res.Header, at, at+1)
		if rule.InBody != 0 {
			res.Body = withoutTag(body)
		}
	case rule.InBody != 0:
		res.Header[at] = wire.Header{Name: res.Header[at].Name, Value: fresh}
		res.Body = repeated(body, fresh)
	default:
		res.Header[at] = wire.Header{Name: res.Header[at].Name, Value: fresh}
		res.Body = retagged(body, tag, fresh)
	}
	return res
}

const idSuffix = "/@odata.id"

// withReadings is body, captured at path, with each place the binding holds there written from snap, but those at or
// below a pinned pointer, and a report entry a pin meets left whole. The places are the resource's own, and those of
// each resource an object below its top names by its @odata.id, an expanded member say, at that object; where two
// claim one place, the resource's own or the outer object's is written. Each resource's places are looked up once,
// and only for an object that holds more than its reference; where the binding may leave a resource out, each array
// element that links one is looked up too, to leave out those left out, and a collection's count is lessened by those
// on its other pages. A report entry's stale mark is written where its forms place one and the entry was captured
// holding it as true or false. A body the controller cannot read is left as it is.
func (s *Sim) withReadings(path string, body []byte, snap machine.Instant, pinned []string) []byte {
	if s.binding == nil || s.binding.At == nil {
		return body
	}
	report := s.binding.Report
	if f, ok := beneath(snap).(Sampled); ok {
		report = f.Sample
	}
	byID := map[string]map[string]Bound{}
	places := func(id string) map[string]Bound {
		m, ok := byID[id]
		if !ok {
			for _, b := range s.binding.At(id) {
				if m == nil {
					m = map[string]Bound{}
				}
				m[b.Pointer] = b
			}
			byID[id] = m
		}
		return m
	}
	own := places(path)
	named := map[string]string{} // the resource each object below the top names, by the object's pointer
	err := redfish.VisitScalars(body, maxScalars, func(pointer []byte, kind byte, at redfish.Span) error {
		prefix, ok := bytes.CutSuffix(pointer, []byte(idSuffix))
		if !ok || len(prefix) == 0 || kind != '"' {
			return nil
		}
		if id, err := jsontext.AppendUnquote(nil, body[at.Start:at.End]); err == nil {
			named[string(prefix)] = string(id)
		}
		return nil
	})
	if err != nil {
		return body
	}
	meets := func(p string) bool {
		return slices.ContainsFunc(pinned, func(at string) bool { return under(p, at) || under(at, p) })
	}
	type cut struct {
		span redfish.Span
		text []byte
		part bool // the part's absence wrote it
	}
	var cuts []cut
	held := map[string]string{}        // the objects below the top that hold more than their reference
	stamps := map[string]time.Time{}   // each entry's Timestamp to write, by pointer
	marks := map[string]bool{}         // each entry's stale mark to write, by pointer
	spans := map[string]redfish.Span{} // each Timestamp's place, and each Status's State and Health
	lits := map[string][]byte{}        // and its literal
	words := map[string]string{}       // each Status's State and Health to write, by pointer
	var omit []string                  // the places whose member is left out
	var listed []Bound                 // members left out of their arrays: of parts absent, or holding a reading dropped
	err = redfish.VisitScalars(body, maxScalars, func(raw []byte, _ byte, at redfish.Span) error {
		pointer := string(raw)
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
			return nil
		}
		v, ok := snap.Value(b.Key)
		if b.Entry != "" && report != nil {
			entry := pointer[:max(strings.LastIndexByte(pointer, '/'), 0)]
			if meets(entry) {
				return nil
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
			if el, ok := element(pointer); ok && leaves && !meets(el) {
				listed = append(listed, Bound{Pointer: el})
			}
			if b.Invalid.Reading == profile.Omitted {
				omit = append(omit, pointer)
				return nil
			}
		}
		v.Text = s.shownText(of, b.Key, lit, v.Text, snap)
		if text, written := s.placed(b, lit, v, ok, snap); written {
			cuts = append(cuts, cut{at, text, b.Part != ""})
		}
		return nil
	})
	if err != nil {
		return body
	}
	for p, t := range stamps {
		if at, ok := spans[p]; ok {
			if text, ok := stamped(lits[p], t); ok {
				cuts = append(cuts, cut{at, text, false})
			}
		}
	}
	if len(marks) > 0 {
		at := slices.Sorted(maps.Keys(marks))
		addrs := make([]redfish.Address, len(at))
		for i, p := range at {
			addrs[i] = redfish.Address{Pointer: p}
		}
		if places, found, err := redfish.LocateAll(body, addrs); err == nil {
			for i, p := range at {
				if lit := string(body[places[i].Start:places[i].End]); found[i] && (lit == "true" || lit == "false") {
					cuts = append(cuts, cut{places[i], []byte(strconv.FormatBool(marks[p])), false})
				}
			}
		}
	}
	for p, word := range words {
		at, ok := spans[p]
		if !ok || lits[p][0] != '"' || meets(p) {
			continue
		}
		i := slices.IndexFunc(cuts, func(c cut) bool { return c.span.Start == at.Start })
		if q, err := jsontext.AppendQuote(nil, word); err == nil && (i < 0 || !cuts[i].part) {
			cuts = append(slices.DeleteFunc(cuts, func(c cut) bool { return c.span.Start == at.Start }), cut{at, q, false})
		}
	}
	// A stale mark stated over a bound place yields to the place's own value, which was cut first.
	slices.SortStableFunc(cuts, func(x, y cut) int { return x.span.Start - y.span.Start })
	member := func(prefix string, m map[string]Bound) {
		for _, b := range m {
			b.Pointer = prefix + b.Pointer
			if b.Kind == Member && !meets(b.Pointer) && s.gone(b, snap) {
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
			if indexed(at) && !meets(at) && s.unlisting(id, snap) != 0 {
				listed = append(listed, Bound{Pointer: at})
			}
		}
	}
	out := make([]byte, 0, len(body))
	from := 0
	for _, c := range cuts {
		if c.span.Start < from {
			continue
		}
		out = append(append(out, body[from:c.span.Start]...), c.text...)
		from = c.span.End
	}
	out = append(out, body[from:]...)
	return unlisted(omitted(out, omit), listed, s.elsewhere(path, body, snap))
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
	return slices.ContainsFunc(applied, func(at string) bool { return under(pointer, at) || under(at, pointer) })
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
	members, err := redfish.Members(body)
	if err != nil {
		return nil
	}
	i := redfish.Index(members, "Members")
	if i < 0 {
		return nil
	}
	array := body[members[i].Value.Start:members[i].Value.End]
	spans, err := redfish.Elements(array)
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
	f, err := redfish.Fields(item, idSuffix)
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
	var at []redfish.Span
	err := redfish.VisitScalars(body, maxScalars, func(p []byte, _ byte, span redfish.Span) error {
		if slices.Contains(pointers, string(p)) {
			at = append(at, span)
		}
		return nil
	})
	if err != nil {
		return body
	}
	slices.SortFunc(at, func(x, y redfish.Span) int { return y.Start - x.Start })
	for _, v := range at {
		body = dropMember(body, v)
	}
	return body
}

// dropMember is body without the object member whose value is at: from the comma before it, or where it is the first,
// to the comma after it and the space beyond. An array's element has no member to drop, and stays.
func dropMember(body []byte, at redfish.Span) []byte {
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
func (s *Sim) gone(b Bound, snap machine.Instant) bool { return b.Part != "" && goneIn(b.Part, snap) }

func goneIn(part string, snap machine.Instant) bool {
	for _, fault := range []string{machine.FaultAbsent, machine.FaultDark} {
		if _, gone := snap.Value(machine.Faulted(part, fault)); gone {
			return true
		}
	}
	return false
}

// placed is the text b writes over lit, the literal captured at its place, from v, the value at its key where held,
// and whether it writes one. A state shown by a part reads Absent while the part is absent. A value the machine
// cannot read is written as a report entry's forms say, or null where b asks for it over a number; any other is left
// as captured.
func (s *Sim) placed(b Bound, lit []byte, v machine.Value, held bool, snap machine.Instant) ([]byte, bool) {
	if b.Part != "" {
		if lit[0] == '"' && s.gone(b, snap) {
			return []byte(`"Absent"`), true
		}
		if b.Key == "" {
			return nil, false
		}
	}
	switch {
	case !held, b.Apart && s.unmoved(b.Key, snap):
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
	case b.Kind == Bool:
		return boolean(lit, v.Text, b.Forms.Bools)
	case b.Kind == Text:
		if lit[0] != '"' {
			return nil, false
		}
		q, err := jsontext.AppendQuote(nil, Rendered(b.Key, v.Text))
		return q, err == nil
	}
	text := v.Text
	if b.Floor {
		plain, ok := plainOf(text)
		if !ok {
			return nil, false
		}
		text = floored(plain)
	}
	if b.Entry != "" && (lit[0] == '"' || string(lit) == "null") {
		return entryNumber(b.Number, lit, text)
	}
	return number(b.Number, lit, text)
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

// entryNumber is v written as a report entry's value, which is a string whatever its form: in lit's exponent form where
// the captured value held one, else as bare writes it, shortest, where the form says so or lit, a string or null, holds no
// number to take its decimals from.
func entryNumber(form profile.Number, lit []byte, v string) ([]byte, bool) {
	inner := ""
	if lit[0] == '"' {
		inner = string(lit[1 : len(lit)-1])
	}
	plain, ok := plainOf(v)
	e, exp := exponentOf(inner)
	switch {
	case !ok:
		return nil, false
	case form == profile.IntString:
		return []byte(`"` + rounded(plain, 0) + `"`), true
	case exp:
		return []byte(`"` + e.write(plain, form == profile.Shortest) + `"`), true
	case form == profile.Shortest || !decimal(inner):
		return []byte(`"` + bare(v, plain, true) + `"`), true
	}
	return number(form, lit, v)
}

// bare is v, plain as a plain decimal, written where its place gives it no count of decimals: as it reads, in the fewest
// digits where shortest. One a signal is fixed at stays in exponent form, which may be hundreds of digits long without it.
func bare(v, plain string, shortest bool) string {
	if fixed, ok := signal.Fixed(v); ok {
		return fixed
	}
	if shortest && strings.Contains(plain, ".") {
		plain = strings.TrimSuffix(strings.TrimRight(plain, "0"), ".")
	}
	return rounded(plain, decimals(plain))
}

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
func stamped(lit []byte, t time.Time) ([]byte, bool) {
	text, was, ok := dateIn(lit)
	if !ok {
		return nil, false
	}
	layout := "2006-01-02T15:04:05"
	if dot := strings.IndexByte(text, '.'); dot >= 0 {
		n := strings.IndexAny(text[dot:], "Zz+-")
		layout += "." + strings.Repeat("0", max(n-1, 0))
	}
	zone := "-07:00"
	if strings.HasSuffix(text, "Z") || strings.HasSuffix(text, "z") {
		zone = "Z07:00"
	}
	_, offset := was.Zone()
	return []byte(`"` + t.In(time.FixedZone("", offset)).Format(layout+zone) + `"`), true
}

// unlisted is body with each member of listed left out of its array, and the array's count, where it has one
// beside it, lessened by those left out, and the count of its Members by those elsewhere besides. Members of one array
// are rebuilt from those kept, joined as the first two were.
func unlisted(body []byte, listed []Bound, elsewhere int) []byte {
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
		spans, found, err := redfish.LocateAll(body, []redfish.Address{{Pointer: array}, {Pointer: array + "@odata.count"}})
		if err != nil || !found[0] {
			continue
		}
		at := spans[0]
		elems, err := redfish.Elements(body[at.Start:at.End])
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

// repeated is body with the tag it repeats at its top level, in whatever form, fresh.
func repeated(body []byte, fresh string) []byte {
	ms, err := redfish.Members(body)
	i := redfish.Index(ms, "@odata.etag")
	if err != nil || i < 0 {
		return body
	}
	quoted, err := jsontext.AppendQuote(nil, fresh)
	if err != nil {
		return body
	}
	return slices.Concat(body[:ms[i].Value.Start], quoted, body[ms[i].Value.End:])
}

// withoutTag is body without the tag it repeats at its top level.
func withoutTag(body []byte) []byte {
	ms, err := redfish.Members(body)
	i := redfish.Index(ms, "@odata.etag")
	switch {
	case err != nil || i < 0:
		return body
	case i > 0:
		return slices.Concat(body[:ms[i-1].Value.End], body[ms[i].Value.End:])
	case len(ms) > 1:
		return slices.Concat(body[:ms[0].Key.Start], body[ms[1].Key.Start:])
	}
	return slices.Concat(body[:ms[0].Key.Start], body[ms[0].Value.End:])
}

// retagged is body with the tag it repeats at its top level fresh, where it repeats the one it was captured with.
func retagged(body []byte, captured, fresh string) []byte {
	ms, err := redfish.Members(body)
	i := redfish.Index(ms, "@odata.etag")
	if err != nil || i < 0 {
		return body
	}
	if was, err := jsontext.AppendUnquote(nil, body[ms[i].Value.Start:ms[i].Value.End]); err != nil ||
		string(was) != captured {
		return body
	}
	quoted, err := jsontext.AppendQuote(nil, fresh)
	if err != nil {
		return body
	}
	return slices.Concat(body[:ms[i].Value.Start], quoted, body[ms[i].Value.End:])
}

// number is v, plain or in exponent form, written over the captured literal lit in form, and whether form writes it: as
// captured keeps lit's JSON type and its count of decimals, rounding half away from zero; shortest writes a number as bare
// does, in the fewest digits; an integer string writes a string of v rounded. Over a null, which shows no form, v is
// written as bare does, shortest where the form is. A literal in exponent form keeps that form, its mantissa's decimals,
// its exponent's sign and digits; shortest drops its mantissa's trailing zeros. A literal that is not a number, or a
// string where a number is wanted, is not written.
func number(form profile.Number, lit []byte, v string) ([]byte, bool) {
	quoted := len(lit) > 1 && lit[0] == '"' && lit[len(lit)-1] == '"'
	inner := string(lit)
	if quoted {
		inner = string(lit[1 : len(lit)-1])
	}
	plain, ok := plainOf(v)
	if !ok || form == profile.Shortest && quoted {
		return nil, false
	}
	null := string(lit) == "null"
	if e, ok := exponentOf(inner); ok && !quoted && form != profile.IntString {
		return []byte(e.write(plain, form == profile.Shortest)), true
	}
	if !null && !decimal(inner) {
		return nil, false
	}
	if form == profile.IntString {
		return []byte(`"` + rounded(plain, 0) + `"`), true
	}
	if null || form == profile.Shortest {
		return []byte(bare(v, plain, form == profile.Shortest)), true
	}
	text := rounded(plain, decimals(inner))
	if quoted {
		text = `"` + text + `"`
	}
	return []byte(text), true
}

// exponent is how a literal in exponent form writes one: its mantissa's decimals, the letter, whether it writes a
// plus sign, and the fewest digits of its exponent.
type exponent struct {
	decimals int
	letter   byte
	plus     bool
	digits   int
}

// exponentOf reads lit as a number in exponent form.
func exponentOf(lit string) (exponent, bool) {
	i := strings.IndexAny(lit, "eE")
	if i < 0 || !decimal(lit[:i]) {
		return exponent{}, false
	}
	e := exponent{decimals: decimals(lit[:i]), letter: lit[i]}
	rest := lit[i+1:]
	if r, ok := strings.CutPrefix(rest, "+"); ok {
		e.plus, rest = true, r
	} else {
		rest = strings.TrimPrefix(rest, "-")
	}
	if rest == "" || strings.Trim(rest, "0123456789") != "" {
		return exponent{}, false
	}
	e.digits = len(rest)
	return e, true
}

// write is v, a plain decimal, in e's form, its mantissa rounded half away from zero; trim drops the mantissa's
// trailing zeros.
func (e exponent) write(v string, trim bool) string {
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v, "-"), ".")
	whole = strings.TrimLeft(whole, "0")
	exp, sig := len(whole)-1, whole+frac
	if whole == "" {
		lead := len(frac) - len(strings.TrimLeft(frac, "0"))
		exp, sig = -lead-1, frac[min(lead, len(frac)):]
	}
	if strings.Trim(sig, "0") == "" {
		exp, sig, neg = 0, "0", false
	}
	m := rounded(sig[:1]+"."+sig[1:], e.decimals)
	if w, _, _ := strings.Cut(m, "."); len(w) > 1 {
		exp++
		m = rounded(w[:1]+"."+w[1:]+strings.ReplaceAll(m[len(w):], ".", ""), e.decimals)
	}
	if trim && strings.Contains(m, ".") {
		m = strings.TrimSuffix(strings.TrimRight(m, "0"), ".")
	}
	if neg {
		m = "-" + m
	}
	sign := ""
	switch {
	case exp < 0:
		sign, exp = "-", -exp
	case e.plus:
		sign = "+"
	}
	digits := strconv.Itoa(exp)
	if len(digits) < e.digits {
		digits = strings.Repeat("0", e.digits-len(digits)) + digits
	}
	return m + string(e.letter) + sign + digits
}

// maxShift bounds the exponent a value in exponent form may have, so its plain form stays short. It is a signal's bound, or
// one fixed in that form would not be written.
const maxShift = signal.MaxExponent

// plainOf is the number v as a plain decimal, and whether v is a number: plain already, or in exponent form with an
// exponent within maxShift.
func plainOf(v string) (string, bool) {
	if decimal(v) {
		return v, true
	}
	i := strings.IndexAny(v, "eE")
	if i < 0 || !decimal(v[:i]) {
		return "", false
	}
	e := strings.TrimPrefix(v[i+1:], "+")
	shift, err := strconv.Atoi(e)
	if err != nil || shift < -maxShift || shift > maxShift || strings.HasPrefix(e, "+") || strings.HasPrefix(v[i+1:], "+-") {
		return "", false
	}
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v[:i], "-"), ".")
	digits, point := whole+frac, len(whole)+shift
	switch {
	case point <= 0:
		digits, point = strings.Repeat("0", 1-point)+digits, 1
	case point > len(digits):
		digits += strings.Repeat("0", point-len(digits))
	}
	out := digits[:point]
	if point < len(digits) {
		out += "." + digits[point:]
	}
	if neg {
		out = "-" + out
	}
	return out, true
}

// Plain is lit, a captured JSON number in exponent form, as a plain decimal with no trailing zeros to its fraction, and
// whether lit is one that, written as captured over lit, gives lit again: one whose reading a plain signal holds.
func Plain(lit string) (string, bool) {
	if _, ok := exponentOf(lit); !ok {
		return "", false
	}
	v, ok := plainOf(lit)
	if !ok {
		return "", false
	}
	if strings.Contains(v, ".") {
		v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
	}
	back, ok := number(profile.AsCaptured, []byte(lit), v)
	if !ok || string(back) != lit {
		return "", false
	}
	return v, true
}

// floored is the plain number v rounded down to an integer; a form's rounding drops a negative zero.
func floored(v string) string {
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v, "-"), ".")
	if !neg {
		return whole
	}
	if strings.Trim(frac, "0") != "" {
		whole = rounded(whole+".9", 0)
	}
	return "-" + whole
}

// decimal says whether s is a decimal number with no exponent: an optional minus, digits, and an optional fraction.
func decimal(s string) bool {
	s = strings.TrimPrefix(s, "-")
	whole, frac, dotted := strings.Cut(s, ".")
	digits := func(d string) bool { return d != "" && strings.Trim(d, "0123456789") == "" }
	return digits(whole) && (!dotted || digits(frac))
}

// rounded is the plain number v with d decimals, rounded half away from zero, never a negative zero.
func rounded(v string, d int) string {
	neg := strings.HasPrefix(v, "-")
	whole, frac, _ := strings.Cut(strings.TrimPrefix(v, "-"), ".")
	up := len(frac) > d && frac[d] >= '5'
	frac = (frac + strings.Repeat("0", d))[:d]
	digits := []byte(whole + frac)
	for i := len(digits) - 1; up && i >= 0; i-- {
		if digits[i] == '9' {
			digits[i] = '0'
			continue
		}
		digits[i]++
		up = false
	}
	if up {
		digits = append([]byte{'1'}, digits...)
	}
	text := strings.TrimLeft(string(digits[:len(digits)-d]), "0")
	if text == "" {
		text = "0"
	}
	if d > 0 {
		text += "." + string(digits[len(digits)-d:])
	}
	if neg && strings.Trim(string(digits), "0") != "" {
		text = "-" + text
	}
	return text
}

func decimals(n string) int {
	if i := strings.IndexByte(n, '.'); i >= 0 {
		return len(n) - i - 1
	}
	return 0
}
