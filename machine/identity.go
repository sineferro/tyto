// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// kinds are the numbers that a new part has others of beside its serial number, and how many hex digits each has.
var kinds = map[statekey.NumberKind]int{
	statekey.UUIDKind:     identity.UUIDDigits,
	statekey.NodeGUIDKind: identity.GUIDDigits,
	statekey.PortGUIDKind: identity.GUIDDigits,
	statekey.MACKind:      identity.MACDigits,
}

// members are the kinds of the numbers that a resource shows, by the ends of the names of the members that show them.
var members = map[string]statekey.NumberKind{"SerialNumber": statekey.SerialKind, "PartNumber": statekey.PartNumberKind,
	"UUID": statekey.UUIDKind, "MACAddress": statekey.MACKind, "MACAddresses": statekey.MACKind}

// KindOf is the kind of the number at k, a part's or that of a place, which its member tells, or the list that it is in.
func KindOf(k statekey.Key) statekey.NumberKind {
	if part, f, _ := k.Identity(); part != "" {
		return f
	}
	_, pointer, _ := strings.Cut(k.Name(), "#")
	member := strings.TrimRight(pointer, "/0123456789")
	for end, f := range members {
		if strings.HasSuffix(member, end) {
			return f
		}
	}
	return statekey.NoNumber
}

// IsNumber says whether k holds a number that tells one piece of hardware from another, or its model.
func IsNumber(k statekey.Key) bool { return KindOf(k) != statekey.NoNumber }

// WrittenAs is the number that text has, both it and like being at places of k, as like is written: its notation, its case and
// what is around it. It is like where that has the same number, and text where either has none. Any other text, as a serial
// number, has the blanks that pad like to its width, and is cut by none.
func WrittenAs(k statekey.Key, like, text string) string {
	f := KindOf(k)
	if kinds[f] == 0 {
		return padded(like, unpadded(text))
	}
	before, was, after := identity.In(like, kinds[f])
	_, number, _ := identity.In(text, kinds[f])
	switch digits := identity.Digits(number); {
	case was == "" || number == "":
		return text
	case identity.Digits(was) == digits:
		return like
	default:
		return before + identity.WriteAs(was, digits) + after
	}
}

func unpadded(text string) string { return strings.Trim(text, " ") }

func padded(like, text string) string {
	core := unpadded(like)
	before, after, _ := strings.Cut(like, core)
	switch {
	case text == core:
		return like
	case after != "":
		return fmt.Sprintf("%s%-*s", before, len(like)-len(before), text)
	case before != "":
		return fmt.Sprintf("%*s", len(like), text)
	}
	return text
}

// Parts are the numbers that the parts of a machine start with, by which those of a new part are worked out.
type Parts struct {
	signals map[string]platform.Signal
	begun   map[statekey.Key]Value
}

// PartsOf are the parts of a machine of hw that starts in the state start.
func PartsOf(hw *platform.Hardware, start map[statekey.Key]Value) Parts {
	p := Parts{hw.Signals, map[statekey.Key]Value{}}
	for k, v := range start {
		if part, _ := p.partOf(k); part != "" {
			p.begun[k] = v
		}
	}
	return p
}

// partOf is the part that k tells a fact of, and which, but for a name that a signal has.
func (p Parts) partOf(k statekey.Key) (string, statekey.NumberKind) {
	if _, signal := p.signals[k.Name()]; signal {
		return "", statekey.NoNumber
	}
	part, f, _ := k.Identity()
	return part, f
}

// kind is the kind of the number at k, a part's or that of a place, but for a name that a signal has.
func (p Parts) kind(k statekey.Key) statekey.NumberKind {
	if _, signal := p.signals[k.Name()]; signal {
		return statekey.NoNumber
	}
	return KindOf(k)
}

// digitsAt is the digits of the number that text has at k, "" for none.
func (p Parts) digitsAt(k statekey.Key, text string) string {
	_, number, _ := identity.In(text, kinds[p.kind(k)])
	return identity.Digits(number)
}

// Has says whether the part started with a number.
func (p Parts) Has(part string) bool {
	for k := range p.begun {
		if of, _ := p.partOf(k); of == part {
			return true
		}
	}
	return false
}

// Number is the number that text has at k as it tells one from another, and its class: digits, or the text of a serial number.
// There is none for a part number, which is the model's.
func (p Parts) Number(k statekey.Key, text string) (identity.Class, string) {
	switch p.kind(k) {
	case statekey.SerialKind:
		return identity.Serial, unpadded(text)
	case statekey.UUIDKind:
		return identity.UUID, p.digitsAt(k, text)
	case statekey.MACKind:
		return identity.MAC, p.digitsAt(k, text)
	case statekey.NodeGUIDKind, statekey.PortGUIDKind:
		return identity.Serial, p.digitsAt(k, text) // the class that a capture's GUIDs are drawn in
	}
	return "", ""
}

