// SPDX-License-Identifier: BSD-3-Clause

package pldm

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestHeader(t *testing.T) {
	t.Run("headers", func(t *testing.T) {
		for _, c := range []struct {
			name string
			in   []byte
			want Header
			data []byte
		}{
			{"request", []byte{0x83, 0x05, 0x10, 0xaa}, Header{Instance: 3, Request: true, Type: 5, Command: 0x10}, []byte{0xaa}},
			{"response", []byte{0x1f, 0x00, 0x02, 0x00}, Header{Instance: 31, Command: 2}, []byte{0x00}},
			{"datagram", []byte{0xc0, 0x00, 0x01}, Header{Request: true, Datagram: true, Command: 1}, []byte{}},
		} {
			t.Run(c.name, func(t *testing.T) {
				h, data, err := Decode(c.in)
				if err != nil || h != c.want || !bytes.Equal(data, c.data) {
					t.Fatalf("got %+v % x, %v", h, data, err)
				}
				if got := h.Append(nil); !bytes.Equal(got, c.in[:3]) {
					t.Fatalf("encoded % x", got)
				}
			})
		}
		for _, c := range []struct {
			name string
			in   []byte
			want error
		}{
			{"header version", []byte{0x83, 0x45, 0x10}, ErrHeader},
			{"reserved flags", []byte{0x43, 0x00, 0x02, 0x00}, ErrHeader},
			{"short", []byte{0x83, 0x00}, ErrHeader},
			{"response without a code", []byte{0x03, 0x00, 0x02}, ErrHeader},
		} {
			t.Run(c.name, func(t *testing.T) {
				h, data, err := Decode(c.in)
				if !errors.Is(err, c.want) || h != (Header{}) || data != nil {
					t.Fatalf("got %+v % x, %v", h, data, err)
				}
			})
		}
		t.Run("answer", func(t *testing.T) {
			req := Header{Instance: 7, Request: true, Datagram: true, Type: 5, Command: 0x1b}
			want := []byte{1, 0x07, 0x05, 0x1b, 0, 9, 8}
			if got := req.AppendResponse([]byte{1}, Success, []byte{9, 8}); !bytes.Equal(got, want) {
				t.Fatalf("got % x", got)
			}
			if got := req.AppendResponse(nil, InvalidState, []byte{9}); !bytes.Equal(got, []byte{0x07, 0x05, 0x1b, 0x84}) {
				t.Fatalf("an error carries data: % x", got)
			}
		})
	})
}

func TestBase(t *testing.T) {
	t.Run("base requests decoded", func(t *testing.T) {
		t.Run("set TID", func(t *testing.T) {
			if tid, err := DecodeSetTID([]byte{1}); err != nil || tid != 1 {
				t.Fatalf("%d, %v", tid, err)
			}
			for _, c := range []struct {
				in   []byte
				want error
			}{{[]byte{0}, ErrData}, {[]byte{0xff}, ErrData}, {nil, ErrLength}, {[]byte{1, 2}, ErrLength}} {
				if tid, err := DecodeSetTID(c.in); !errors.Is(err, c.want) || tid != 0 {
					t.Errorf("% x: %d, %v", c.in, tid, err)
				}
			}
		})
		t.Run("get version", func(t *testing.T) {
			got, err := DecodeGetVersion([]byte{4, 3, 2, 1, 1, 5})
			if err != nil || got != (VersionRequest{Handle: 0x01020304, Operation: 1, Type: 5}) {
				t.Fatalf("got %+v, %v", got, err)
			}
			if _, err := DecodeGetVersion([]byte{4, 3, 2, 1, 1}); !errors.Is(err, ErrLength) {
				t.Fatalf("err = %v", err)
			}
		})
		t.Run("get commands", func(t *testing.T) {
			typ, ver, err := DecodeGetCommands([]byte{5, 0x00, 0xf0, 0xf0, 0xf1})
			if err != nil || typ != 5 || ver != VersionUpdate {
				t.Fatalf("%d %#x, %v", typ, ver, err)
			}
			if _, _, err := DecodeGetCommands([]byte{5}); !errors.Is(err, ErrLength) {
				t.Fatalf("err = %v", err)
			}
		})
		t.Run("version data", func(t *testing.T) {
			// One version, whole: no next handle, the flag for start and end, the version and the check over its bytes.
			for _, c := range []struct {
				v    uint32
				want []byte
			}{
				{VersionBase, []byte{0, 0, 0, 0, 5, 0x00, 0xf1, 0xf2, 0xf1, 0x4e, 0x87, 0x72, 0x79}},
				{VersionUpdate, []byte{0, 0, 0, 0, 5, 0x00, 0xf0, 0xf0, 0xf1, 0xfb, 0x8f, 0x86, 0x4a}},
			} {
				if got := VersionData(c.v); !bytes.Equal(got, c.want) {
					t.Errorf("% x, want % x", got, c.want)
				}
			}
		})
		t.Run("types", func(t *testing.T) {
			want := []byte{0x21, 0, 0, 0, 0, 0, 0, 0}
			if got := TypesData(TypeBase, TypeUpdate); !bytes.Equal(got, want) {
				t.Fatalf("% x", got)
			}
		})
		t.Run("commands", func(t *testing.T) {
			want := make([]byte, 32)
			want[0], want[2] = 0x04, 0x01
			want[31] = 0x80
			if got := CommandsData(CmdGetTID, CmdRequestUpdate, 0xff); !bytes.Equal(got, want) {
				t.Fatalf("% x", got)
			}
		})
	})
}

