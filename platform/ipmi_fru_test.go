// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/platform"
)

// The contents of a device that has one record alone, of a device with nothing but its header, and of one with a board whose
// maker is stated in a form that tyto does not write.
const (
	recordDevice = "01000000000100fec08201ffbe01"
	emptyDevice  = "01000000000000ff"
	bcdDevice    = "01000001000000fe 0102000000004112c0c0c0c0c10000e9"
)

// customs is a list of n custom fields, each of so many characters or, for a negative count, bound.
func customs(n, characters int) string {
	one := "{source: \"q:a.serial\"}"
	if characters >= 0 {
		one = "{value: " + strings.Repeat("x", characters) + "}"
	}
	return "custom: [" + strings.Join(slices.Repeat([]string{one}, n), ", ") + "]"
}

const (
	saidText   = ": a text of one character, of over 63, or outside Latin-1"
	saidSource = ": not one of a source and a value"
)

var fruCases = []struct {
	name, devices string
	said          string // after /ipmi/fru/, and empty where the tree loads
}{
	{"each area", "{id: 0, chassis: {}}, {id: 254, board: {}}, {id: 1, part: a, product: {}}, " +
		"{id: 2, multiRecords: [{type: 1}]}, {id: 3, raw: " + recordDevice + "}", ""},
	{"no id", "{board: {}}", "0/id: left out"},
	{"the reserved id", "{id: 255, board: {}}", "0/id: a device id of FFh, which is reserved"},
	{"an id past a byte", "{id: 256, board: {}}", "0/id: " + wrongType},
	{"an id twice", "{id: 1, board: {}}, {id: 1, raw: " + recordDevice + "}", "1/id: the id of another device"},
	{"nothing in it", "{id: 1}", "0: neither an area nor bytes"},
	{"a key there is not", "{id: 1, board: {zqcanary: {value: ab}}}", "a value"},
	{"a null", "{id: 1, board: ~}", "null"},

	{"a chassis text", "{id: 1, chassis: {partNumber: {value: a}}}", "0/chassis/partNumber" + saidText},
	{"a board text", "{id: 1, board: {fileID: {value: " + strings.Repeat("x", 64) + "}}}", "0/board/fileID" + saidText},
	{"a product text", "{id: 1, product: {assetTag: {value: \"a\\u0100\"}}}", "0/product/assetTag" + saidText},
	{"a custom text", "{id: 1, product: {custom: [{value: ab}, {value: a}]}}", "0/product/custom/1" + saidText},
	{"texts that just fit", "{id: 1, board: {manufacturer: {value: ab}, productName: {value: \"" + strings.Repeat("\\u00e9", 63) +
		"\"}, partNumber: {value: \"\"}}}", ""},
	{"a text of nothing", "{id: 1, board: {serialNumber: {}}}", "0/board/serialNumber" + saidSource},
	{"a custom text of nothing", "{id: 1, board: {custom: [{}]}}", "0/board/custom/0" + saidSource},
	{"a text of both", "{id: 1, board: {serialNumber: {source: host.power, value: ab}}}", "0/board/serialNumber" + saidSource},
	{"a place at no pointer", "{id: 1, board: {serialNumber: {source: /redfish/v1/Chassis/1}}}",
		"0/board/serialNumber: no place, which is a path and the pointer of a member"},
	{"a presence", "{id: 1, board: {serialNumber: {source: \"c:card\"}}}",
		"0/board/serialNumber: a part's presence, which is no text"},

	{"a language of two bytes to a character", "{id: 1, board: {language: 1}}",
		"0/board: ipmi: value does not fit its field: language code"},
	{"a product's", "{id: 1, product: {language: 24}}", "0/product: ipmi: value does not fit its field: language code"},
	{"the last date", "{id: 1, board: {manufactured: 2027-11-24T20:15:00Z}}", ""},
	{"a date past it", "{id: 1, board: {manufactured: 2027-11-25}}",
		"0/board: ipmi: value does not fit its field: manufacturing date"},
	{"a date before the first", "{id: 1, board: {manufactured: 1996-01-01}}",
		"0/board: ipmi: value does not fit its field: manufacturing date"},
	{"a date that is the zero one", "{id: 1, board: {manufactured: 0001-01-01}}",
		"0/board/manufactured: a date that reads as left out"},

	// 31 fields of 64 bytes leave an area 1991 bytes before its padding, of the 2040 it may have.
	{"an area that its texts fill", "{id: 1, chassis: {" + customs(31, 63) + "}}", ""},
	{"an area past its length", "{id: 1, chassis: {" + customs(32, 63) + "}}",
		"0/chassis: ipmi: value does not fit its field: length of an area"},
	{"an area that may come to be so", "{id: 1, chassis: {" + customs(32, -1) + "}}",
		"0/chassis: ipmi: value does not fit its field: length of an area"},
	{"an area too far in", "{id: 1, chassis: {" + customs(31, 63) + "}, board: {" + customs(30, 2) + "}, product: {}}",
		"0: ipmi: value does not fit its field: offset of an area"},
	{"record data that is none", "{id: 1, multiRecords: [{type: 1}, {type: 2, data: zqcanary}]}",
		"0/multiRecords/1/data: no bytes in hexadecimal"},
	{"the most record data", "{id: 1, multiRecords: [{type: 1, data: " + strings.Repeat("00", 255) + "}]}", ""},
	{"more than that", "{id: 1, multiRecords: [{type: 1, data: " + strings.Repeat("00", 256) + "}]}",
		"0/multiRecords/0/data: over 255 bytes"},

	{"a device past its length", "{id: 1, multiRecords: [" + strings.Join(slices.Repeat([]string{"{type: 1, data: " +
		strings.Repeat("00", 255) + "}"}, 253), ", ") + "]}", "0: ipmi: value does not fit its field: size of the device"},
	{"raw of a form that is not written", "{id: 1, raw: \"" + squeezed(bcdDevice) + "\"}", ""},
	{"raw with an internal use area", "{id: 1, raw: \"01010000000000fe0102030405060708\"}", ""},
	{"raw of nothing but a header", "{id: 1, raw: \"" + emptyDevice + "\"}", ""},
	{"raw with bytes after", "{id: 1, raw: \"" + emptyDevice + "ffff\"}", ""},
	{"raw beside an area", "{id: 1, board: {}, raw: \"" + emptyDevice + "\"}", "0/raw: bytes beside an area"},
	{"raw of no hexadecimal", "{id: 1, raw: zqcanary}", "0/raw: no bytes in hexadecimal"},
	{"raw of nothing", "{id: 1, raw: \"\"}", "0/raw: ipmi: malformed: size of the device"},
	{"raw of a wrong checksum", "{id: 1, raw: \"01000000000000fe\"}", "0/raw: ipmi: malformed: checksum of the header"},
	{"raw cut short", "{id: 1, raw: " + recordDevice[:26] + "}", "0/raw: ipmi: malformed: length of a record"},
	{"raw of the longest", "{id: 1, raw: \"" + emptyDevice + strings.Repeat("ff", 0xffff-8) + "\"}", ""},
	{"raw too long", "{id: 1, raw: \"" + emptyDevice + strings.Repeat("ff", 0x10000-8) + "\"}",
		"0/raw: longer than a device can be"},
}