// Why a part may not have a number stated.
var (
	ErrNoRow  = errors.New("no row of the platform gives the part this number")
	ErrNumber = errors.New("the text is not one number of this kind, or is a placeholder")
	ErrGroup  = errors.New("the MAC address, or the one that the GUID is made from, is a group's, which no card has")
	ErrLong   = fmt.Errorf("the text is longer than %d bytes", statekey.MaxText)
	// ErrControl is a text that some place of a capture, as a header, could not hold.
	ErrControl = errors.New("the text has a control character")
)

// Bare is the number that text has at k, as it is written there and without what is around it.
func Bare(k statekey.Key, text string) string {
	if digits := kinds[KindOf(k)]; digits != 0 {
		if _, number, _ := identity.In(text, digits); number != "" {
			return number
		}
	}
	return unpadded(text)
}

// Check says why the machine may not start with text at k, or have it there in a new part: it has no number of a part there,
// or text is none of k's kind, with or without what is around the one of the start. A serial or part number is any text without
// control characters.
func (p Parts) Check(k statekey.Key, text string) error {
	was, began := p.begun[k]
	if !began {
		return ErrNoRow
	}
	return Fits(k, was.Text, text)
}

// Fits says why text may not be the number at k in place of was, a part's number or that of a place.
func Fits(k statekey.Key, was, text string) error {
	f := KindOf(k)
	if kinds[f] == 0 {
		return printable(text)
	}
	word, _, end := identity.In(was, kinds[f])
	before, number, after := identity.In(strings.TrimSuffix(strings.TrimPrefix(text, word), end), kinds[f])
	switch {
	case number == "" || before+after != "":
		return ErrNumber
	case group(AddressOf(number)):
		return ErrGroup
	}
	return nil
}

// printable says why no part has text as its serial or part number.
func printable(text string) error {
	switch {
	case len(text) > maxText:
		return ErrLong
	case unpadded(text) == "" || !savable(text):
		return ErrNumber
	case strings.ContainsFunc(text, unicode.IsControl):
		return ErrControl
	}
	return nil
}

// MayState says why a new part may not have text at k beside its serial number.
func (m *Core) MayState(component string, k statekey.Key, text string) error {
	return m.mayState(m.pub.cur.Load().Value, component, k, text)
}

func (m *Core) mayState(get func(statekey.Key) (Value, bool), component string, k statekey.Key, text string) error {
	part, f := m.parts.partOf(k)
	if part != component || f == statekey.SerialKind {
		return ErrNoRow
	}
	if _, held := get(k); held && f == statekey.PartNumberKind {
		// The part keeps it at a bundle that has no place for it, so a new part may bring one there too.
		return printable(text)
	}
	return m.parts.Check(k, text)
}

// renew gives the part that a puts in its identity: what a states, as the machine started with it written, and what identify
// gives. A part number that is not stated stays, as it is the model's, but for the part of the start. What the machine holds
// of the old part for another level goes, as that level has it drawn.
func (m *Core) renew(tx *txn, a Replace) {
	vals := maps.Collect(m.head.all())
	first := a.First || unpadded(a.Serial) == unpadded(tx.first.parts.begun[statekey.Serial(a.Component)].Text)
	var own []statekey.Key
	for k := range vals {
		part, f := m.parts.partOf(k)
		_, stated := a.Identity[k]
		if part == a.Component && (f != statekey.PartNumberKind || stated || first) {
			own = append(own, k)
			delete(vals, k)
		}
	}
	mark := statekey.Region(a.Component, statekey.Renewed)
	vals[statekey.Serial(a.Component)], vals[mark] = Value{Text: unpadded(a.Serial), Validity: Valid}, Value{Validity: Valid}
	if first {
		delete(vals, mark)
	}
	for k, text := range a.Identity {
		vals[k] = Value{Text: WrittenAs(k, m.parts.begun[k].Text, text), Validity: Valid}
	}
	tx.first.parts.identify(vals, m.seed)
	slices.Sort(own)
	for _, k := range own {
		if v, has := vals[k]; has {
			tx.put(k, v.Text)
		} else {
			tx.drop(k)
		}
	}
	if first {
		tx.clear(mark)
	} else {
		tx.put(mark, "")
	}
}

