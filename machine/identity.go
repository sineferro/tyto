// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
)

// kinds are the numbers that a new part has others of beside its serial number, and how many hex digits each has.
var kinds = map[statekey.NumberKind]int{
	statekey.UUIDKind:     identity.UUIDDigits,
	statekey.NodeGUIDKind: identity.GUIDDigits,
	statekey.PortGUIDKind: identity.GUIDDigits,
	statekey.MACKind:      identity.MACDigits,
}

// WrittenAs is the number that text has, both it and like being at places of k, as like is written: its notation, its case and
// what is around it. It is like where that has the same number, and text where either has none. Any other text, as a serial
// number, has the blanks that pad like to its width, and is cut by none.
func WrittenAs(k statekey.Key, like, text string) string {
	_, f, _ := k.Identity()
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

// partOf is the part that k tells a fact of, and which, but for a name that a signal has.
func (m *Core) partOf(k statekey.Key) (string, statekey.NumberKind) {
	if _, signal := m.hw.Signals[k.Name()]; signal {
		return "", statekey.NoNumber
	}
	part, f, _ := k.Identity()
	return part, f
}

// digitsAt is the digits of the number that text has at k, "" for none.
func (m *Core) digitsAt(k statekey.Key, text string) string {
	_, f := m.partOf(k)
	_, number, _ := identity.In(text, kinds[f])
	return identity.Digits(number)
}

// mayState says whether a new part may have text at k: the machine started with a text there of the part, and text is a number
// of k's kind, with or without what is around that one, and an address a card's. A part number is any text.
func (m *Core) mayState(component string, k statekey.Key, text string) bool {
	part, f := m.partOf(k)
	was, began := m.begun[k]
	if f == statekey.PartNumberKind {
		// The part keeps it at a bundle that has no place for it, so a new part may bring one there too.
		_, held := m.head.Value(k)
		return (began || held) && part == component && unpadded(text) != "" && savable(text)
	}
	word, _, end := identity.In(was.Text, kinds[f])
	before, number, after := identity.In(strings.TrimSuffix(strings.TrimPrefix(text, word), end), kinds[f])
	return began && part == component && number != "" && before+after == "" &&
		(f != statekey.MACKind || strings.ContainsAny(identity.Digits(number)[1:2], "02468ace"))
}

// renew gives the part that a puts in its identity: what a states, as the machine started with it written, and what identify
// gives. A part number that is not stated stays, as it is the model's, but for the part of the start. What the machine holds
// of the old part for another level goes, as that level has it drawn.
func (m *Core) renew(tx *txn, a Replace) {
	vals := maps.Collect(m.head.all())
	first := unpadded(a.Serial) == unpadded(m.begun[statekey.Serial(a.Component)].Text)
	var own []statekey.Key
	for k := range vals {
		part, f := m.partOf(k)
		_, stated := a.Identity[k]
		if part == a.Component && (f != statekey.PartNumberKind || stated || first) {
			own = append(own, k)
			delete(vals, k)
		}
	}
	mark := statekey.Region(a.Component, statekey.Renewed)
	vals[statekey.Serial(a.Component)], vals[mark] = Value{Text: unpadded(a.Serial), Validity: Valid}, Value{Validity: Valid}
	for k, text := range a.Identity {
		vals[k] = Value{Text: WrittenAs(k, m.begun[k].Text, text), Validity: Valid}
	}
	m.identify(vals, m.seed)
	slices.Sort(own)
	for _, k := range own {
		if v, has := vals[k]; has {
			tx.put(k, v.Text)
		} else {
			tx.drop(k)
		}
	}
	tx.put(mark, "")
}

// identify gives vals, of a machine of the seed, each number that this machine started with and that vals lacks. It is that of
// the start, or for a part that was replaced, by one of another serial number, what renumber gives.
func (m *Core) identify(vals map[statekey.Key]Value, seed uint64) {
	lacked := map[string][]statekey.Key{}
	for k, v := range m.begun {
		if _, held := vals[k]; !held {
			part, _ := m.partOf(k)
			vals[k], lacked[part] = v, append(lacked[part], k)
		}
	}
	for _, part := range slices.Sorted(maps.Keys(lacked)) {
		serial := statekey.Serial(part)
		_, renewed := vals[statekey.Region(part, statekey.Renewed)]
		if renewed && unpadded(vals[serial].Text) != unpadded(m.begun[serial].Text) {
			key := framing.Seed([]byte(strconv.FormatUint(seed, 10)), "replace", vals[serial].Text)
			m.renumber(vals, part, lacked[part], key)
		}
	}
}

// renumber gives the part its numbers at the keys that it lacked. The addresses of one maker's prefix all move by one distance,
// so that they stay as far apart as they were: by that of the lowest that vals has, else by a draw from the key and the prefix
// alone. So a machine that started with only some of them comes to the same. An address that is made from one that vals has is
// so after too. No other is one that vals has: where the distance leads to such a one, it is drawn.
func (m *Core) renumber(vals map[statekey.Key]Value, part string, lacked []statekey.Key, key []byte) {
	r := renewal{key: key, taken: map[string]bool{}, draws: map[string]identity.CardAddress{}}
	for k, v := range vals {
		was, now := m.digitsAt(k, m.begun[k].Text), m.digitsAt(k, v.Text)
		of, _ := m.partOf(k)
		if a, ok := identity.CardAddressIn(was, was); ok && of == part {
			r.own = append(r.own, own{k, was, a})
		}
		if !slices.Contains(lacked, k) {
			r.taken[addressOf(now)] = true
		}
	}
	slices.SortFunc(r.own, func(a, b own) int {
		return cmp.Or(cmp.Compare(a.Maker, b.Maker), cmp.Compare(a.Count, b.Count), cmp.Compare(len(a.was), len(b.was)),
			cmp.Compare(a.at, b.at))
	})
	same, moves := map[identity.CardAddress]identity.CardAddress{}, map[string]identity.CardAddress{}
	for _, o := range slices.Backward(r.own) { // the lowest last, as it goes first
		now, ok := identity.CardAddressIn(m.digitsAt(o.at, vals[o.at].Text), o.was)
		if ok && !slices.Contains(lacked, o.at) {
			same[o.CardAddress], moves[o.Maker] = now, now.From(o.Count)
		}
	}
	for _, o := range r.own {
		if !slices.Contains(lacked, o.at) {
			continue
		}
		to, has := same[o.CardAddress]
		if !has || !cards(to.As(o.was)) {
			by, follows := moves[o.Maker]
			if to = o.Moved(by); !follows || !r.free(to, o.was) {
				to = r.draw(o)
			}
			same[o.CardAddress] = to
		}
		digits := to.As(o.was)
		r.taken[addressOf(digits)] = true
		vals[o.at] = Value{Text: WrittenAs(o.at, m.begun[o.at].Text, digits), Validity: Valid}
	}
}
