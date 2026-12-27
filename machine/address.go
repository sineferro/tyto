// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
)

const local = "025a5a" // the prefix of a drawn MAC address, a locally administered one

// addressOf is the digits of the address in digits, by which a MAC address and the GUIDs made from it are one.
func addressOf(digits string) string {
	a, _ := identity.CardAddressIn(digits, digits)
	return a.String()
}

// cards says whether a card may have the number of digits, which is no placeholder, nor the MAC address of a group.
func cards(digits string) bool {
	return identity.Digits(digits) != "" && (len(digits) != identity.MACDigits || strings.ContainsAny(digits[1:2], "02468ace"))
}

// own is a number that a part had at the start, and its address.
type own struct {
	at  statekey.Key
	was string
	identity.CardAddress
}

// renewal is what the numbers of a new part are drawn by.
type renewal struct {
	key   []byte
	own   []own
	taken map[string]bool                 // each address that the machine has, by its own digits
	draws map[string]identity.CardAddress // the moves drawn, by the maker's prefix
}

// free says whether the part may be given the number that is made from a as like is from its own.
func (r *renewal) free(a identity.CardAddress, like string) bool {
	digits := a.As(like)
	return !r.taken[addressOf(digits)] && cards(digits)
}

// draw is the address drawn for o: by the first move that leaves every address of its maker's prefix free.
func (r *renewal) draw(o own) identity.CardAddress {
	if len(o.was) == identity.UUIDDigits {
		// A machine holds too few numbers for a draw to find none left.
		drawn, _ := identity.Pseudonyms(r.key, []identity.Original{{Class: identity.UUID, Value: o.was}},
			identity.Options{Taken: func(_ identity.Class, digits string) bool { return r.taken[digits] }})
		return identity.CardAddress{Maker: drawn[0]}
	}
	by, has := r.draws[o.Maker]
	for n := 0; !has; n++ {
		sum := framing.Seed(r.key, "address", o.Maker, strconv.Itoa(n))
		by = identity.CardAddress{Maker: local, Count: binary.BigEndian.Uint32(sum) % (1 << 24)}
		if len(o.Maker) != len(local) {
			by.Maker = hex.EncodeToString(sum[4:])[:len(o.Maker)]
		}
		has = !slices.ContainsFunc(r.own, func(x own) bool { return x.Maker == o.Maker && !r.free(x.Moved(by), x.was) })
	}
	r.draws[o.Maker] = by
	return o.Moved(by)
}
