// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/internal/natural"
)

const local = "025a5a" // the prefix of a drawn MAC address, a locally administered one

// AddressOf is the digits of the address that number is in any notation, or that it is made from, by which a MAC address and the
// GUIDs made from it are one. It is number itself where that is none.
func AddressOf(number string) string {
	digits := identity.Digits(number)
	if a, ok := identity.CardAddressIn(digits, digits); ok {
		return a.String()
	}
	return number
}

// group says whether the digits are the MAC address of a group.
func group(digits string) bool {
	return len(digits) == identity.MACDigits && !strings.ContainsAny(digits[1:2], "02468ace")
}

// own is a number that a part had at the start, and its address as laid has it.
type own struct {
	at    statekey.Key
	was   string
	inRow bool // the addresses are numbered in a row, as they were not near to each other
	identity.CardAddress
}

// near is how many counts apart no two addresses of a part may be, for their distances to be a card's own. Two that are drawn
// by themselves, as a sanitizer draws them, are nearer once in some 32,000 times.
const near = 256

// laid are the numbers of the part with the addresses that they are renumbered by, in the order in which they lead. Addresses
// that are near to each other have their own, from the lowest. Others count in a row from the first: the MAC addresses by
// their ports' names as a person counts, and then the GUIDs that are made from none of them, the ports' and the card's. GUIDs
// that are made from no MAC address have a row of their own, as nothing says how one would follow an address.
func (p Parts) laid(part string) []own {
	kindOf := func(o own) statekey.NumberKind { _, kind := p.partOf(o.at); return kind }
	by := map[int][]own{} // by the digits of the maker's prefix, which tell the three forms
	for k, v := range p.begun {
		of, _ := p.partOf(k)
		was := p.digitsAt(k, v.Text)
		if a, ok := identity.CardAddressIn(was, was); ok && of == part {
			by[len(a.Maker)] = append(by[len(a.Maker)], own{at: k, was: was, CardAddress: a})
		}
	}
	var out []own
	for _, digits := range slices.Sorted(maps.Keys(by)) {
		group := by[digits]
		if together(group) {
			slices.SortFunc(group, func(a, b own) int {
				return cmp.Or(cmp.Compare(a.Maker, b.Maker), cmp.Compare(a.Count, b.Count), cmp.Compare(len(a.was), len(b.was)),
					cmp.Compare(a.at, b.at))
			})
			out = append(out, group...)
			continue
		}
		slices.SortFunc(group, func(a, b own) int {
			_, _, x := a.at.Identity()
			_, _, y := b.at.Identity()
			return cmp.Or(cmp.Compare(kindOf(b), kindOf(a)), natural.Compare(x, y))
		})
		next, row := group[0].CardAddress, map[identity.CardAddress]identity.CardAddress{}
		for _, o := range group {
			if _, has := row[o.CardAddress]; !has {
				row[o.CardAddress] = next
				next = next.Moved(identity.CardAddress{Maker: next.Maker, Count: 1})
			}
			o.inRow, o.CardAddress = true, row[o.CardAddress]
			out = append(out, o)
		}
	}
	return out
}

// together says whether the addresses are of one maker and near to each other, the count going round.
func together(group []own) bool {
	return !slices.ContainsFunc(group, func(a own) bool {
		return slices.ContainsFunc(group, func(b own) bool {
			return a.Maker != b.Maker || min(a.From(b.Count).Count, b.From(a.Count).Count) >= near
		})
	})
}

// renewal is what the numbers of a new part are drawn by.
type renewal struct {
	key       []byte
	keepMaker bool // a MAC address that is drawn keeps its maker's prefix
	own       []own
	still     []statekey.Key                  // whose numbers lead no other
	taken     func(address string) bool       // whether another has the address, by its own digits
	draws     map[string]identity.CardAddress // the moves drawn, by the maker's prefix
}

// free says whether the part may be given the number that is made from a as like is from its own.
func (r *renewal) free(a identity.CardAddress, like string) bool {
	digits := a.As(like)
	return !r.taken(AddressOf(digits)) && identity.Digits(digits) != ""
}

// draw is the address drawn for o: by the first move that leaves every address of its maker's prefix free.
func (r *renewal) draw(o own) identity.CardAddress {
	if len(o.was) == identity.UUIDDigits {
		// A machine holds too few numbers for a draw to find none left.
		drawn, _ := identity.Pseudonyms(r.key, []identity.Original{{Class: identity.UUID, Value: o.was}},
			identity.Options{Taken: func(_ identity.Class, digits string) bool { return r.taken(digits) }})
		return identity.CardAddress{Maker: drawn[0]}
	}
	by, has := r.draws[o.Maker]
	for n := 0; !has; n++ {
		sum := framing.Seed(r.key, "address", o.Maker, strconv.Itoa(n))
		by = identity.CardAddress{Maker: local, Count: binary.BigEndian.Uint32(sum) % (1 << 24)}
		if len(o.Maker) != len(local) {
			by.Maker = hex.EncodeToString(sum[4:])[:len(o.Maker)]
		} else if r.keepMaker && !group(o.String()) { // which a capture may show, and no card has
			by.Maker = o.Maker
		}
		has = !slices.ContainsFunc(r.own, func(x own) bool { return x.Maker == o.Maker && !r.free(x.Moved(by), x.was) })
	}
	r.draws[o.Maker] = by
	return o.Moved(by)
}
