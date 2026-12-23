// SPDX-License-Identifier: BSD-3-Clause

package pldm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Request data as an update agent lays it out: little-endian, a string as its type, its length and its bytes.
var (
	requestUpdate = []byte{0x00, 0x10, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 1, 3, 's', 'e', 't'}
	passComponent = []byte{0x05, 0x0a, 0x00, 0x34, 0x12, 0x00, 0x04, 0x03, 0x02, 0x01, 1, 2, 'v', '2'}
	// Classification, identifier, index, stamp, image size 65536, the force flag, the version.
	updateComponent = []byte{0x0a, 0x00, 0x34, 0x12, 0x07, 0x04, 0x03, 0x02, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0, 0, 0, 1, 2,
		'v', '2'}
)

// refused is data that no layout of the given one takes: cut at every point, one byte over, and one byte edited.
func refused[T any](t *testing.T, decode func([]byte) (T, error), good []byte, edits map[int]byte) {
	t.Helper()
	var zero T
	check := func(in []byte, want error) {
		t.Helper()
		if got, err := decode(in); !errors.Is(err, want) || !reflect.DeepEqual(got, zero) {
			t.Errorf("% x: %+v, %v, want %v", in, got, err, want)
		}
	}
	for n := range good {
		check(good[:n], ErrLength)
	}
	check(append(bytes.Clone(good), 0), ErrLength)
	for at, v := range edits {
		b := bytes.Clone(good)
		b[at] = v
		check(b, ErrData)
	}
}

var (
	uuidValue = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

	identifierCases = []struct {
		name string
		in   []Descriptor
		want []byte
		err  error
	}{
		{"an IANA number and a UUID", []Descriptor{{Type: DescriptorIANA, Value: []byte{0x47, 0x16, 0, 0}},
			{Type: DescriptorUUID, Value: uuidValue}},
			append([]byte{28, 0, 0, 0, 2, 0x01, 0, 4, 0, 0x47, 0x16, 0, 0, 0x02, 0, 16, 0}, uuidValue...), nil},
		{"256 descriptors", make([]Descriptor, 256), nil, ErrLength},
		{"a value over its length field", []Descriptor{{Value: make([]byte, 1<<16)}}, nil, ErrLength},
	}

	baseParams = Parameters{Capabilities: 0x00000102, Component: Component{Classification: ClassFirmware, Identifier: 0x1234,
		Active: ASCII("1.0"), ActivationMethods: ActivateACCycle, Capabilities: 4}, ActiveSet: ASCII("s1")}

	parameterCases = []struct {
		name string
		in   Parameters
		want []byte
		err  error
	}{
		{"an active version", baseParams, append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 0, 0, 's', '1'}, wantEntry(0, 0)...), nil},
		{"a pending one", paramsWith(func(q *Parameters) { q.PendingSet, q.Component.Pending = ASCII("s2"), ASCII("2.0") }),
			append(append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 1, 2, 's', '1', 's', '2'}, wantEntry(1, 3)...), '2', '.', '0'),
			nil},
		{"an empty string has no type",
			paramsWith(func(q *Parameters) { q.PendingSet, q.Component.Pending = ASCII(""), ASCII("") }),
			append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 0, 0, 's', '1'}, wantEntry(0, 0)...), nil},
		{"no active set", paramsWith(func(q *Parameters) { q.ActiveSet = String{} }), nil, ErrData},
		{"an empty active set", paramsWith(func(q *Parameters) { q.ActiveSet = ASCII("") }), nil, ErrData},
		{"a string over its length byte", paramsWith(func(q *Parameters) {
			q.Component.Pending = String{Type: StringASCII, Bytes: make([]byte, 256)}
		}), nil, ErrLength},
	}
)

func paramsWith(edit func(*Parameters)) Parameters {
	q := baseParams
	edit(&q)
	return q
}