// identify gives vals, of a machine of the seed whose first parts have the numbers of p, each of these that vals lacks. It is
// that of the first part, or for one that was replaced, by one of another serial number, what renumber gives.
func (p Parts) identify(vals map[statekey.Key]Value, seed uint64) {
	lacked := map[string][]statekey.Key{}
	for k, v := range p.begun {
		if _, held := vals[k]; !held {
			part, _ := p.partOf(k)
			vals[k], lacked[part] = v, append(lacked[part], k)
		}
	}
	for _, part := range slices.Sorted(maps.Keys(lacked)) {
		serial := statekey.Serial(part)
		_, renewed := vals[statekey.Region(part, statekey.Renewed)]
		if renewed && unpadded(vals[serial].Text) != unpadded(p.begun[serial].Text) {
			p.replaced(vals, part, lacked[part], seed)
		}
	}
}

// renumber gives the part its numbers at the keys that it lacked, drawn by r's key where they follow none that vals has. The
// addresses that laid has under one maker's prefix all move by one distance, so that they stay as far apart as there: by
// that of the first that vals has, else by a draw from the key and the prefix alone. So a machine that started with only some
// of them comes to the same, where these are near to each other or the first is among them. An address that is made from one
// that vals has is so after too. No other is one that vals has, or that r has taken: where the distance leads to such a one,
// it is drawn.
func (p Parts) renumber(vals map[statekey.Key]Value, part string, lacked []statekey.Key, r renewal) {
	r.own, r.draws = p.laid(part), map[string]identity.CardAddress{}
	had := map[string]bool{}
	for k, v := range vals {
		if !slices.Contains(lacked, k) {
			had[AddressOf(p.digitsAt(k, v.Text))] = true
		}
	}
	if taken := r.taken; taken == nil {
		r.taken = func(address string) bool { return had[address] }
	} else {
		r.taken = func(address string) bool { return had[address] || taken(address) }
	}
	same, moves := map[identity.CardAddress]identity.CardAddress{}, map[string]identity.CardAddress{}
	for _, o := range slices.Backward(r.own) { // the first last, as it leads
		now, ok := identity.CardAddressIn(p.digitsAt(o.at, vals[o.at].Text), o.was)
		if !ok || slices.Contains(lacked, o.at) {
			continue
		}
		same[o.CardAddress] = now
		if !slices.Contains(r.still, o.at) {
			moves[o.Maker] = now.From(o.Count)
		}
	}
	for _, o := range r.own {
		if !slices.Contains(lacked, o.at) {
			continue
		}
		to, has := same[o.CardAddress]
		if !has || identity.Digits(to.As(o.was)) == "" {
			by, follows := moves[o.Maker]
			if to = o.Moved(by); !follows || !r.free(to, o.was) {
				to = r.draw(o)
			}
			same[o.CardAddress] = to
		}
		digits := to.As(o.was)
		had[AddressOf(digits)] = true
		vals[o.at] = Value{Text: WrittenAs(o.at, p.begun[o.at].Text, digits), Validity: Valid}
	}
}

// Numbers are the numbers that a node has in place of those that p started with: what is stated, which Check took, or Fits
// where it is a place's, written as the start has it, and what follows from that as in a new part. Where drawn, a part whose
// addresses are not near to each other gets them in a row besides, by the key. Nothing that follows or is drawn is an address
// that is taken.
func (p Parts) Numbers(stated map[statekey.Key]string, drawn bool, key []byte,
	taken func(address string) bool) map[statekey.Key]string {
	return p.numbers(stated, nil, drawn, key, taken)
}

// numbers is Numbers with the numbers at the keys of still as they are: no other follows one of these, and none is moved.
func (p Parts) numbers(stated map[statekey.Key]string, still []statekey.Key, drawn bool, key []byte,
	taken func(address string) bool) map[statekey.Key]string {
	vals, out := maps.Clone(p.begun), map[statekey.Key]string{}
	for k, text := range stated {
		out[k] = WrittenAs(k, p.begun[k].Text, text)
		vals[k] = Value{Text: out[k], Validity: Valid}
	}
	type follows struct {
		lacked []statekey.Key
		own    map[string]bool
	}
	parts := map[string]follows{}
	for k := range p.begun {
		part, _ := p.partOf(k)
		if _, has := parts[part]; has {
			continue
		}
		lacked, own := p.following(part, stated, drawn)
		lacked = slices.DeleteFunc(lacked, func(k statekey.Key) bool { return slices.Contains(still, k) })
		parts[part] = follows{lacked, own}
		for _, k := range lacked {
			delete(vals, k) // which leaves its address to the other parts
		}
	}
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		lacked, own := parts[part].lacked, parts[part].own
		p.renumber(vals, part, lacked, renewal{key: key, still: still, keepMaker: true, taken: func(address string) bool {
			// A machine that keeps the capture's numbers may move an address to where another of the part was.
			return taken(address) && (drawn || !own[address])
		}})
		for _, k := range lacked {
			out[k] = vals[k].Text
		}
	}
	return out
}

