// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine/machinetest"
)

// oemSim is a controller that stores every property of one resource, and whose one OEM command sets a place there.
func oemSim(pointer string, form profile.OEMForm) (*Sim, error) {
	const body = `{"Name":"a","On":false,"Count":7,"Tiny":1.5e-254,"None":null,"List":[{"Of":"x","Beside":"y"},{"Of":"z"}]}`
	src := tree{boundsPath: {Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}, Body: []byte(body)}}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	rules := map[Place]WriteRule{}
	for _, name := range []string{"/Name", "/On", "/Count", "/Tiny", "/None", "/List"} {
		rules[Place{boundsPath, name}] = WriteRule{Class: WriteStored}
	}
	at := Place{boundsPath, pointer}
	return New(src, testErrs, machinetest.New(clk, nil), clk, WithBootTime("bmc", 0),
		WithWrites(Writes{Forms: writeForms(), Properties: rules}),
		WithSessions(Sessions{Seed: []byte("oem"), Profile: logRules}),
		WithIPMI(IPMISettings{OEM: []OEMCommand{{Set: at, Form: form},
			{Answer: []OEMField{{TextSource: TextSource{Place: at}, Form: form}}}}}))
}

// A write gives the place a value of the kind that the capture holds there, and what reads it back has its bytes again.
func TestOEMWriteKinds(t *testing.T) {
	number, text := profile.OEMForm{Integer: new(2)}, profile.OEMForm{Text: new(3)}
	words := func(a, b string) profile.OEMForm { return profile.OEMForm{Words: map[string]uint8{a: 1, b: 2}} }
	for _, c := range []struct {
		name, pointer string
		form          profile.OEMForm
		value         string
		err           error  // of the controller
		refused       error  // of the write
		at            string // what is shown then there, or at the array that holds it
		want          string
	}{
		{"a text", "/Name", text, "b\"\x00", nil, nil, "/Name", `"b\""`},
		{"a number", "/Count", number, "\x01\x02", nil, nil, "/Count", "513"},
		{"a number in exponent form too small for an integer", "/Tiny", number, "\x01\x02", nil, nil, "/Tiny", "513"},
		{"a boolean by its words", "/On", words("true", "false"), "\x01", nil, nil, "/On", "true"},
		{"a text by its words", "/Name", words("a", "true"), "\x02", nil, nil, "/Name", `"true"`},
		{"one of a list, beside the rest", "/List/0/Of", text, "new", nil, nil, "/List",
			`[{"Of":"new","Beside":"y"},{"Of":"z"}]`},
		{"a byte of no word", "/On", words("true", "false"), "\x03", nil, ipmitable.ErrField, "/On", "false"},
		{"a null", "/None", text, "", ErrOEMPlace, nil, "", ""},
		{"a text for a number", "/Count", text, "", errOEMForm, nil, "", ""},
		{"a word that is no boolean", "/On", words("false", "tall"), "", errOEMForm, nil, "", ""},
		{"a word that is another number", "/Count", words("7", "true"), "", errOEMForm, nil, "", ""},
		{"a captured word of none", "/Name", words("b", "c"), "", ErrOEMValue, nil, "", ""},
	} {
		s, err := oemSim(c.pointer, c.form)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v, want %v", c.name, err, c.err)
		}
		if err != nil {
			continue
		}
		i := s.IPMITable(t.Context(), func() error { return nil })
		if err := i.RunOEM(0, []byte(c.value)); !errors.Is(err, c.refused) {
			t.Errorf("%s: the write ends %v, want %v", c.name, err, c.refused)
		}
		body := s.foundAt(boundsPath, Live(s.m.View()))
		at, err := jsondoc.Locate(body, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := body[at.Start:at.End]; !json.Valid(got) || string(got) != c.want {
			t.Errorf("%s: %s is shown, want %s", c.name, got, c.want)
		}
		if got := i.OEMAnswer(1); c.refused == nil && string(got) != c.value {
			t.Errorf("%s: it reads % x, want % x", c.name, got, c.value)
		}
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
		got, ok := OEMBytes(c.form, c.value, revision)
		if ok != (c.want != nil) || ok && !bytes.Equal(got, c.want) {
			t.Errorf("%s: % x, %v, want % x", c.name, got, ok, c.want)
		}
		if c.want != nil && len(c.want) != c.form.Size() {
			t.Errorf("%s: a size of %d, want %d", c.name, c.form.Size(), len(c.want))
		}
		if c.back != "" {
			if back, ok := oemValue(c.form, got); !ok || back != c.back {
				t.Errorf("%s: % x says %q, %v, want %q", c.name, got, back, ok, c.back)
			}
		}
	}
	for name, c := range map[string]struct {
		form profile.OEMForm
		data string
	}{"a byte of no word": {words, "\x01"}, "a text with a zero in it": {profile.OEMForm{Text: new(3)}, "a\x00b"},
		"a text that is no UTF-8": {profile.OEMForm{Text: new(3)}, "a\xff\x00"}} {
		if got, ok := oemValue(c.form, []byte(c.data)); ok {
			t.Errorf("%s says %q, want nothing", name, got)
		}
	}
}
