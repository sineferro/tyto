// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform/profile"
)

// oemWhole has a row of each kind.
const oemWhole = "{netFn: 0x30, command: 1, level: user, answer: [{value: 0a0b}]}, " +
	"{netFn: 0x2e, group: 0x0a0b0c, command: 1, level: callback, length: 2, startsWith: '01', code: 0x80, answer: [" +
	"{value: '07'}, {source: 'q:card1.temp0', integer: 2, bigEndian: true}, {source: '/redfish/v1#/Name', text: 8}, " +
	"{source: bmc.image.active, version: device}, {source: host.power, words: {'on': 1, 'off': 0}}]}, " +
	"{netFn: 0x2c, group: 0x51, command: 2, level: administrator, act: host-reset, guard: {host: 'on', code: 0x81}}, " +
	"{netFn: 0x3e, command: 3, level: operator, startsWith: '02', write: {at: '/redfish/v1#/Name', text: 4}}"

func oemRows(rows string) string { return "{oem: {value: [" + rows + "], from: manual}}" }

const misread = "a number that is neither decimal digits nor 0x and hexadecimal digits"

func row(keys string) string { return "{netFn: 0x30, command: 1, level: user, " + keys + "}" }

// oemRefusals are rows a family is refused for: the place named, within the value, and the words.
var oemRefusals = []struct{ name, rows, at, said string }{
	{"no function", "{command: 1, level: user}", "/0", "a command without its netFn, its command or its level"},
	{"no number", "{netFn: 0x30, level: user}", "/0", "a command without its netFn, its command or its level"},
	{"no level", "{netFn: 0x30, command: 1}", "/0", "a command without its netFn, its command or its level"},
	{"a level of none", "{netFn: 0x30, command: 1, level: none}", "/0/level", "a level no session has"},
	{"a function that is no vendor's", "{netFn: 0x2a, command: 0x7f, level: user}", "/0/netFn",
		"a network function that is neither a vendor's nor of a group"},
	{"a response", "{netFn: 0x31, command: 1, level: user}", "/0/netFn",
		"a network function that is neither a vendor's nor of a group"},
	{"a function over six bits", "{netFn: 0x40, command: 1, level: user}", "/0/netFn",
		"a network function that is neither a vendor's nor of a group"},
	{"a group extension of no body", "{netFn: 0x2c, command: 1, level: user}", "/0/group",
		"no code of a defining body, which is one byte"},
	{"a body over a byte", "{netFn: 0x2c, group: 256, command: 1, level: user}", "/0/group",
		"no code of a defining body, which is one byte"},
	{"the bootstrap credentials", "{netFn: 0x2c, group: 0x52, command: 2, level: administrator}", "/0/group",
		"the body of the commands that give credentials for Redfish, which are never served over LAN"},
	{"an OEM group of no manufacturer", "{netFn: 0x2e, command: 1, level: user}", "/0/group",
		"no manufacturer number, which is three bytes"},
	{"a manufacturer over three bytes", "{netFn: 0x2e, group: 0x1000000, command: 1, level: user}", "/0/group",
		"no manufacturer number, which is three bytes"},
	{"a group of a vendor's function", row("group: 1"), "/0/group", "a group that the network function has no place for"},
	{"data that is none", row("startsWith: 0g"), "/0/startsWith", "no bytes in hexadecimal"},
	{"half a byte", row("startsWith: '012'"), "/0/startsWith", "no bytes in hexadecimal"},
	{"data over a request", row("startsWith: '" + strings.Repeat("00", 256) + "'"), "/0/startsWith", "over 255 bytes"},
	{"a length below zero", row("length: -1"), "/0/length", misread},
	{"a length over a request", row("length: 256"), "/0/length", "over 255 bytes"},
	{"a number in octal", "{netFn: 060, command: 1, level: user}", "/0/netFn", misread},
	{"a number with a fraction", row("act: 'on', guard: {host: 'on', code: 1.0}"), "/0/guard/code", misread},
	{"a word in octal", row("answer: [{value: '01'}, {source: host.power, words: {value: 010}}]"), "/0/answer/1/words",
		misread},
	{"a length under the data", row("length: 1, startsWith: '0102'"), "/0/length", "a length under that of the row's startsWith"},
	{"an answer of neither", row("answer: [{value: '01'}, {}]"), "/0/answer/1", "not one of a value and a source"},
	{"an answer of both", row("answer: [{value: '01', source: host.power, integer: 1}]"), "/0/answer/0",
		"not one of a value and a source"},
	{"answer bytes that are none", row("answer: [{value: 0g}]"), "/0/answer/0/value", "no bytes in hexadecimal"},
	{"data in a form", row("answer: [{value: '01', integer: 1}]"), "/0/answer/0", "a form for a value, which is bytes already"},
	{"data in an order", row("answer: [{value: '01', bigEndian: true}]"), "/0/answer/0",
		"a form for a value, which is bytes already"},
	{"a source of no form", row("answer: [{source: host.power}]"), "/0/answer/0",
		"not one form of text, integer, version and words"},
	{"a source of two forms", row("answer: [{source: host.power, integer: 1, version: device}]"), "/0/answer/0",
		"not one form of text, integer, version and words"},
	{"a text beside an integer of none", row("answer: [{source: host.power, text: 4, integer: 0}]"), "/0/answer/0",
		"not one form of text, integer, version and words"},
	{"a text beside no words", row("answer: [{source: host.power, text: 4, words: {}}]"), "/0/answer/0",
		"not one form of text, integer, version and words"},
	{"an integer of no bytes", row("answer: [{source: host.power, integer: 0}]"), "/0/answer/0/integer",
		"an integer that is not of 1, 2 or 4 bytes"},
	{"no words", row("answer: [{source: host.power, words: {}}]"), "/0/answer/0/words", "no words"},
	{"a pattern there is not", row("answer: [{source: bmc.image.active, version: true}]"), "/0/answer/0/version",
		"a pattern of versions there is not: there is device"},
	{"a number of three bytes", row("answer: [{source: host.power, integer: 3}]"), "/0/answer/0/integer",
		"an integer that is not of 1, 2 or 4 bytes"},
	{"a text of no bytes", row("answer: [{source: host.power, text: 0}]"), "/0/answer/0/text",
		"a text outside 1 to 247 bytes"},
	{"a text over an answer", row("answer: [{source: host.power, text: 248}]"), "/0/answer/0/text",
		"a text outside 1 to 247 bytes"},
	{"the order of one byte", row("answer: [{source: host.power, integer: 1, bigEndian: true}]"), "/0/answer/0/bigEndian",
		"an order of bytes for what has none"},
	{"the order of a text", row("answer: [{source: host.power, text: 2, bigEndian: true}]"), "/0/answer/0/bigEndian",
		"an order of bytes for what has none"},
	{"an answer too long", row("answer: [{source: host.power, text: 247}, {value: '01'}]"), "/0/answer",
		"an answer of over 247 bytes"},
	{"an answer too long with its group", "{netFn: 0x2e, group: 1, command: 1, level: user, " +
		"answer: [{source: host.power, text: 245}]}", "/0/answer", "an answer of over 247 bytes"},
	{"an act and a write", row("act: 'on', write: {at: /redfish/v1#/b, integer: 1}"), "/0", "an act and a write"},
	{"a guard of nothing", row("guard: {host: 'on', code: 1}"), "/0/guard", "a guard of no act"},
	{"a guard on another state", row("act: 'on', guard: {host: booted, code: 1}"), "/0/guard/host", "neither on nor off"},
	{"a guard that says all is well", row("act: 'on', guard: {host: 'on'}"), "/0/guard/code",
		"a refusal of code zero, which says that all is well"},
	{"a source beside an act", row("act: 'on', answer: [{value: '01'}, {source: host.power, integer: 1}]"),
		"/0/answer/1/source", "a source in the answer to an act or a write"},
	{"a source beside a write", row("write: {at: /redfish/v1#/b, integer: 1}, answer: [{source: host.power, integer: 1}]"),
		"/0/answer/0/source", "a source in the answer to an act or a write"},
	{"a write at no place", row("write: {integer: 1}"), "/0/write/at",
		"no place, which is a path and the pointer of a member"},
	{"a write at a key", row("write: {at: host.power, integer: 1}"), "/0/write/at",
		"no place, which is a path and the pointer of a member"},
	{"a write at a path that ends in a slash", row("write: {at: /redfish/v1/Managers/1/#/ServiceIdentification, text: 8}"),
		"/0/write/at", "no place, which is a path and the pointer of a member"},
	{"a source at a path that ends in a slash", row("answer: [{source: /redfish/v1/Managers/1/#/Name, text: 8}]"),
		"/0/answer/0/source", "no place, which is a path and the pointer of a member"},
	{"a source at a resource whole", row("answer: [{source: /redfish/v1/Managers/1, text: 8}]"),
		"/0/answer/0/source", "no place, which is a path and the pointer of a member"},
	{"a write of the boot override", row("write: {at: /redfish/v1/Systems/1#/Boot/BootSourceOverrideTarget, text: 8}"),
		"/0/write/at", "a place of the boot settings, which are no command's"},
	{"a write of the boot order", row("write: {at: /redfish/v1/Systems/1#/Boot/BootOrder/0, text: 8}"),
		"/0/write/at", "a place of the boot settings, which are no command's"},
	{"a source of the boot override", row("answer: [{source: /redfish/v1/Systems/1#/Boot/BootSourceOverrideEnabled, text: 8}]"),
		"/0/answer/0/source", "a place of the boot settings, which are no command's"},
	{"a write of no form", row("write: {at: /redfish/v1#/b}"), "/0/write", "not one form of text, integer, version and words"},
	{"a write of a version", row("write: {at: /redfish/v1#/b, version: device}"), "/0/write/version",
		"a version, which its two bytes do not give back"},
	{"a write of words that share a byte", row("write: {at: /redfish/v1#/b, words: {a: 1, b: 2, c: 1}}"), "/0/write/words",
		"two words of one byte, which a write cannot tell apart"},
	{"a write of its length", row("length: 1, write: {at: /redfish/v1#/b, integer: 1}"), "/0/length",
		"a length beside a write, which has that of the row's startsWith and the value"},
	{"a write over a request", row("startsWith: '" + strings.Repeat("00", 252) + "', write: {at: /redfish/v1#/b, integer: 4}"),
		"/0/write", "over 255 bytes with the row's startsWith"},
	{"a row after one of any", row("startsWith: ''") + ", " + row("length: 2, startsWith: '01'"), "/1",
		"a row that no request gets to, as one before it takes them all"},
	{"a row twice", row("length: 2") + ", " + row("length: 1") + ", " + row("length: 2, code: 1"), "/2",
		"a row that no request gets to, as one before it takes them all"},
	{"a write after its like", row("length: 2") + ", " + row("startsWith: '01', write: {at: /redfish/v1#/b, integer: 1}"), "/1",
		"a row that no request gets to, as one before it takes them all"},
	{"a row that only the fourth takes all of", row("startsWith: '01'") + ", " + row("startsWith: '02'") + ", " +
		row("startsWith: '03'") + ", " + row("length: 1") + ", " + row("length: 1, startsWith: '04'"), "/4",
		"a row that no request gets to, as one before it takes them all"},
	{"no rows", "", "", "an empty list"},
	{"too many rows", manyRows(129), "", "over 128 rows"},
}

