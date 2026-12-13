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
	// Entry names the metric report entry the place shows, read through the binding's Report, and Stamp is the
	// pointer of that entry's Timestamp; an entry the Report does not know shows the machine's value at Key.
	Entry, Stamp string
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
// refresh, and the instant of that refresh; nil reads none.
type Binding struct {
	At     func(path string) []Bound
	ETag   func(path string) profile.ETag
	Report func(id string) (machine.Value, time.Time, bool)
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

// bound is res, captured at path, as the pins, the store and what the family shows, then the binding as of snap
// make it, with the pointers of the pins applied and whether the store or the family changed it. A pin wins over the
// store, the family and the binding at its place and below it. A body changed is tagged by the rule of the
// controller that owns it, once.
func (s *Sim) bound(path string, res Resource, snap machine.Instant) (Resource, []string, bool) {
	was := res.Body
	var pinned []string
	if s.pins != nil {
		res.Body, pinned = s.pins.Over(path, res.Body)
	}
	var kept bool
	res.Body, kept = s.stored(path, res.Body, pinned, snap)
	return s.tagged(path, res, was, s.written(path, res.Body, snap, pinned)), pinned, kept
}

// rendered is res, the capture's answer at path to a query, with the binding written as of snap into the resource
// and into every object within it that names a bound resource, tagged once where that changed it.
func (s *Sim) rendered(path string, res Resource, snap machine.Instant) Resource {
	return s.tagged(path, res, res.Body, s.written(path, res.Body, snap, nil))
}

// tagged is res with body in place of was, the body it was captured with, tagged by the rule of path's controller
// where they differ.
func (s *Sim) tagged(path string, res Resource, was, body []byte) Resource {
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
	fresh := s.binding.ETag(path).Tag(tag, was, body)
	res.Header = slices.Clone(res.Header)
	switch {
	case at < 0:
	case fresh == "":
		res.Header = slices.Delete(res.Header, at, at+1)
	default:
		res.Header[at] = wire.Header{Name: res.Header[at].Name, Value: fresh}
		res.Body = retagged(body, tag, fresh)
	}
	return res
}

const idSuffix = "/@odata.id"

// written is body, captured at path, with each place the binding holds there written from snap, but those at or
// below a pinned pointer, and a report entry a pin meets left whole. The places are the resource's own, and those of
// each resource an object below its top names by its @odata.id, an expanded member say, at that object; where two
// claim one place, the resource's own or the outer object's is written. Each resource's places are looked up once,
// and only for an object that holds more than its reference. A body the controller cannot read is left as it is.
func (s *Sim) written(path string, body []byte, snap machine.Instant, pinned []string) []byte {
	if s.binding == nil || s.binding.At == nil {
		return body
	}
	report := s.binding.Report
	if f, ok := snap.(Sampled); ok {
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
	}
	var cuts []cut
	held := map[string]string{}        // the objects below the top that hold more than their reference
	stamps := map[string]time.Time{}   // each entry's Timestamp to write, by pointer
	spans := map[string]redfish.Span{} // each Timestamp's place
	lits := map[string][]byte{}        // and its literal
	err = redfish.VisitScalars(body, maxScalars, func(raw []byte, _ byte, at redfish.Span) error {
		pointer := string(raw)
		lit := body[at.Start:at.End]
		if strings.HasSuffix(pointer, "/Timestamp") {
			spans[pointer], lits[pointer] = at, lit
		}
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
					b, found = nb, true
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
			if meets(pointer[:max(strings.LastIndexByte(pointer, '/'), 0)]) {
				return nil
			}
			if ev, t, known := report(b.Entry); known {
				v, ok = ev, true
				if b.Stamp != "" {
					stamps[b.Stamp] = t
				}
			}
		}
		if text, written := s.placed(b, lit, v, ok, snap); written {
			cuts = append(cuts, cut{at, text})
		}
		return nil
	})
	if err != nil {
		return body
	}
	for p, t := range stamps {
		if at, ok := spans[p]; ok {
			if text, ok := stamped(lits[p], t); ok {
				cuts = append(cuts, cut{at, text})
			}
		}
	}
	slices.SortFunc(cuts, func(x, y cut) int { return x.span.Start - y.span.Start })
	var listed []Bound // members whose parts are absent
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
	out := make([]byte, 0, len(body))
	from := 0
	for _, c := range cuts {
		out = append(append(out, body[from:c.span.Start]...), c.text...)
		from = c.span.End
	}
	out = append(out, body[from:]...)
	return unlisted(out, listed)
}

