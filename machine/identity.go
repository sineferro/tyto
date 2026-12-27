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

// kinds are the numbers that a new part has others of beside its serial number: how many hex digits each has, and the class that
// it is drawn as.
var kinds = map[statekey.NumberKind]struct {
	digits int
	class  identity.Class
}{
	statekey.UUIDKind:     {identity.UUIDDigits, identity.UUID},
	statekey.NodeGUIDKind: {identity.GUIDDigits, identity.Serial},
	statekey.PortGUIDKind: {identity.GUIDDigits, identity.Serial},
	statekey.MACKind:      {identity.MACDigits, identity.MAC},
}

// WrittenAs is the number that text has, both it and like being at places of k, as like is written: its notation, its case and
// what is around it. It is like where that has the same number, and text where either has none. Any other text, as a serial
// number, has the blanks that pad like to its width, and is cut by none.
func WrittenAs(k statekey.Key, like, text string) string {
	_, f, _ := k.Identity()
	if kinds[f].digits == 0 {
		return padded(like, unpadded(text))
	}
	before, was, after := identity.In(like, kinds[f].digits)
	_, number, _ := identity.In(text, kinds[f].digits)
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
	_, number, _ := identity.In(text, kinds[f].digits)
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
	word, _, end := identity.In(was.Text, kinds[f].digits)
	before, number, after := identity.In(strings.TrimSuffix(strings.TrimPrefix(text, word), end), kinds[f].digits)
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
// the start, or for a part that was replaced, by one of another serial number, a draw from the seed, that serial number and the
// number of the start, so that a part put in again has the numbers that it had. A number that the part has at two places it has
// at both after. No draw gives a number that vals has.
func (m *Core) identify(vals map[statekey.Key]Value, seed uint64) {
	lacked, own := map[string][]statekey.Key{}, map[string][]statekey.Key{}
	for _, k := range slices.Sorted(maps.Keys(m.begun)) {
		part, _ := m.partOf(k)
		if _, held := vals[k]; !held {
			vals[k], lacked[part] = m.begun[k], append(lacked[part], k)
		}
		if m.digitsAt(k, m.begun[k].Text) != "" {
			own[part] = append(own[part], k)
		}
	}
	for _, part := range slices.Sorted(maps.Keys(lacked)) {
		serial := statekey.Serial(part)
		_, renewed := vals[statekey.Region(part, statekey.Renewed)]
		if !renewed || unpadded(vals[serial].Text) == unpadded(m.begun[serial].Text) {
			continue
		}
		taken, had := map[string]bool{}, map[string]string{}
		for k, v := range vals {
			if of, _ := m.partOf(k); of != part {
				taken[m.digitsAt(k, v.Text)] = true
			}
		}
		// All the part's numbers are drawn, those that it has too: one is made from another, and it may have come by some alone.
		key := framing.Seed([]byte(strconv.FormatUint(seed, 10)), "replace", vals[serial].Text)
		drawn, stated := m.draw(key, own[part], taken), false
		for i, k := range own[part] {
			if has := m.digitsAt(k, vals[k].Text); !slices.Contains(lacked[part], k) {
				had[m.digitsAt(k, m.begun[k].Text)] = has
				if has != drawn[i] {
					taken[has], stated = true, true
				}
			}
		}
		if stated {
			drawn = m.draw(key, own[part], taken)
		}
		for i, k := range own[part] {
			if slices.Contains(lacked[part], k) {
				was := m.begun[k].Text
				vals[k] = Value{Text: WrittenAs(k, was, cmp.Or(had[m.digitsAt(k, was)], drawn[i])), Validity: Valid}
			}
		}
	}
}

// draw is the digits by key of the numbers that the machine started with at each of keys, none of them taken.
func (m *Core) draw(key []byte, keys []statekey.Key, taken map[string]bool) []string {
	old := make([]identity.Original, len(keys))
	for i, k := range keys {
		_, f := m.partOf(k)
		old[i] = identity.Original{Class: kinds[f].class, Value: m.digitsAt(k, m.begun[k].Text)}
	}
	// A machine holds too few numbers for a draw to find none left.
	drawn, _ := identity.Pseudonyms(key, old, identity.Options{ReplaceOUI: true, WholeMAC: true,
		Taken: func(_ identity.Class, digits string) bool { return taken[digits] }})
	return drawn
}