func TestIPMIDevices(t *testing.T) {
	for _, c := range fruCases {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith("{fru: [" + c.devices + "]}")}), b1)
			if c.said == "" {
				if err != nil || len(p.Sets["bmc"].IPMI.FRU) == 0 {
					t.Fatalf("Load = %v, want the devices", err)
				}
				return
			}
			want := "platform: " + bmcSet + " is not valid platform data"
			switch c.said {
			case "a value": // of a type the decoder refuses, which it says nothing more of
			case "null":
				want += ": /ipmi: a null, which would read as left out"
			default:
				want += ": /ipmi/fru/" + c.said
			}
			if !errors.Is(err, platform.ErrMalformed) || err.Error() != want {
				t.Errorf("Load = %v, want %q", err, want)
			}
		})
	}
}

// each is every text that an area may have, of so many fields as the sources and values to follow.
func each(names []string, area string) string {
	var fields []string
	for n, name := range names {
		field := fmt.Sprintf("%s: {source: \"q:%s-%s\"}", name, area, name)
		if n%2 == 1 {
			field = fmt.Sprintf("%s: {value: %s-%s}", name, area, name)
		}
		fields = append(fields, field)
	}
	return strings.Join(fields, ", ") + ", custom: [{value: " + area + "-first}, {source: \"q:" + area + "-second\"}]"
}

var (
	chassisFields = []string{"partNumber", "serialNumber"}
	boardFields   = []string{"manufacturer", "productName", "serialNumber", "partNumber", "fileID"}
	productFields = []string{"manufacturer", "name", "partNumber", "version", "serialNumber", "assetTag", "fileID"}
)

