// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

var messages = []struct {
	name string
	wire string
	want Message
}{
	{"a request", "2018c8 81 04 38 0e04 31",
		Message{To: 0x20, NetFn: 0x06, From: 0x81, Sequence: 1, Command: 0x38, Data: []byte{0x0e, 0x04}}},
	{"a request of no data", "2018c8 81 04 01 7a", Message{To: 0x20, NetFn: 0x06, From: 0x81, Sequence: 1, Command: 0x01}},
	{"its response", "811c63 20 04 38 00 01020304 9a",
		Message{To: 0x81, NetFn: 0x07, From: 0x20, Sequence: 1, Command: 0x38, Data: []byte{1, 2, 3, 4}}},
	{"a response of a completion code alone", "811c63 20 04 38 c1 e3",
		Message{To: 0x81, NetFn: 0x07, From: 0x20, Sequence: 1, Command: 0x38, Completion: 0xc1}},
	{"a request between logical units, its fields full", "20fae6 81 fd ff 83",
		Message{To: 0x20, ToLUN: 2, NetFn: 0x3e, From: 0x81, FromLUN: 1, Sequence: 0x3f, Command: 0xff}},
}

func TestMessage(t *testing.T) {
	for _, c := range messages {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(c.wire)
			m, err := ParseMessage(b)
			if len(m.Data) == 0 {
				m.Data = nil
			}
			if err != nil || !reflect.DeepEqual(m, c.want) {
				t.Errorf("read %+v, %v, want %+v", m, err, c.want)
			}
			if got, err := c.want.MarshalBinary(); err != nil || !bytes.Equal(got, b) {
				t.Errorf("wrote %x, %v, want %x", got, err, b)
			}
			// A checksum covers every byte, so no byte changes alone, the checksums' own included.
			for i := range b {
				bad := slices.Clone(b)
				bad[i] ^= 0x10
				wantRefusal(t, second(ParseMessage(bad)), ipmi.ErrMalformed)
			}
		})
	}
}

// checked is a message of two parts, each with the checksum that makes its sum zero.
func checked(head, rest []byte) (b []byte) {
	for _, part := range [][]byte{head, rest} {
		var sum byte
		for _, c := range part {
			sum += c
		}
		b = append(append(b, part...), -sum)
	}
	return b
}

func TestMessageRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		wire func(fill byte) []byte
	}{
		{"a request with no command", func(fill byte) []byte { return checked([]byte{0x20, 0x18}, []byte{fill, 4}) }},
		{"a response with no completion code", func(fill byte) []byte {
			return checked([]byte{0x81, 0x1c}, []byte{fill, 4, 0x38})
		}},
		{"a wrong checksum of the address", func(fill byte) []byte {
			b := checked([]byte{fill, 0x18}, []byte{0x81, 4, 0x38})
			b[2]++
			return b
		}},
		{"a wrong checksum of the data", func(fill byte) []byte {
			b := checked([]byte{0x20, 0x18}, []byte{0x81, 4, 0x38, fill, fill})
			b[len(b)-1]++
			return b
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusedAlike(t, ipmi.ErrMalformed, func(fill byte) error { return second(ParseMessage(c.wire(fill))) })
		})
	}
	t.Run("nothing", func(t *testing.T) { wantRefusal(t, second(ParseMessage(nil)), ipmi.ErrMalformed) })
	for _, c := range []struct {
		name string
		m    Message
	}{
		{"a network function over six bits", Message{NetFn: 0x40}},
		{"a sequence number over six bits", Message{Sequence: 0x40}},
		{"a destination unit over two bits", Message{ToLUN: 4}},
		{"a source unit over two bits", Message{FromLUN: 4}},
		{"a request with a completion code", Message{NetFn: 0x06, Completion: 1}},
	} {
		t.Run("not "+c.name, func(t *testing.T) {
			wantRefusedAlike(t, ipmi.ErrValue, func(fill byte) error {
				c.m.Data = []byte{fill, fill}
				return second(c.m.MarshalBinary())
			})
		})
	}
}