// manyRows are rows that each have a command of their own.
func manyRows(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("{netFn: 0x30, command: %d, level: user}", i)
	}
	return strings.Join(out, ", ")
}

func TestIPMIOEMRefusals(t *testing.T) {
	for _, c := range oemRefusals {
		t.Run(c.name, func(t *testing.T) {
			_, err := famOf(withIPMI(oemRows(c.rows)))
			refusedAs(t, err, valid("/defaults/ipmi/oem/value"+c.at+": "+c.said))
		})
	}
	_, err := famOf(withIPMI("{commandLevels: {value: [{netFn: 0x30, command: 2, level: user}, " +
		"{netFn: 0x30, command: 1, level: user}], from: manual}, oem: {value: [" + row("length: 1") + "], from: manual}}"))
	refusedAs(t, err, valid("/defaults/ipmi/commandLevels/value/1: a level for a command of oem, whose rows have their own"))
}

// What meets a bound loads, and so does a row that another takes only a part of, of each kind.
func TestIPMIOEMLoads(t *testing.T) {
	for name, rows := range map[string]string{
		"one of each kind":     oemWhole,
		"as many as there are": manyRows(128),
		"the longest answer":   row("length: 255, answer: [{source: host.power, text: 247}]"),
		"the longest request":  row("startsWith: '" + strings.Repeat("00", 251) + "', write: {at: /redfish/v1#/b, integer: 4}"),
		"bytes without quotes": row("startsWith: 0101, answer: [{value: 1e10}, {value: 07}]"),
		"a name like Boot":     row("answer: [{source: /redfish/v1#/BootTime, text: 8}]"),
		"narrower first": row("length: 2, startsWith: '01'") + ", " + row("startsWith: '01'") + ", " + row("length: 2") + ", " +
			row("code: 1"),
		"one group each": "{netFn: 0x2c, group: 1, command: 1, level: user}, {netFn: 0x2c, group: 2, command: 1, level: user}, " +
			"{netFn: 0x2e, group: 1, command: 1, level: user}, {netFn: 0x2e, group: 0x10000, command: 1, level: user}",
	} {
		if _, err := famOf(withIPMI(oemRows(rows))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestIPMIOEMRead(t *testing.T) {
	p := loads(t, withIPMI(oemRows(oemWhole))).Defaults["fam"]
	rows := p.IPMI.OEM.V
	var got []ipmi.OEMMatch
	for _, r := range rows {
		got = append(got, r.Match())
	}
	want := []ipmi.OEMMatch{{NetFn: 0x30, Command: 1, Length: -1, Data: []byte{}},
		{NetFn: 0x2e, Command: 1, Group: []byte{0x0c, 0x0b, 0x0a}, Length: 2, Data: []byte{1}},
		{NetFn: 0x2c, Command: 2, Group: []byte{0x51}, Length: -1, Data: []byte{}},
		{NetFn: 0x3e, Command: 3, Length: 5, Data: []byte{2}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rows are of %+v, want %+v", got, want)
	}
	listed := ""
	for _, s := range p.Sourced(profile.Scope{IPMI: true}) {
		if s.Name == "IPMI OEM commands" {
			listed = s.Value.(string)
		}
	}
	if want := "0x30/0x01 at user constant; 0x2e/0x01 of 0x0a0b0c at callback shows q:card1.temp0, /redfish/v1#/Name, " +
		"bmc.image.active, host.power; 0x2c/0x02 of 0x51 at administrator does host-reset; " +
		"0x3e/0x03 at operator sets /redfish/v1#/Name"; listed != want {
		t.Errorf("the status lists %q, want %q", listed, want)
	}
}

func TestOEMForm(t *testing.T) {
	revision := func(v string) (ipmi.Revision, bool) { return ipmi.Revision{Major: 7, Minor: 0x42}, v == "7.42" }
	number := func(n int) profile.OEMForm { return profile.OEMForm{Integer: new(n)} }
	words := profile.OEMForm{Words: map[string]uint8{"on": 5, "off": 0}}
	for _, c := range []struct {
		name  string
		form  profile.OEMForm
		value string
		want  []byte // nil for a value that the form cannot have
		back  string // what the bytes say again, "" where they are not asked
	}{
		{"a text", profile.OEMForm{Text: new(4)}, "ab", []byte("ab\x00\x00"), "ab"},
		{"a text as wide as its field", profile.OEMForm{Text: new(2)}, "ab", []byte("ab"), "ab"},
		{"a text that is cut", profile.OEMForm{Text: new(2)}, "abc", []byte("ab"), "ab"},
		{"a text cut in a character, which goes whole", profile.OEMForm{Text: new(4)}, "ab\u20ac", []byte("ab\x00\x00"), "ab"},
		{"a text cut after a character", profile.OEMForm{Text: new(5)}, "ab\u20acc", []byte("ab\u20ac"), "ab\u20ac"},
		{"a text with a zero in it", profile.OEMForm{Text: new(4)}, "a\x00b", nil, ""},
		{"a byte", number(1), "255", []byte{255}, "255"},
		{"zero", number(1), "0", []byte{0}, "0"},
		{"over a byte", number(1), "256", nil, ""},
		{"a number that rounds past a byte", number(1), "255.5", nil, ""},
		{"two bytes, the lowest first", number(2), "4660", []byte{0x34, 0x12}, "4660"},
		{"two bytes, the highest first", profile.OEMForm{Integer: new(2), BigEndian: true}, "4660", []byte{0x12, 0x34}, "4660"},
		{"four bytes", number(4), "4294967295", []byte{255, 255, 255, 255}, "4294967295"},
		{"four bytes, the highest first", profile.OEMForm{Integer: new(4), BigEndian: true}, "16909060", []byte{1, 2, 3, 4},
			"16909060"},
		{"over four bytes", number(4), "4294967296", nil, ""},
		{"a fraction, to the nearest", number(1), "40.6", []byte{41}, ""},
		{"a number too small for a whole one", number(2), "1.5e-254", []byte{0, 0}, ""},
		{"below zero", number(1), "-1", nil, ""},
		{"no number", number(1), "On", nil, ""},
		{"not a number", number(4), "NaN", nil, ""},
		{"a version", profile.OEMForm{Version: new(profile.DeviceVersion)}, "7.42", []byte{7, 0x42}, ""},
		{"a version that the pattern does not find", profile.OEMForm{Version: new(profile.DeviceVersion)}, "nightly", nil, ""},
		{"a word", words, "on", []byte{5}, "on"},
		{"a word of zero", words, "off", []byte{0}, "off"},
		{"another word", words, "On", nil, ""},
	} {
		got, ok := c.form.Bytes(c.value, revision)
		if ok != (c.want != nil) || ok && !bytes.Equal(got, c.want) {
			t.Errorf("%s: % x, %v, want % x", c.name, got, ok, c.want)
		}
		if c.want != nil && len(c.want) != c.form.Size() {
			t.Errorf("%s: a size of %d, want %d", c.name, c.form.Size(), len(c.want))
		}
		if c.back != "" {
			if back, ok := c.form.Value(got); !ok || back != c.back {
				t.Errorf("%s: % x says %q, %v, want %q", c.name, got, back, ok, c.back)
			}
		}
	}
	for name, c := range map[string]struct {
		form profile.OEMForm
		data string
	}{"a byte of no word": {words, "\x01"}, "a text with a zero in it": {profile.OEMForm{Text: new(3)}, "a\x00b"},
		"a text that is no UTF-8": {profile.OEMForm{Text: new(3)}, "a\xff\x00"}} {
		if got, ok := c.form.Value([]byte(c.data)); ok {
			t.Errorf("%s says %q, want nothing", name, got)
		}
	}
}
