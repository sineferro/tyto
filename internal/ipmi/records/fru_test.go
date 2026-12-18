// SPDX-License-Identifier: BSD-3-Clause

package records

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
)

var inventories = []struct {
	name string
	wire string
	want FRU
}{
	{"nothing but a header", "01 00 00 00 00 00 00 ff", FRU{}},
	{"every area", `01 00 01 05 0c 13 00 da
		01 04 17 c6 63682d313030 c5 4330303031 c6 7261636b2041 c1 00000000000000 43
		01 07 00 b9bce3 c7 4578616d706c65 ca 4d61696e20626f617264 c5 4230303032 c6 62642d323030 c0
			c5 6669727374 c0 c5 7468697264 c1 0000 74
		01 07 19 c7 4578616d706c65 c9 436166e9206e6f6465 c6 70722d333030 c2 7232 c5 5030303033 c5 7461672039 c3 662e31
			c1 00000000000000 81
		c0 02 03 fa 41 010203
		d1 82 00 00 ad`, FRU{
		Chassis: &Chassis{Type: 0x17, PartNumber: "ch-100", SerialNumber: "C0001", Custom: []string{"rack A"}},
		Board: &Board{Manufactured: time.Date(2024, 5, 17, 13, 45, 0, 0, time.UTC), Manufacturer: "Example",
			ProductName: "Main board", SerialNumber: "B0002", PartNumber: "bd-200", Custom: []string{"first", "", "third"}},
		Product: &Product{Language: 25, Manufacturer: "Example", Name: "Caf\u00e9 node", PartNumber: "pr-300", Version: "r2",
			SerialNumber: "P0003", AssetTag: "tag 9", FileID: "f.1"},
		MultiRecords: []MultiRecord{{Type: 0xc0, Data: []byte{1, 2, 3}}, {Type: 0xd1}}}},
	{"one record alone", "01 00 00 00 00 01 00 fe  c0 82 01 ff be 01",
		FRU{MultiRecords: []MultiRecord{{Type: 0xc0, Data: []byte{1}}}}},
	{"a chassis of no text", "01 00 01 00 00 00 00 fe  01 01 02 c0 c0 c1 00 bb", FRU{Chassis: &Chassis{Type: 2}}},
	{"an area that its fields fill", "01 00 00 00 01 00 00 fe  01 02 00 c0c0c0c0c0c0c0 c3 414243 c1 73",
		FRU{Product: &Product{Custom: []string{"ABC"}}}},
}

func TestFRU(t *testing.T) {
	for _, c := range inventories {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(c.wire)
			if got, err := EncodeFRU(c.want); err != nil || !bytes.Equal(got, b) {
				t.Errorf("wrote\n%x, %v, want\n%x", got, err, b)
			}
			f, err := DecodeFRU(b)
			clear(b) // which what was read does not share
			if err != nil || !reflect.DeepEqual(f, c.want) {
				t.Errorf("read %+v, %v, want %+v", f, err, c.want)
			}
		})
	}
}

func TestManufactured(t *testing.T) {
	for _, c := range []struct {
		name string
		at   time.Time
		wire string
	}{
		{"not stated", time.Time{}, "000000"},
		{"the first minute", time.Date(1996, 1, 1, 0, 1, 0, 0, time.UTC), "010000"},
		{"a second day", time.Date(1996, 1, 2, 0, 0, 0, 0, time.UTC), "a00500"},
		{"the last minute", time.Date(2027, 11, 24, 20, 15, 0, 0, time.UTC), "ffffff"},
		{"within a minute, which is cut to it", time.Date(1996, 1, 1, 0, 1, 59, 999, time.UTC), "010000"},
		{"in another zone", time.Date(1996, 1, 1, 2, 1, 0, 0, time.FixedZone("", 7200)), "010000"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := EncodeFRU(FRU{Board: &Board{Manufactured: c.at}})
			if err != nil || !bytes.Equal(b[11:14], fromHex(c.wire)) {
				t.Fatalf("wrote %x, %v, want %s", b, err, c.wire)
			}
			f, err := DecodeFRU(b)
			if err != nil {
				t.Fatal(err)
			}
			if got := f.Board.Manufactured; !got.Equal(c.at.Truncate(time.Minute)) || got.Location() != time.UTC {
				t.Errorf("read %v, want %v", got, c.at)
			}
		})
	}
	for _, c := range []struct {
		name string
		at   time.Time
	}{
		{"the minute that says none is stated", time.Date(1996, 1, 1, 0, 0, 59, 0, time.UTC)},
		{"before 1996", time.Date(1995, 12, 31, 23, 59, 0, 0, time.UTC)},
		{"after the last minute", time.Date(2027, 11, 24, 20, 16, 0, 0, time.UTC)},
	} {
		t.Run("not "+c.name, func(t *testing.T) {
			_, err := EncodeFRU(FRU{Board: &Board{Manufactured: c.at}})
			wantMisfit(t, err, "manufacturing date")
		})
	}
}

