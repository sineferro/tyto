// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
)

const (
	countDigits = 6 // the last digits of an address, by which a maker counts
	counts      = 1 << (4 * countDigits)
	local       = "025a5a" // the prefix of a drawn MAC address, a locally administered one
)

// address is a MAC address, or a GUID, which is the MAC address that it is made from where it has 0300 or fffe in its middle:
// what the maker has before its count, and the count. A UUID is all maker, as no other is counted from it.
type address struct {
	maker string
	count uint32
}

// addressIn is the address in digits, which are made from it as like is from its own. There is none where they are not.
func addressIn(digits, like string) (address, bool) {
	if len(digits) != len(like) || digits == "" {
		return address{}, false
	}
	if len(digits) == identity.UUIDDigits {
		return address{maker: digits}, true
	}
	maker, count := digits[:len(digits)-countDigits], digits[len(digits)-countDigits:]
	if middle := middleOf(like); middle != "" {
		if middleOf(digits) != middle {
			return address{}, false
		}
		maker = turned(maker[:identity.MACDigits-countDigits], like)
	}
	n, err := strconv.ParseUint(count, 16, 32)
	return address{maker, uint32(n)}, err == nil
}

// addressOf is the digits of the address in digits, by which a MAC address and the GUIDs made from it are one.
func addressOf(digits string) string {
	a, _ := addressIn(digits, digits)
	return a.String()
}

// as is the digits that are made from a as like is from its own address.
func (a address) as(like string) string {
	if middle := middleOf(like); middle != "" {
		a.maker = turned(a.maker, like) + middle
	}
	return a.String()
}

func (a address) String() string {
	if len(a.maker) == identity.UUIDDigits {
		return a.maker
	}
	return fmt.Sprintf("%s%0*x", a.maker, countDigits, a.count)
}

// moved is a after a move, which is the prefix that it leads to and how far. The count goes round, so the prefix never changes.
func (a address) moved(by address) address {
	return address{by.maker, (a.count + by.count) % counts}
}

// less is the move that led to a from the count was.
func (a address) less(was uint32) address {
	return address{a.maker, (a.count - was) % counts}
}

// middleOf is what a GUID that is made from a MAC address has in the middle of that, "" for any other number.
func middleOf(digits string) string {
	if len(digits) == identity.GUIDDigits && (digits[6:10] == "0300" || digits[6:10] == "fffe") {
		return digits[6:10]
	}
	return ""
}

// turned is maker with the bit of a locally administered address turned, if like is an EUI-64 that has it set: a maker's own
// address has it clear.
func turned(maker, like string) string {
	const bit = 2
	first, _ := strconv.ParseUint(maker[:2], 16, 8)
	was, _ := strconv.ParseUint(like[:2], 16, 8)
	if middleOf(like) != "fffe" || was&bit == 0 {
		return maker
	}
	return fmt.Sprintf("%02x%s", first^bit, maker[2:])
}

// cards says whether a card may have the number of digits, which is no placeholder, nor the MAC address of a group.
func cards(digits string) bool {
	return identity.Digits(digits) != "" && (len(digits) != identity.MACDigits || strings.ContainsAny(digits[1:2], "02468ace"))
}

// own is a number that a part had at the start, and its address.
type own struct {
	at  statekey.Key
	was string
	address
}

// renewal is what the numbers of a new part are drawn by.
type renewal struct {
	key   []byte
	own   []own
	taken map[string]bool    // each address that the machine has, by its own digits
	draws map[string]address // the moves drawn, by the maker's prefix
}

// free says whether the part may be given the number that is made from a as like is from its own.
func (r *renewal) free(a address, like string) bool {
	digits := a.as(like)
	return !r.taken[addressOf(digits)] && cards(digits)
}

// draw is the address drawn for o: by the first move that leaves every address of its maker's prefix free.
func (r *renewal) draw(o own) address {
	if len(o.was) == identity.UUIDDigits {
		// A machine holds too few numbers for a draw to find none left.
		drawn, _ := identity.Pseudonyms(r.key, []identity.Original{{Class: identity.UUID, Value: o.was}},
			identity.Options{Taken: func(_ identity.Class, digits string) bool { return r.taken[digits] }})
		return address{maker: drawn[0]}
	}
	by, has := r.draws[o.maker]
	for n := 0; !has; n++ {
		sum := framing.Seed(r.key, "address", o.maker, strconv.Itoa(n))
		by = address{local, binary.BigEndian.Uint32(sum) % counts}
		if len(o.maker) != len(local) {
			by.maker = hex.EncodeToString(sum[4:])[:len(o.maker)]
		}
		has = !slices.ContainsFunc(r.own, func(x own) bool { return x.maker == o.maker && !r.free(x.moved(by), x.was) })
	}
	r.draws[o.maker] = by
	return o.moved(by)
}
