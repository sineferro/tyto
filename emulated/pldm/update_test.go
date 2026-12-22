// SPDX-License-Identifier: BSD-3-Clause

package pldm

import (
	"bytes"
	"errors"
	"reflect"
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

func TestInventory(t *testing.T) {
	t.Run("T-EMUC-137", func(t *testing.T) {
		t.Run("identifiers", func(t *testing.T) {
			uuid := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
			got, err := IdentifiersData([]Descriptor{{Type: DescriptorIANA, Value: []byte{0x47, 0x16, 0, 0}},
				{Type: DescriptorUUID, Value: uuid}})
			want := append([]byte{28, 0, 0, 0, 2, 0x01, 0, 4, 0, 0x47, 0x16, 0, 0, 0x02, 0, 16, 0}, uuid...)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("% x, %v", got, err)
			}
			for _, d := range [][]Descriptor{make([]Descriptor, 256), {{Value: make([]byte, 1<<16)}}} {
				if got, err := IdentifiersData(d); !errors.Is(err, ErrLength) || got != nil {
					t.Errorf("%d bytes, %v", len(got), err)
				}
			}
		})
		p := Parameters{Capabilities: 0x00000102, Component: Component{Classification: ClassFirmware, Identifier: 0x1234,
			Active: ASCII("1.0"), ActivationMethods: ActivateACCycle, Capabilities: 4}, ActiveSet: ASCII("s1")}
		// The table's one entry: class, identifier, index, then for each of active and pending a stamp, the version's type
		// and length and an eight byte date, all of the stamps and dates zero here.
		entry := func(pending byte, n byte) []byte {
			e := []byte{0x0a, 0, 0x34, 0x12, 0}
			e = append(e, 0, 0, 0, 0, 1, 3)
			e = append(e, make([]byte, 8)...)
			e = append(e, 0, 0, 0, 0, pending, n)
			e = append(e, make([]byte, 8)...)
			return append(e, 0x20, 0, 4, 0, 0, 0, '1', '.', '0')
		}
		t.Run("parameters with an active version", func(t *testing.T) {
			got, err := p.Data()
			want := append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 0, 0, 's', '1'}, entry(0, 0)...)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("% x, %v\nwant % x", got, err, want)
			}
		})
		t.Run("parameters with a pending one", func(t *testing.T) {
			q := p
			q.PendingSet, q.Component.Pending = ASCII("s2"), ASCII("2.0")
			got, err := q.Data()
			want := append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 1, 2, 's', '1', 's', '2'}, entry(1, 3)...)
			want = append(want, '2', '.', '0')
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("% x, %v\nwant % x", got, err, want)
			}
		})
		t.Run("an empty string has no type", func(t *testing.T) {
			q := p
			q.PendingSet, q.Component.Pending = ASCII(""), ASCII("")
			got, err := q.Data()
			want := append([]byte{0x02, 0x01, 0, 0, 1, 0, 1, 2, 0, 0, 's', '1'}, entry(0, 0)...)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("% x, %v\nwant % x", got, err, want)
			}
		})
		t.Run("no active set", func(t *testing.T) {
			for _, s := range []String{{}, ASCII("")} {
				q := p
				q.ActiveSet = s
				if got, err := q.Data(); !errors.Is(err, ErrData) || got != nil {
					t.Errorf("%d bytes, %v", len(got), err)
				}
			}
		})
		t.Run("a string over its length byte", func(t *testing.T) {
			q := p
			q.Component.Pending = String{Type: StringASCII, Bytes: make([]byte, 256)}
			if got, err := q.Data(); !errors.Is(err, ErrLength) || got != nil {
				t.Fatalf("%d bytes, %v", len(got), err)
			}
		})
	})
}

func TestCommands(t *testing.T) {
	t.Run("T-EMUC-138", func(t *testing.T) {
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
	t.Run("T-EMUC-139", func(t *testing.T) {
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
	t.Run("T-EMUC-140", func(t *testing.T) {
		if got := ApplyCompleteRequest(2, 0x0120); !bytes.Equal(got, []byte{2, 0x20, 0x01}) {
			t.Fatalf("% x", got)
		}
	})
}

func TestUpdateComponent(t *testing.T) {
	t.Run("T-EMUC-141", func(t *testing.T) {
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