// filler is n custom fields of the greatest length, of 64 bytes each.
func filler(n int) []string { return slices.Repeat([]string{strings.Repeat("x", 63)}, n) }

func TestEncodeFRURefuses(t *testing.T) {
	// 31 fields of 64 bytes and one of n leave an area n+1984+7 bytes before its padding.
	chassis := func(last int) *Chassis { return &Chassis{Custom: append(filler(31), strings.Repeat("x", last))} }
	records := func(n, last int) []MultiRecord {
		return append(slices.Repeat([]MultiRecord{{Data: make([]byte, 255)}}, n), MultiRecord{Data: make([]byte, last)})
	}
	for _, c := range []struct {
		name      string
		fits, not FRU
		field     string
	}{
		{"a field of one character, which reads as the end mark",
			FRU{Chassis: &Chassis{SerialNumber: "12"}}, FRU{Chassis: &Chassis{SerialNumber: "1"}}, "text of an area"},
		{"a field that is too long", FRU{Chassis: &Chassis{PartNumber: strings.Repeat("\u00e9", 63)}},
			FRU{Chassis: &Chassis{PartNumber: strings.Repeat("x", 64)}}, "text of an area"},
		{"a field outside Latin-1",
			FRU{Product: &Product{Name: "a\u00ff"}}, FRU{Product: &Product{Name: "a\u0100"}}, "text of an area"},
		{"a custom field of one character",
			FRU{Board: &Board{Custom: []string{"ab"}}}, FRU{Board: &Board{Custom: []string{"ab", "a"}}}, "text of an area"},
		{"a board in a language whose text is of two bytes", FRU{Board: &Board{Language: 25}},
			FRU{Board: &Board{Language: 24}}, "language code"},
		{"a product in such a language", FRU{Product: &Product{Language: 25}},
			FRU{Product: &Product{Language: 1}}, "language code"},
		{"an area over its length", FRU{Chassis: chassis(48)}, FRU{Chassis: chassis(49)}, "length of an area"},
		{"an area that starts beyond the offsets", FRU{Chassis: chassis(40), Product: &Product{}},
			FRU{Chassis: chassis(41), Product: &Product{}}, "offset of an area"},
		{"a record of more data than its length says",
			FRU{MultiRecords: []MultiRecord{{Data: make([]byte, 255)}}},
			FRU{MultiRecords: []MultiRecord{{Data: make([]byte, 256)}}}, "record data"},
		// 252 records of 260 bytes and the header are 65528, which leaves one of 2 bytes of data.
		{"more than a device's size can say", FRU{MultiRecords: records(252, 2)},
			FRU{MultiRecords: records(252, 3)}, "size of the device"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := EncodeFRU(c.fits)
			if err != nil {
				t.Errorf("the last that fits: %v", err)
			} else if f, err := DecodeFRU(b); err != nil || !reflect.DeepEqual(f, c.fits) {
				t.Errorf("the last that fits is read otherwise, %v", err)
			}
			b, err = EncodeFRU(c.not)
			if b != nil {
				t.Errorf("wrote %d bytes", len(b))
			}
			wantMisfit(t, err, c.field)
		})
	}
	t.Run("the first of two that do not fit", func(t *testing.T) {
		_, err := EncodeFRU(FRU{Board: &Board{Language: 1, FileID: "a"}})
		wantMisfit(t, err, "language code")
	})
}

// balanced is b, a header or an area that ends in its checksum, with the checksum that the rest has.
func balanced(b []byte) {
	var sum byte
	for _, c := range b[:len(b)-1] {
		sum += c
	}
	b[len(b)-1] = -sum
}