// wantEntry is the table's one entry of baseParams: class, identifier, index, then for each of active and pending a stamp, the
// version's type and length and an eight byte date, all of the stamps and dates zero here.
func wantEntry(pending byte, n byte) []byte {
	e := []byte{0x0a, 0, 0x34, 0x12, 0}
	e = append(e, 0, 0, 0, 0, 1, 3)
	e = append(e, make([]byte, 8)...)
	e = append(e, 0, 0, 0, 0, pending, n)
	e = append(e, make([]byte, 8)...)
	return append(e, 0x20, 0, 4, 0, 0, 0, '1', '.', '0')
}

func TestInventory(t *testing.T) {
	t.Run("inventory encoded", func(t *testing.T) {
		for _, c := range identifierCases {
			got, err := IdentifiersData(c.in)
			if !errors.Is(err, c.err) || !bytes.Equal(got, c.want) {
				t.Errorf("identifiers, %s: % x, %v", c.name, got, err)
			}
		}
		for _, c := range parameterCases {
			got, err := c.in.Data()
			if !errors.Is(err, c.err) || !bytes.Equal(got, c.want) {
				t.Errorf("parameters, %s: % x, %v\nwant % x", c.name, got, err, c.want)
			}
		}
	})
}

// FuzzIdentifiers encodes descriptors laid out as the response lists them, as a type, a length and the value, which is
// what the list must come out as.
func FuzzIdentifiers(f *testing.F) {
	for _, c := range identifierCases {
		var list []byte
		for _, d := range c.in {
			if len(d.Value) > 0xffff {
				continue // its length has no layout
			}
			list = binary.LittleEndian.AppendUint16(list, d.Type)
			list = binary.LittleEndian.AppendUint16(list, uint16(len(d.Value)))
			list = append(list, d.Value...)
		}
		f.Add(list)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		b = bytes.Clone(b)
		var in []Descriptor
		used := 0
		for len(b)-used >= 4 {
			n := min(int(binary.LittleEndian.Uint16(b[used+2:])), len(b)-used-4)
			binary.LittleEndian.PutUint16(b[used+2:], uint16(n)) //nolint:gosec // at most the u16 read
			in = append(in, Descriptor{Type: binary.LittleEndian.Uint16(b[used:]), Value: b[used+4 : used+4+n]})
			used += 4 + n
		}
		out, err := IdentifiersData(in)
		if len(in) > 0xff {
			if !errors.Is(err, ErrLength) || out != nil {
				t.Fatalf("%d descriptors: %d bytes, %v", len(in), len(out), err)
			}
			return
		}
		if err != nil || len(out) < 5 || int(binary.LittleEndian.Uint32(out)) != len(out)-5 || int(out[4]) != len(in) ||
			!bytes.Equal(out[5:], b[:used]) {
			t.Fatalf("%d descriptors: % x, %v", len(in), out, err)
		}
	})
}