// Each text stands in the field that its key names, and the sources are told by their places.
func TestIPMIDeviceImage(t *testing.T) {
	i := load(t, tree(map[string]string{bmcSet: ipmiWith("{fru: [{id: 7, part: card, chassis: {type: 0x17, " +
		each(chassisFields, "chassis") + "}, board: {manufactured: 2024-05-17T13:45:30Z, " + each(boardFields, "board") +
		"}, product: {language: 25, " + each(productFields, "product") +
		"}, multiRecords: [{type: 0xc0, data: 010203}, {type: 0xd1}]}, {id: 3, raw: \"" + squeezed(bcdDevice) + "\"}]}")}),
		b1).Sets["bmc"].IPMI
	got, err := i.Devices()
	if err != nil || len(got) != 2 || got[0].ID != 7 || got[0].Part != "card" || got[1].ID != 3 || got[1].Part != "" {
		t.Fatalf("Devices = %+v, %v", got, err)
	}
	var places []string
	for _, b := range got[0].Bound {
		places = append(places, b.At+" "+b.Source)
	}
	if want := []string{"chassis/partNumber q:chassis-partNumber", "chassis/custom/1 q:chassis-second",
		"board/manufacturer q:board-manufacturer", "board/serialNumber q:board-serialNumber", "board/fileID q:board-fileID",
		"board/custom/1 q:board-second", "product/manufacturer q:product-manufacturer",
		"product/partNumber q:product-partNumber", "product/serialNumber q:product-serialNumber",
		"product/fileID q:product-fileID", "product/custom/1 q:product-second"}; !slices.Equal(places, want) {
		t.Errorf("the bound texts are %q, want %q", places, want)
	}
	want := records.FRU{
		Chassis: &records.Chassis{Type: 0x17, PartNumber: "chassis-partNumber", SerialNumber: "chassis-serialNumber",
			Custom: []string{"chassis-first", "chassis-second"}},
		Board: &records.Board{Manufactured: time.Date(2024, 5, 17, 13, 45, 0, 0, time.UTC), Manufacturer: "board-manufacturer",
			ProductName: "board-productName", SerialNumber: "board-serialNumber", PartNumber: "board-partNumber",
			FileID: "board-fileID", Custom: []string{"board-first", "board-second"}},
		Product: &records.Product{Language: 25, Manufacturer: "product-manufacturer", Name: "product-name",
			PartNumber: "product-partNumber", Version: "product-version", SerialNumber: "product-serialNumber",
			AssetTag: "product-assetTag", FileID: "product-fileID", Custom: []string{"product-first", "product-second"}},
		MultiRecords: []records.MultiRecord{{Type: 0xc0, Data: []byte{1, 2, 3}}, {Type: 0xd1}}}
	encoded, err := records.EncodeFRU(want)
	if err != nil {
		t.Fatal(err)
	}
	read := func(source string) string { return strings.TrimPrefix(source, "q:") }
	if b := got[0].Image(read); !slices.Equal(b, encoded) {
		t.Errorf("the device is\n% x, want\n% x", b, encoded)
	}
	if b := got[1].Image(read); hex.EncodeToString(b) != squeezed(bcdDevice) || got[1].Bound != nil {
		t.Errorf("the raw device is % x, with the bound texts %v", b, got[1].Bound)
	}

	// A text that the areas cannot hold is an empty field, and the others stay.
	for text, shown := range map[string]string{"": "", "a": "", "ab": "ab",
		strings.Repeat("\u00e9", 63): strings.Repeat("\u00e9", 63),
		strings.Repeat("x", 64):      "", "a\u0100b": ""} {
		f, err := records.DecodeFRU(got[0].Image(func(source string) string {
			if source == "q:board-serialNumber" {
				return text
			}
			return read(source)
		}))
		if err != nil || f.Board.SerialNumber != shown || f.Board.PartNumber != "board-partNumber" {
			t.Errorf("%q is shown as %+v, %v, want %q", text, f.Board, err, shown)
		}
	}
}

// Every bound text may be as long as a text can be, in a device that loaded.
func TestIPMIDeviceFills(t *testing.T) {
	i := load(t, tree(map[string]string{bmcSet: ipmiWith("{fru: [{id: 1, chassis: {" + customs(31, -1) + "}}]}")}),
		b1).Sets["bmc"].IPMI
	got, err := i.Devices()
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 63)
	f, err := records.DecodeFRU(got[0].Image(func(string) string { return long }))
	if err != nil || !slices.Equal(f.Chassis.Custom, slices.Repeat([]string{long}, 31)) {
		t.Errorf("the longest texts are read as %+v, %v", f.Chassis, err)
	}
}
