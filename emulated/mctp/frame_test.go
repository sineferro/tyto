// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// The controller at 0x10 writes a Get Endpoint ID request to 0x1d; the last byte is the check over 0x3a and all before it.
var getEIDFrame = []byte{0x0f, 0x08, 0x21, 0x01, 0x00, 0x08, 0xc8, 0x00, 0x81, 0x02, 0x43}

// The endpoint's answer, written to 0x10.
var getEIDReply = []byte{0x0f, 0x0c, 0x3b, 0x01, 0x08, 0x09, 0xc0, 0x00, 0x01, 0x02, 0x00, 0x09, 0x00, 0x00, 0xa9}

// Sequence 2, a middle packet, the tag owner clear, tag 5, and the reserved half of the version byte set.
var headerBitsFrame = []byte{0x0f, 0x06, 0x21, 0xf1, 0x1d, 0x08, 0x25, 0x77, 0}

// sealed is frame with its check byte made right for a write to dest.
func sealed(dest uint8, frame []byte) []byte {
	out := bytes.Clone(frame)
	out[len(out)-1] = pec(pec(0, []byte{dest << 1}), out[:len(out)-1])
	return out
}

func edited(at int, v byte) []byte {
	b := bytes.Clone(getEIDFrame)
	b[at] = v
	return sealed(0x1d, b)
}

// long is a frame whose byte count is n.
func long(n int) []byte {
	b := []byte{0x0f, byte(n), 0x21, 0x01, 0x00, 0x08, 0xc8}
	for len(b) < n+2 {
		b = append(b, 0x55)
	}
	return sealed(0x1d, append(b, 0))
}

func TestFrame(t *testing.T) {
	t.Run("T-EMUC-133", func(t *testing.T) {
		t.Run("check byte", func(t *testing.T) {
			// The published check value of this CRC over the nine digits.
			if got := pec(0, []byte("123456789")); got != 0xf4 {
				t.Fatalf("pec = %#x, want 0xf4", got)
			}
		})
		t.Run("decode", func(t *testing.T) {
			got, err := DecodeFrame(0x1d, getEIDFrame)
			want := Frame{Dest: 0x1d, Src: 0x10, Packet: Packet{DestEID: 0, SrcEID: 8, SOM: true, EOM: true,
				TagOwner: true, Tag: 0, Payload: []byte{0x00, 0x81, 0x02}}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
		t.Run("header bits", func(t *testing.T) {
			got, err := DecodeFrame(0x1d, sealed(0x1d, headerBitsFrame))
			want := Packet{DestEID: 0x1d, SrcEID: 8, Seq: 2, Tag: 5, Payload: []byte{0x77}}
			if err != nil || !reflect.DeepEqual(got.Packet, want) {
				t.Fatalf("got %+v, %v", got.Packet, err)
			}
		})
		t.Run("encode", func(t *testing.T) {
			f := Frame{Dest: 0x10, Src: 0x1d, Packet: Packet{DestEID: 8, SrcEID: 9, SOM: true, EOM: true,
				Payload: []byte{0x00, 0x01, 0x02, 0x00, 0x09, 0x00, 0x00}}}
			got, err := f.Append([]byte{0xee})
			if err != nil || !bytes.Equal(got, append([]byte{0xee}, getEIDReply...)) {
				t.Fatalf("got % x, %v", got, err)
			}
		})
		t.Run("encode header bits", func(t *testing.T) {
			f := Frame{Dest: 0x10, Src: 0x1d, Packet: Packet{DestEID: 8, SrcEID: 9, Seq: 2, TagOwner: true, Tag: 5,
				Payload: []byte{0x77}}}
			got, err := f.Append(nil)
			want := []byte{0x0f, 0x06, 0x3b, 0x01, 0x08, 0x09, 0x2d, 0x77, 0x5c}
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got % x, %v", got, err)
			}
		})
		t.Run("largest", func(t *testing.T) {
			// A count of 255 is 258 bytes here, 259 on the bus with the address.
			got, err := DecodeFrame(0x1d, long(255))
			if err != nil || len(got.Packet.Payload) != 250 || len(long(255)) != MaxFrame {
				t.Fatalf("payload %d, %v", len(got.Packet.Payload), err)
			}
			out, err := got.Append(nil)
			if err != nil || !bytes.Equal(out, long(255)) {
				t.Fatalf("again: %d bytes, %v", len(out), err)
			}
		})
		t.Run("payload over the count", func(t *testing.T) {
			f := Frame{Dest: 0x10, Src: 0x1d, Packet: Packet{Payload: make([]byte, 251)}}
			if _, err := f.Append(nil); !errors.Is(err, ErrFrameSize) {
				t.Fatalf("err = %v", err)
			}
		})
		for _, c := range []struct {
			name string
			in   []byte
			want error
		}{
			{"bad check byte", append(bytes.Clone(getEIDFrame[:10]), 0x44), ErrPEC},
			{"check of another address", func() []byte { return sealed(0x1e, getEIDFrame) }(), ErrPEC},
			{"wrong command", edited(0, 0x0e), ErrCommand},
			{"count over", edited(1, 0x09), ErrCount},
			{"count under", edited(1, 0x07), ErrCount},
			{"source bit clear", edited(2, 0x20), ErrSource},
			{"header version", edited(3, 0x02), ErrVersion},
			{"over the bound", append(long(255), 0), ErrFrameSize},
			{"no transport header", sealed(0x1d, []byte{0x0f, 0x04, 0x21, 0x01, 0x00, 0x08, 0}), ErrFrameSize},
			{"empty", nil, ErrFrameSize},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, err := DecodeFrame(0x1d, c.in)
				if !errors.Is(err, c.want) || !reflect.DeepEqual(got, Frame{}) {
					t.Fatalf("got %+v, %v, want %v", got, err, c.want)
				}
			})
		}
	})
}

func FuzzSMBusFrame(f *testing.F) {
	for _, s := range [][]byte{getEIDFrame, getEIDReply, long(255), long(5), edited(0, 0x0e), edited(2, 0x20),
		sealed(0x1d, headerBitsFrame), nil} {
		f.Add(uint8(0x1d), s)
	}
	f.Add(uint8(0x10), getEIDReply)
	f.Fuzz(func(t *testing.T, dest uint8, b []byte) {
		got, err := DecodeFrame(dest&0x7f, b)
		if err != nil {
			return
		}
		out, err := got.Append(nil)
		if err != nil || len(out) != len(b) {
			t.Fatalf("encode: %d of %d bytes, %v", len(out), len(b), err)
		}
		again, err := DecodeFrame(dest&0x7f, out)
		if err != nil || !reflect.DeepEqual(again, got) {
			t.Fatalf("again %+v, %v", again, err)
		}
	})
}