// FuzzParameters encodes parameters and reads every field back out of the response.
func FuzzParameters(f *testing.F) {
	add := func(p Parameters) {
		c := p.Component
		f.Add(p.Capabilities, []byte{p.ActiveSet.Type, p.PendingSet.Type, c.Active.Type, c.Pending.Type}, p.ActiveSet.Bytes,
			p.PendingSet.Bytes, c.Active.Bytes, c.Pending.Bytes, c.Classification, c.Identifier, c.Index, c.ActivationMethods,
			c.Capabilities)
	}
	for _, c := range parameterCases {
		add(c.in)
	}
	for _, n := range []int{0, 1, 255, 256} {
		add(paramsWith(func(q *Parameters) { q.Component.Active = ASCII(strings.Repeat("v", n)) }))
	}
	f.Fuzz(func(t *testing.T, caps uint32, types, set, pendingSet, active, pending []byte, class, id uint16, index uint8,
		methods uint16, ccaps uint32) {
		types = append(types, 0, 0, 0, 0)
		in := Parameters{Capabilities: caps, ActiveSet: String{types[0], set}, PendingSet: String{types[1], pendingSet},
			Component: Component{Classification: class, Identifier: id, Index: index, Active: String{types[2], active},
				Pending: String{types[3], pending}, ActivationMethods: methods, Capabilities: ccaps}}
		out, err := in.Data()
		strs := [][]byte{set, pendingSet, active, pending}
		switch {
		case slices.ContainsFunc(strs, func(s []byte) bool { return len(s) > 0xff }):
			if !errors.Is(err, ErrLength) || out != nil {
				t.Fatalf("a long string: %d bytes, %v", len(out), err)
			}
			return
		case len(set) == 0:
			if !errors.Is(err, ErrData) || out != nil {
				t.Fatalf("no active set: %d bytes, %v", len(out), err)
			}
			return
		case err != nil:
			t.Fatal(err)
		}
		r := bytes.NewReader(out)
		u8 := func() uint8 { b, _ := r.ReadByte(); return b }
		u16 := func() uint16 { return uint16(u8()) | uint16(u8())<<8 }
		u32 := func() uint32 { return uint32(u16()) | uint32(u16())<<16 }
		skip := func(n int) { _, _ = r.Seek(int64(n), io.SeekCurrent) }
		var heads [4][2]uint8
		var got [4][]byte
		head := func(i int) { heads[i] = [2]uint8{u8(), u8()} }
		take := func(i int) { got[i] = make([]byte, heads[i][1]); _, _ = io.ReadFull(r, got[i]) }
		gotCaps, count := u32(), u16()
		head(0)
		head(1)
		take(0)
		take(1)
		gotClass, gotID, gotIndex := u16(), u16(), u8()
		for i := 2; i < 4; i++ {
			skip(4)
			head(i)
			skip(8)
		}
		gotMethods, gotCCaps := u16(), u32()
		take(2)
		take(3)
		if gotCaps != caps || count != 1 || gotClass != class || gotID != id || gotIndex != index || gotMethods != methods ||
			gotCCaps != ccaps || len(out) != 49+len(set)+len(pendingSet)+len(active)+len(pending) {
			t.Fatalf("fixed fields of % x", out)
		}
		for i, s := range strs {
			want := [2]uint8{types[i], uint8(len(s))} //nolint:gosec // at most 255 here
			if len(s) == 0 {
				want = [2]uint8{}
			}
			if heads[i] != want || !bytes.Equal(got[i], s) {
				t.Fatalf("string %d: %v % x, want %v % x", i, heads[i], got[i], want, s)
			}
		}
	})
}

func TestCommands(t *testing.T) {
	t.Run("update commands decoded", func(t *testing.T) {
		t.Run("request update", func(t *testing.T) {
			got, err := DecodeRequestUpdate(requestUpdate)
			want := RequestUpdate{MaxTransfer: 4096, Components: 1, Outstanding: 1, Version: ASCII("set")}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v", got, err)
			}
			// A transfer size under the baseline of 32, no outstanding request, a string type nothing names.
			b := bytes.Clone(requestUpdate)
			b[0], b[1] = 31, 0
			if _, err := DecodeRequestUpdate(b); !errors.Is(err, ErrData) {
				t.Errorf("31 bytes a transfer: %v", err)
			}
			b[0] = 32
			if _, err := DecodeRequestUpdate(b); err != nil {
				t.Errorf("32 bytes a transfer: %v", err)
			}
			refused(t, DecodeRequestUpdate, requestUpdate, map[int]byte{6: 0, 9: 6})
		})
		t.Run("pass component table", func(t *testing.T) {
			got, err := DecodePassComponent(passComponent)
			want := PassComponent{Flag: 5, Classification: 0x0a, Identifier: 0x1234, Stamp: 0x01020304, Version: ASCII("v2")}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v", got, err)
			}
			refused(t, DecodePassComponent, passComponent, map[int]byte{0: 3, 10: 6})
		})
		t.Run("activate", func(t *testing.T) {
			for _, v := range []byte{0, 1} {
				if got, err := DecodeActivate([]byte{v}); err != nil || got != (v == 1) {
					t.Fatalf("%d: %v, %v", v, got, err)
				}
			}
			refused(t, DecodeActivate, []byte{1}, map[int]byte{0: 2})
		})
		t.Run("answers", func(t *testing.T) {
			status := Status{Current: 3, Previous: 2, Aux: 1, AuxStatus: 9, Progress: 101, Reason: 5, Options: 1}
			for _, c := range []struct {
				name string
				got  []byte
				want []byte
			}{
				{"request update", RequestUpdateData(), []byte{0, 0, 0}},
				{"component taken", PassComponentData(0), []byte{0, 0}},
				{"component not taken", PassComponentData(6), []byte{1, 6}},
				{"activate", ActivateData(0x0102), []byte{2, 1}},
				{"status", status.Data(), []byte{3, 2, 1, 9, 101, 5, 1, 0, 0, 0}},
				{"cancel", CancelUpdateData(false, 0), []byte{0, 0, 0, 0, 0, 0, 0, 0, 0}},
				{"cancel nonfunctioning", CancelUpdateData(true, 1), []byte{1, 1, 0, 0, 0, 0, 0, 0, 0}},
			} {
				if !bytes.Equal(c.got, c.want) {
					t.Errorf("%s: % x, want % x", c.name, c.got, c.want)
				}
			}
		})
	})
}

