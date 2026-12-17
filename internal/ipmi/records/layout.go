// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"fmt"

	"github.com/sineferro/tyto/internal/ipmi"
)

// layout goes through the bytes of a record by the one description of them, which either writes them from the fields or
// reads the fields from them. A value that does not fit is noted in writing alone: what is read is written again, so it
// shows there.
type layout struct {
	b       []byte
	reading bool
	at      int    // the next byte to read
	short   bool   // reading came to the end before the record did
	misfit  string // the first field written whose value does not fit
}

// part is some bits of a byte: a number, a flag, or neither, which is bits that always hold the same.
type part struct {
	name   string
	width  int
	most   uint8 // the greatest value that the specification does not reserve
	number *uint8
	flag   *bool
	always uint8
}

func number(name string, width int, most uint8, v *uint8) part {
	return part{name: name, width: width, most: most, number: v}
}

// bits is a number of which every value can be, or a piece of one that was judged whole.
func bits(width int, v *uint8) part { return number("", width, 0xff, v) }

func whole(v *uint8) part { return bits(8, v) }

func flag(v *bool) part { return part{width: 1, flag: v} }

func always(width int, v uint8) part { return part{width: width, always: v} }

// byte is the next byte, its parts from the most significant bit down.
func (l *layout) byte(parts ...part) {
	var b uint8
	if l.reading {
		if l.at >= len(l.b) {
			l.short = true
			return
		}
		b = l.b[l.at]
		l.at++
	}
	shift := 8
	for _, p := range parts {
		shift -= p.width
		v := b >> shift & (1<<p.width - 1)
		switch {
		case l.reading && p.number != nil:
			*p.number = v
		case l.reading && p.flag != nil:
			*p.flag = v != 0
		case l.reading:
		case p.number != nil:
			l.fit(p.name, *p.number <= p.most)
			b |= *p.number << shift
		case p.flag != nil && *p.flag:
			b |= 1 << shift
		default:
			b |= p.always << shift
		}
	}
	if !l.reading {
		l.b = append(l.b, b)
	}
}

func (l *layout) fit(name string, fits bool) {
	if !fits && l.misfit == "" {
		l.misfit = name
	}
}

// reserved is n bytes that are written as zero.
func (l *layout) reserved(n int) {
	for range n {
		l.byte(always(8, 0))
	}
}

// mask is the next two bytes, the less significant first, of which only the bits of allowed may be set.
func (l *layout) mask(name string, allowed uint16, v *uint16) {
	low, high := uint8(*v&0xff), uint8(*v>>8)
	l.fit(name, *v&^allowed == 0)
	l.byte(whole(&low))
	l.byte(whole(&high))
	if l.reading {
		*v = uint16(high)<<8 | uint16(low)
	}
}

// id is the string that ends a record, behind its type/length byte.
func (l *layout) id(v *string) {
	const most = 16
	if !l.reading {
		b, fits := appendText(l.b, *v, most)
		l.fit("id string", fits)
		l.b = b
		return
	}
	var n uint8
	l.byte(always(3, 0), bits(5, &n))
	if l.short || int(n) > len(l.b)-l.at {
		l.short = true
		return
	}
	*v = text(l.b[l.at:][:n])
	l.at += int(n)
}

// latin1 is the type of a type/length byte that says that the text is 8-bit ASCII and Latin-1.
const latin1 = 0xc0

// appendText appends a text of at most most bytes behind its type/length byte, and says whether it can be one: a length
// of one is reserved, and in a FRU area it is the end mark.
func appendText(b []byte, s string, most int) ([]byte, bool) {
	at := len(b)
	b = append(b, latin1)
	for _, r := range s {
		if r > 0xff {
			return b, false
		}
		b = append(b, uint8(r&0xff))
	}
	n := len(b) - at - 1
	b[at] |= uint8(n & 0x3f)
	return b, n != 1 && n <= most
}

// text is the string that the Latin-1 bytes of b say.
func text(b []byte) string {
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

func malformed(rule string) error { return fmt.Errorf("%w: %s", ipmi.ErrMalformed, rule) }

func unserved(what string) error { return fmt.Errorf("%w: %s", ipmi.ErrUnserved, what) }

func misfit(field string) error { return fmt.Errorf("%w: %s", ipmi.ErrValue, field) }

// errForm refuses what is whole, and says something that its fields here cannot.
var errForm = unserved("a form that is not written here")
