// SPDX-License-Identifier: BSD-3-Clause

package efivars

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	maxTitle = 512 // UTF-16 units
	maxNodes = 32
)

// Option is a boot entry, the data of a variable Boot followed by its number.
type Option struct {
	Number     uint16 // of the variable; not part of its data
	Attributes uint32 // of the entry
	Title      string
	Path       Path
	Data       []byte
}

// Bytes is the data of the entry's variable.
func (o Option) Bytes() []byte {
	b := le.AppendUint32(nil, o.Attributes)
	b = le.AppendUint16(b, uint16(len(o.Path))) //nolint:gosec // a path that was parsed
	b = append(b, diskName(o.Title)...)
	return append(append(b, o.Path...), o.Data...)
}

// ParseOption reads the data of a boot entry. Its number is left to the caller.
func ParseOption(b []byte) (Option, error) {
	if len(b) < 6 {
		return Option{}, ErrMalformed
	}
	o := Option{Attributes: le.Uint32(b)}
	pathLen, b := int(le.Uint16(b[4:])), b[6:]
	var title []uint16
	for {
		if len(b) < 2 {
			return Option{}, ErrMalformed
		}
		c := le.Uint16(b)
		b = b[2:]
		if c == 0 {
			break
		}
		if len(title) == maxTitle {
			return Option{}, ErrMalformed
		}
		title = append(title, c)
	}
	if len(b) < pathLen {
		return Option{}, ErrMalformed
	}
	o.Title, o.Path, o.Data = string(utf16.Decode(title)), slices.Clone(b[:pathLen]), slices.Clone(b[pathLen:])
	return o, nil
}

// Options are the boot entries that stand, in order of their numbers.
func (s *Store) Options() []Option {
	var out []Option
	seen := map[uint16]bool{}
	for _, v := range s.vars {
		n, ok := bootNumber(v)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		if o, err := ParseOption(v.raw[header+len(v.name):]); err == nil {
			o.Number = n
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b Option) int { return int(a.Number) - int(b.Number) })
	return out
}

// bootNumber is the number in the name of an entry's variable: Boot and four digits of capital hex.
func bootNumber(v variable) (uint16, bool) {
	if v.guid != Global || len(v.name) != 18 {
		return 0, false
	}
	var text [8]byte
	for i := range text {
		c := le.Uint16(v.name[2*i:])
		if c > 0x7f {
			return 0, false
		}
		text[i] = byte(c)
	}
	if string(text[:4]) != "Boot" {
		return 0, false
	}
	if strings.ContainsFunc(string(text[4:]), func(c rune) bool { return c > 'F' }) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(text[4:]), 16, 16)
	return uint16(n), err == nil
}

// Path is a device path.
type Path []byte

// Node is one node of a device path, with what follows its four bytes of header.
type Node struct {
	Type, Sub byte
	Data      []byte
}

// Nodes are the nodes of the path to its end, which they leave out.
func (p Path) Nodes() ([]Node, error) {
	var out []Node
	for b := []byte(p); ; {
		if len(b) < 4 {
			return nil, ErrMalformed
		}
		n := int(le.Uint16(b[2:]))
		if n < 4 || n > len(b) {
			return nil, ErrMalformed
		}
		if b[0] == 0x7f {
			if b[1] != 0xff || len(b) != 4 {
				return nil, ErrMalformed
			}
			return out, nil
		}
		if len(out) == maxNodes {
			return nil, ErrMalformed
		}
		out = append(out, Node{b[0], b[1], slices.Clone(b[4:n])})
		b = b[n:]
	}
}

// PathOf is the path of nodes, with its end.
func PathOf(nodes ...Node) Path {
	var p Path
	for _, n := range nodes {
		p = append(p, n.Type, n.Sub)
		p = le.AppendUint16(p, uint16(4+len(n.Data))) //nolint:gosec // nodes that were parsed
		p = append(p, n.Data...)
	}
	return append(p, 0x7f, 0xff, 4, 0)
}
