// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"slices"
	"testing"
)

func TestOEMTakes(t *testing.T) {
	any := OEMMatch{NetFn: 0x30, Command: 1, Length: -1}
	lead := OEMMatch{NetFn: 0x30, Command: 1, Length: -1, Data: []byte{7, 8}}
	exact := OEMMatch{NetFn: 0x30, Command: 1, Length: 3, Data: []byte{7}}
	group := OEMMatch{NetFn: NetFnOEMGroup, Command: 1, Group: []byte{3, 2, 1}, Length: 1}
	for _, c := range []struct {
		name  string
		match OEMMatch
		netFn uint8
		cmd   uint8
		data  []byte
		want  bool
	}{
		{"no data, for a row of any", any, 0x30, 1, nil, true},
		{"another function", any, 0x32, 1, nil, false},
		{"another command", any, 0x30, 2, nil, false},
		{"the leading bytes alone", lead, 0x30, 1, []byte{7, 8}, true},
		{"the leading bytes and more", lead, 0x30, 1, []byte{7, 8, 9}, true},
		{"other leading bytes", lead, 0x30, 1, []byte{7, 9}, false},
		{"less than the leading bytes", lead, 0x30, 1, []byte{7}, false},
		{"the length", exact, 0x30, 1, []byte{7, 0, 0}, true},
		{"a byte short", exact, 0x30, 1, []byte{7, 0}, false},
		{"a byte over", exact, 0x30, 1, []byte{7, 0, 0, 0}, false},
		{"the group and the length after it", group, NetFnOEMGroup, 1, []byte{3, 2, 1, 0}, true},
		{"another group", group, NetFnOEMGroup, 1, []byte{3, 2, 2, 0}, false},
		{"part of the group", group, NetFnOEMGroup, 1, []byte{3, 2}, false},
		{"the group and no more", group, NetFnOEMGroup, 1, []byte{3, 2, 1}, false},
	} {
		if got := c.match.Takes(c.netFn, c.cmd, c.data); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// matchesOf reads up to 128 rows of one command, whose bytes are few so that they meet.
func matchesOf(b []byte) []OEMMatch {
	var out []OEMMatch
	for len(b) > 0 && len(out) < 128 {
		n := min(int(b[0]>>4)%4, len(b)-1)
		m := OEMMatch{NetFn: 0x30, Command: b[0] & 1, Length: -1, Data: b[1 : 1+n]}
		if b[0]&2 != 0 {
			m.Length = n + int(b[0]>>2)&3
		}
		out, b = append(out, m), b[1+n:]
	}
	return out
}

// reaching is a request of the row m that each of before would take only if it took all of m's: the byte after m's own, and the
// length where m takes any, are ones that no row before it names.
func reaching(m OEMMatch, before []OEMMatch) []byte {
	var next byte
	for slices.ContainsFunc(before, func(o OEMMatch) bool { return len(o.Data) > len(m.Data) && o.Data[len(m.Data)] == next }) {
		next++
	}
	n := m.Length
	if n < 0 {
		n = len(m.Data) + 1
		for slices.ContainsFunc(before, func(o OEMMatch) bool { return o.Length == n }) {
			n++
		}
	}
	data := slices.Clone(m.Data)
	if len(data) < n {
		data = append(data, next)
		data = append(data, make([]byte, n-len(data))...)
	}
	return data
}

// FuzzOEMMatch holds the matcher to its rule said plainly, and a row that Covers refuses as never reached to be just that: no
// request gets to it, and to each other row one does.
func FuzzOEMMatch(f *testing.F) {
	f.Add([]byte{0x10, 7, 0x16, 7, 0x00}, uint8(0), []byte{7, 0})
	f.Add([]byte{0x02, 0x00, 0x20, 1, 2}, uint8(0), []byte{1, 2, 3})
	f.Add([]byte{0x01, 0x11, 9}, uint8(1), []byte{})
	f.Fuzz(func(t *testing.T, rows []byte, command uint8, data []byte) {
		matches := matchesOf(rows)
		for i, m := range matches {
			want := command == m.Command && bytes.HasPrefix(data, m.Data) && (m.Length < 0 || m.Length == len(data))
			if got := m.Takes(0x30, command, data); got != want {
				t.Fatalf("%+v takes % x of command %d: %v, want %v", m, data, command, got, want)
			}
			before := matches[:i]
			first := func(command uint8, data []byte) bool {
				return m.Takes(0x30, command, data) &&
					!slices.ContainsFunc(before, func(o OEMMatch) bool { return o.Takes(0x30, command, data) })
			}
			covered := slices.ContainsFunc(before, func(o OEMMatch) bool { return o.Covers(m) })
			if covered && first(command, data) {
				t.Fatalf("% x gets to row %d, which another covers", data, i)
			}
			if way := reaching(m, before); !covered && !first(m.Command, way) {
				t.Fatalf("% x does not get to row %d, which no other covers", way, i)
			}
		}
	})
}