// following are the keys of the part whose numbers follow one stated, or that are drawn in a row, and the addresses that these
// and the stated ones leave.
func (p Parts) following(part string, stated map[statekey.Key]string, drawn bool) (lacked []statekey.Key, own map[string]bool) {
	laid, leads := p.laid(part), map[string]bool{}
	for _, o := range laid {
		_, alike := identity.CardAddressIn(p.digitsAt(o.at, stated[o.at]), o.was)
		leads[o.Maker] = leads[o.Maker] || alike || drawn && o.inRow
	}
	own = map[string]bool{}
	for _, o := range laid {
		if !leads[o.Maker] {
			continue
		}
		own[AddressOf(o.was)] = true
		if _, given := stated[o.at]; !given {
			lacked = append(lacked, o.at)
		}
	}
	return lacked, own
}

// Kept is the first of the keys stated, which Check took, whose address another part has at the start and has still, where the
// node is not drawn. So has another number of the part's own, unless one of the two is the card's and the other its port's.
func (p Parts) Kept(stated map[statekey.Key]string) (statekey.Key, bool) {
	addressAt := func(k statekey.Key, text string) string {
		if p.kind(k) == statekey.UUIDKind {
			return ""
		}
		return AddressOf(p.digitsAt(k, text))
	}
	stays := map[string][]statekey.Key{} // by address
	for k, v := range p.begun {
		part, _ := p.partOf(k)
		lacked, _ := p.following(part, stated, false)
		if _, given := stated[k]; !given && !slices.Contains(lacked, k) {
			stays[addressAt(k, v.Text)] = append(stays[addressAt(k, v.Text)], k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(stated)) {
		address := addressAt(k, stated[k])
		if address == addressAt(k, p.begun[k].Text) {
			continue
		}
		part, f := p.partOf(k)
		if slices.ContainsFunc(stays[address], func(at statekey.Key) bool {
			other, kind := p.partOf(at)
			return other != part || kind == f
		}) {
			return k, true
		}
	}
	return "", false
}

// Renames gives the function that writes a text of the capture as a node with these numbers shows it, where that text is the
// serial number of one of their keys at the start, in any case, or holds another number of theirs or one made from the same
// address. Exact is a text to be shown in its own case, as one that is not the start's is. A number that two keys started with,
// and that is not one number now, names neither, and a serial number that stays does so whatever number is in it.
func (p Parts) Renames(numbers map[statekey.Key]string) func(text string) (to string, exact, ok bool) {
	serial := func(text string) string { return strings.ToLower(unpadded(text)) }
	serials, digits := map[string]string{}, map[string]string{} // what each number became, "" for one that is not in numbers
	begun := map[string]bool{}                                  // the serial numbers, as the start writes them
	addresses := map[identity.CardAddress]identity.CardAddress{}
	for _, k := range slices.Sorted(maps.Keys(p.begun)) {
		became, was := digits, p.digitsAt(k, p.begun[k].Text)
		_, now := p.Number(k, numbers[k])
		if _, f := p.partOf(k); f == statekey.SerialKind {
			became, was = serials, serial(p.begun[k].Text)
			begun[unpadded(p.begun[k].Text)] = true
		}
		if was == "" { // as a part number's always is
			continue
		}
		if to, twice := became[was]; twice && to != now {
			now = ""
		}
		became[was] = now
		a, address := identity.CardAddressIn(was, was)
		b, alike := identity.CardAddressIn(now, was)
		if _, has := addresses[a]; address && alike && !has {
			addresses[a] = b
		}
	}
	return func(text string) (string, bool, bool) {
		if to, bound := serials[serial(text)]; bound {
			return to, !begun[to], to != ""
		}
		for _, n := range []int{identity.MACDigits, identity.GUIDDigits, identity.UUIDDigits} {
			before, number, after := identity.In(text, n)
			was := identity.Digits(number)
			to, bound := digits[was]
			if a, ok := identity.CardAddressIn(was, was); ok && !bound {
				if b, has := addresses[a]; has {
					to = b.As(was)
				}
			}
			if to != "" {
				return before + identity.WriteAs(number, to) + after, false, true
			}
		}
		return "", false, false
	}
}