// gone says whether the part b names is absent, by the machine's absent fault, or dark, which a flash left it. A capture
// lists members whose own state reads Absent, so only a part's absence takes a member out.
func (s *Sim) gone(b Bound, snap machine.Instant) bool {
	if b.Part == "" {
		return false
	}
	for _, fault := range []string{machine.FaultAbsent, machine.FaultDark} {
		if _, gone := snap.Value(machine.Faulted(b.Part, fault)); gone {
			return true
		}
	}
	return false
}

// placed is the text b writes over lit, the literal captured at its place, from v, the value at its key where held,
// and whether it writes one. A state shown by a part reads Absent while the part is absent. A value the machine
// cannot read is written null where b asks for it over a number; any other is left as captured.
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
	case !held:
		return nil, false
	case v.Validity != machine.Valid:
		number := lit[0] == '-' || lit[0] >= '0' && lit[0] <= '9' || lit[0] == 'n'
		if b.Null && b.Kind == Number && (number || b.Number == profile.IntString && lit[0] == '"') {
			return []byte("null"), true
		}
		return nil, false
	case b.Kind == Bool:
		return boolean(lit, v.Text)
	case b.Kind == Text:
		if lit[0] != '"' {
			return nil, false
		}
		q, err := jsontext.AppendQuote(nil, Rendered(b.Key, v.Text))
		return q, err == nil
	}
	text, ok := plainOf(v.Text)
	if !ok {
		return nil, false
	}
	if b.Floor {
		text = floored(text)
	}
	return number(b.Number, lit, text)
}

// boolean is v, true or false, written as lit was: a JSON literal, or a string spelling it "true" and "false" or
// "1" and "0".
func boolean(lit []byte, v string) ([]byte, bool) {
	var on bool
	switch v {
	case "true", "1":
		on = true
	case "false", "0":
	default:
		return nil, false
	}
	words := map[bool]string{true: "true", false: "false"}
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

// stamped is t written as lit, a captured timestamp, was: its count of decimals and its offset, Z where it wrote Z.
func stamped(lit []byte, t time.Time) ([]byte, bool) {
	if len(lit) < 2 || lit[0] != '"' {
		return nil, false
	}
	was, err := time.Parse(time.RFC3339Nano, string(lit[1:len(lit)-1]))
	if err != nil {
		return nil, false
	}
	text := string(lit[1 : len(lit)-1])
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
// beside it, lessened by those left out. Members of one array are rebuilt from those kept, joined as the first two
// were.
func unlisted(body []byte, listed []Bound) []byte {
	arrays := map[string][]int{}
	for _, b := range listed {
		i := strings.LastIndexByte(b.Pointer, '/')
		n, err := strconv.Atoi(b.Pointer[i+1:])
		if i <= 0 || err != nil || n < 0 {
			continue
		}
		arrays[b.Pointer[:i]] = append(arrays[b.Pointer[:i]], n)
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

// number is v, a plain decimal, written over the captured literal lit in form, and whether form writes it: as
// captured keeps lit's JSON type and its count of decimals, rounding half away from zero; shortest writes a number in
// the fewest digits; an integer string writes a string of v rounded. Over a null, which shows no form, v is written
// as it reads, shortest where the form is. A literal in exponent form keeps that form, its
// mantissa's decimals, its exponent's sign and digits; shortest drops its mantissa's trailing zeros. A literal that is
// not a number, or a string where a number is wanted, is not written.
func number(form profile.Number, lit []byte, v string) ([]byte, bool) {
	quoted := len(lit) > 1 && lit[0] == '"' && lit[len(lit)-1] == '"'
	inner := string(lit)
	if quoted {
		inner = string(lit[1 : len(lit)-1])
	}
	if !decimal(v) || form == profile.Shortest && quoted {
		return nil, false
	}
	if string(lit) == "null" {
		switch form {
		case profile.IntString:
			return []byte(`"` + rounded(v, 0) + `"`), true
		case profile.Shortest:
			if strings.Contains(v, ".") {
				v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
			}
		}
		return []byte(rounded(v, decimals(v))), true
	}
	if e, ok := exponentOf(inner); ok && !quoted && form != profile.IntString {
		return []byte(e.write(v, form == profile.Shortest)), true
	}
	if !decimal(inner) {
		return nil, false
	}
	if form == profile.IntString {
		return []byte(`"` + rounded(v, 0) + `"`), true
	}
	text := rounded(v, decimals(inner))
	if form == profile.Shortest {
		if strings.Contains(v, ".") {
			v = strings.TrimSuffix(strings.TrimRight(v, "0"), ".")
		}
		text = rounded(v, decimals(v))
	}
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

// maxShift bounds the exponent a value in exponent form may have, so its plain form stays short.
const maxShift = 400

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