func TestDecodeFRURefuses(t *testing.T) {
	every := fromHex(inventories[1].wire)
	t.Run("a cut", func(t *testing.T) {
		for n := range every {
			_, err := DecodeFRU(every[:n])
			wantRefusal(t, err, ipmi.ErrMalformed)
		}
	})
	t.Run("a byte that changed", func(t *testing.T) {
		for i := range every {
			b := slices.Clone(every)
			b[i] ^= 0x10
			if _, err := DecodeFRU(b); err == nil {
				t.Errorf("byte %d", i)
			}
		}
	})
	// Each changes the second part of an inventory, its area, or the header, and balances the sum that covers the change.
	header, chassis, board := [2]int{0, 8}, [2]int{8, 40}, [2]int{40, 96}
	for _, c := range []struct {
		name string
		part [2]int
		at   int
		to   byte
		want error
	}{
		{"another version of the header", header, 0, 2, ipmi.ErrUnserved},
		{"an internal use area", header, 1, 1, ipmi.ErrUnserved},
		{"a pad that is not zero", header, 6, 0xff, ipmi.ErrUnserved},
		{"an area beyond the end", header, 4, 0xff, ipmi.ErrMalformed},
		{"records beyond the end", header, 5, 0xff, ipmi.ErrMalformed},
		{"areas in another order, which overlap", header, 3, 1, ipmi.ErrMalformed},
		{"an area left out", header, 2, 0, ipmi.ErrUnserved},
		{"an area of no length", chassis, 1, 0, ipmi.ErrMalformed},
		{"an area longer than the bytes", chassis, 1, 0xff, ipmi.ErrMalformed},
		{"another version of an area", chassis, 0, 2, ipmi.ErrUnserved},
		{"a binary field", chassis, 3, 0x06, ipmi.ErrUnserved},
		{"a packed field", chassis, 3, 0x86, ipmi.ErrUnserved},
		{"fewer fields than the area has", chassis, 10, 0xc1, ipmi.ErrMalformed},
		{"a field beyond the area", chassis, 16, 0xff, ipmi.ErrMalformed},
		{"a field that takes the checksum", chassis, 16, 0xcf, ipmi.ErrMalformed},
		{"no end mark", chassis, 23, 0xc7, ipmi.ErrMalformed},
		{"padding that is not zero", chassis, 25, 1, ipmi.ErrUnserved},
		{"a language whose text is of two bytes", board, 2, 1, ipmi.ErrUnserved},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := slices.Clone(every)
			b[c.part[0]+c.at] = c.to
			balanced(b[c.part[0]:c.part[1]])
			f, err := DecodeFRU(b)
			if !reflect.DeepEqual(f, FRU{}) {
				t.Errorf("read %+v", f)
			}
			wantRefusal(t, err, c.want)
		})
	}
	for _, c := range []struct {
		name string
		wire string
		want error
	}{
		{"a wrong checksum of the header", "01 00 00 00 00 00 00 fe", ipmi.ErrMalformed},
		{"a wrong checksum of an area", "01 00 01 00 00 00 00 fe  01 01 02 c0 c0 c1 00 ba", ipmi.ErrMalformed},
		{"a checksum in the place of the end mark", "01 00 01 00 00 00 00 fe  01 01 3d c0 c0 c0 c0 c1", ipmi.ErrMalformed},
		{"a wrong checksum of a record's header", "01 00 00 00 00 01 00 fe  c0 82 01 ff bf 01", ipmi.ErrMalformed},
		{"a wrong checksum of a record's data", "01 00 00 00 00 01 00 fe  c0 82 01 ff be 02", ipmi.ErrMalformed},
		{"a record that the end cuts", "01 00 00 00 00 01 00 fe  c0 82 02 ff bd 01", ipmi.ErrMalformed},
		{"no last record", "01 00 00 00 00 01 00 fe  c0 02 01 ff 3e 01", ipmi.ErrMalformed},
		{"a record of another version", "01 00 00 00 00 01 00 fe  c0 81 01 ff bf 01", ipmi.ErrUnserved},
		{"bytes after the last record", "01 00 00 00 00 01 00 fe  c0 82 01 ff be 01 00", ipmi.ErrUnserved},
		{"an internal use area beyond the end", "01 01 00 00 00 00 00 fe", ipmi.ErrMalformed},
		{"a binary field of one byte, which is no end mark", "01 00 01 00 00 00 00 fe  01 01 02 01 41 c0 c1 39",
			ipmi.ErrUnserved},
		{"bytes after the areas", "01 00 00 00 00 00 00 ff 00", ipmi.ErrUnserved},
		{"more padding than an area needs", "01 00 01 00 00 00 00 fe  01 02 02 c0 c0 c1 000000000000000000 ba",
			ipmi.ErrUnserved},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := DecodeFRU(fromHex(c.wire))
			wantRefusal(t, err, c.want)
		})
	}
	t.Run("more than a device's size can say", func(t *testing.T) {
		b := make([]byte, 0x10000)
		copy(b, fromHex(inventories[0].wire))
		_, err := DecodeFRU(b[:0xffff])
		wantRefusal(t, err, ipmi.ErrUnserved)
		_, err = DecodeFRU(b)
		wantRefusal(t, err, ipmi.ErrMalformed)
	})
}