func TestErrorsQuoteNothing(t *testing.T) {
	t.Run("decode errors quote nothing", func(t *testing.T) {
		secret := bytes.Repeat([]byte("Zq9"), 40)
		var errs []error
		_, _, err := Decode(append([]byte{0x80, 0x40}, secret...))
		errs = append(errs, err)
		for _, d := range decoders {
			errs = append(errs, d(secret))
		}
		for _, err := range errs {
			if err == nil || strings.Contains(err.Error(), "Zq9") || strings.ContainsAny(err.Error(), "0123456789") {
				t.Errorf("error %q", err)
			}
		}
	})
}

var decoders = []func([]byte) error{
	func(b []byte) error { _, err := DecodeSetTID(b); return err },
	func(b []byte) error { _, err := DecodeGetVersion(b); return err },
	func(b []byte) error { _, _, err := DecodeGetCommands(b); return err },
	func(b []byte) error { _, err := DecodeRequestUpdate(b); return err },
	func(b []byte) error { _, err := DecodePassComponent(b); return err },
	func(b []byte) error { _, err := DecodeUpdateComponent(b); return err },
	func(b []byte) error { _, err := DecodeActivate(b); return err },
}

// FuzzPLDM runs every decoder over the data of a message.
func FuzzPLDM(f *testing.F) {
	for _, s := range [][]byte{{0x83, 0x05, 0x10, 0xaa}, {0x1f, 0, 2, 0}, {0x43, 0, 2}, {0x83, 0x45, 0x10},
		append([]byte{0x80, 0, 3}, 4, 3, 2, 1, 1, 5), append([]byte{0x80, 5, 0x10}, requestUpdate...),
		append([]byte{0x80, 5, 0x13}, passComponent...), append([]byte{0x80, 5, 0x14}, updateComponent...),
		{0x80, 0, 1, 1}, {0x80, 0, 5, 5, 0, 0xf0, 0xf0, 0xf1}, {0x80, 5, 0x1a, 0}, nil} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		h, data, err := Decode(b)
		if err != nil {
			if !errors.Is(err, ErrHeader) {
				t.Fatalf("err = %v", err)
			}
			return
		}
		out := append(h.Append(nil), data...)
		again, rest, err := Decode(out)
		if err != nil || again != h || !reflect.DeepEqual(rest, data) {
			t.Fatalf("again %+v, %v", again, err)
		}
		for i, d := range decoders {
			if err := d(data); err != nil && !errors.Is(err, ErrLength) && !errors.Is(err, ErrData) {
				t.Fatalf("decoder %d: %v", i, err)
			}
		}
	})
}