func TestDownload(t *testing.T) {
	t.Run("download messages", func(t *testing.T) {
		h := Header{Instance: 2, Request: true, Type: TypeUpdate, Command: CmdRequestFirmwareData}
		got := append(h.Append(nil), FirmwareDataRequest(0x00010400, 1024)...)
		if want := []byte{0x82, 0x05, 0x15, 0x00, 0x04, 0x01, 0x00, 0x00, 0x04, 0x00, 0x00}; !bytes.Equal(got, want) {
			t.Fatalf("% x", got)
		}
		back, data, err := Decode([]byte{0x02, 0x05, 0x15, RetryData})
		if err != nil || back.Request || !bytes.Equal(data, []byte{0x89}) {
			t.Fatalf("an answer: %+v % x, %v", back, data, err)
		}
	})
}

func TestApply(t *testing.T) {
	t.Run("apply messages", func(t *testing.T) {
		if got := ApplyCompleteRequest(2, 0x0120); !bytes.Equal(got, []byte{2, 0x20, 0x01}) {
			t.Fatalf("% x", got)
		}
	})
}

func TestUpdateComponent(t *testing.T) {
	t.Run("a component to update", func(t *testing.T) {
		t.Run("request", func(t *testing.T) {
			got, err := DecodeUpdateComponent(updateComponent)
			want := UpdateComponent{Classification: 0x0a, Identifier: 0x1234, Index: 7, Stamp: 0x01020304, Size: 65536,
				Options: 1, Version: ASCII("v2")}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v", got, err)
			}
			refused(t, DecodeUpdateComponent, updateComponent, map[int]byte{17: 6})
		})
		t.Run("version", func(t *testing.T) {
			for _, c := range []struct {
				s    String
				want bool
			}{
				{ASCII("1"), true}, {ASCII(string(bytes.Repeat([]byte{'~'}, 64))), true},
				{ASCII(""), false}, {ASCII(string(bytes.Repeat([]byte{' '}, 65))), false},
				{ASCII("a\x1f"), false}, {ASCII("a\x7f"), false},
			} {
				if got := c.s.IsVersion(); got != c.want {
					t.Errorf("%d bytes: %v", len(c.s.Bytes), got)
				}
			}
			// One the endpoint refuses by its code still decodes.
			b := append(bytes.Clone(updateComponent[:18]), 200)
			b = append(b, make([]byte, 200)...)
			if got, err := DecodeUpdateComponent(b); err != nil || len(got.Version.Bytes) != 200 {
				t.Fatalf("%d bytes, %v", len(got.Version.Bytes), err)
			}
		})
		t.Run("answers", func(t *testing.T) {
			if got := UpdateComponentData(0); !bytes.Equal(got, []byte{0, 0, 0, 0, 0, 0, 0, 0}) {
				t.Errorf("% x", got)
			}
			if got := UpdateComponentData(3); !bytes.Equal(got, []byte{1, 3, 0, 0, 0, 0, 0, 0}) {
				t.Errorf("% x", got)
			}
		})
	})
}
