// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
)

// Renumber gives the hardware that the machine has other numbers. It is the same hardware: nothing is reseated or loses power,
// and nothing else that the machine holds changes. Numbers are by the keys of parts, whose addresses follow one another as those
// of a new part do, by how far apart they are now, and by the keys of places that show a number of no part. The machine holds one
// of these from then on. A part's number that is given as it is stays so, and leads no other.
//
// Of is the component that brings the number of a place with it, as a controller does its own, by the keys of the places. It
// gives nothing a number.
type Renumber struct {
	Numbers map[statekey.Key]string
	Of      map[statekey.Key]string
}

// TooManyNumbers is the constraint that refuses a Renumber or a Replace after which the machine would hold more than it may.
const TooManyNumbers = "too-many-numbers"

func (a Renumber) form(m *Core, _ Source) (scope, bool) {
	held := m.numbered(m.head)
	for k, text := range a.Numbers {
		if part, _ := held.partOf(k); part != "" && held.Takes(k, text) != nil || part == "" && !m.placed(k, text) {
			return scope{}, false
		}
	}
	return scope{}, len(a.Numbers) > 0
}

// placed says whether the machine may hold text as the number at a place, whose key k is.
func (m *Core) placed(k statekey.Key, text string) bool {
	_, signal := m.hw.Signals[k.Name()]
	part, _, _ := k.Identity()
	return !signal && part == "" && IsNumber(k) && Fits(k, text, text) == nil
}

func (a Renumber) do(m *Core, tx *txn, _ Source) Result {
	held, own := m.numbered(m.head), map[statekey.Key]string{}
	var still []statekey.Key
	now := map[statekey.Key]string{}
	for k, text := range a.Numbers {
		switch _, of := held.begun[k]; {
		case !of:
			now[k] = WrittenAs(k, m.head.text(k), text)
		case held.Is(k, text):
			still = append(still, k)
		default:
			own[k] = text
		}
	}
	key := framing.Seed([]byte(strconv.FormatUint(m.seed, 10)), "renumber")
	maps.Copy(now, held.numbers(own, still, false, key, func(string) bool { return false }))
	setUp := map[statekey.Key]string{}
	for _, k := range slices.Sorted(maps.Keys(now)) {
		if v, has := m.head.Value(k); has && v.Text == now[k] {
			continue
		}
		tx.put(k, now[k])
		tx.put(Renumbered(k), "")
		part, _ := held.partOf(k)
		if of := a.Of[k]; of != "" {
			part = of
			m.reserial(tx, of, k, now[k])
		}
		if _, renewed := m.head.Value(statekey.Region(part, statekey.Renewed)); !tx.first.frozen && !renewed {
			setUp[k] = now[k]
		}
	}
	if len(setUp) > 0 {
		m.rebase(tx, setUp)
	}
	if tx.crowded() {
		return refused(TooManyNumbers)
	}
	return Result{}
}

// crowded says whether the machine would hold more numbers after t than a snapshot can.
func (t *txn) crowded() bool {
	quantities := 0
	count := func(k statekey.Key, by int) {
		if k.Class() == statekey.QuantityKey && k != settledKey {
			quantities += by
		}
	}
	for k := range t.base.all() {
		count(k, 1)
	}
	for _, k := range t.order {
		_, had := t.base.Value(k)
		switch _, has := t.get(k); {
		case has && !had:
			count(k, 1)
		case had && !has:
			count(k, -1)
		}
	}
	return quantities > maxQuantities
}

// reserial has the serial number that the machine holds of a controller no row gives one be the one that its place at k now has.
func (m *Core) reserial(tx *txn, of string, k statekey.Key, text string) {
	serial := statekey.Serial(of)
	_, held := m.head.Value(serial)
	if _, row := m.parts.begun[serial]; held && !row && KindOf(k) == statekey.SerialKind {
		tx.put(serial, unpadded(text))
	}
}

const renumbered = ".renumbered"

// Renumbered is the key that the machine holds, for its own use, once a Renumber changed the number at k, or for a number of a
// part, any of that part's. Until then a place that no row binds shows what was captured there.
func Renumbered(k statekey.Key) statekey.Key {
	if part, _, _ := k.Identity(); part != "" {
		return statekey.Quantity(part + renumbered)
	}
	return statekey.Quantity(k.Name() + renumbered)
}

// IsMark says whether k is a key for the machine's own use, which no one is told of: that a part was replaced, or a number
// changed.
func IsMark(k statekey.Key) bool {
	p := k.Parts()
	return p.Class == statekey.RegionKey && p.Name == statekey.Renewed ||
		p.Class == statekey.QuantityKey && strings.HasSuffix(k.Name(), renumbered)
}

// Numbered are the numbers that the machine's parts have now and may have others in place of.
func (m *Core) Numbered() Parts { return m.numbered(m.pub.cur.Load()) }

func (m *Core) numbered(v *view) Parts {
	p := PartsOf(m.hw, maps.Collect(v.all()))
	maps.DeleteFunc(p.begun, func(k statekey.Key, _ Value) bool {
		_, f := p.partOf(k)
		_, began := m.parts.begun[k]
		return !began && f != statekey.PartNumberKind // which a part keeps where the level has no place for it
	})
	return p
}

// All is each number by its key, without the blanks that pad it.
func (p Parts) All() iter.Seq2[statekey.Key, string] {
	return func(yield func(statekey.Key, string) bool) {
		for k, v := range p.begun {
			if !yield(k, unpadded(v.Text)) {
				return
			}
		}
	}
}

// Takes says why a part that has these numbers may not have text at k, as Check does. It may always have what it has.
func (p Parts) Takes(k statekey.Key, text string) error {
	if p.Is(k, text) {
		return nil
	}
	return p.Check(k, text)
}

// Is says whether text is the number that a part has at k already.
func (p Parts) Is(k statekey.Key, text string) bool {
	was, has := p.begun[k]
	return has && Same(k, was.Text, text)
}

// Same says whether text is the number at k that was is, in whatever notation, and whatever blanks pad either.
func Same(k statekey.Key, was, text string) bool {
	return unpadded(WrittenAs(k, was, text)) == unpadded(was)
}
