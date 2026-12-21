// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/platform/profile"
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
		WithSessions(Sessions{Seed: []byte("oem"), Profile: logRules, OEM: []OEMCommand{{Set: at, Form: form},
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
		{"a byte of no word", "/On", words("true", "false"), "\x03", nil, ipmi.ErrField, "/On", "false"},
		{"a null", "/None", text, "", ErrOEMPlace, nil, "", ""},
		{"a text for a number", "/Count", text, "", ErrOEMForm, nil, "", ""},
		{"a word that is no boolean", "/On", words("false", "tall"), "", ErrOEMForm, nil, "", ""},
		{"a word that is another number", "/Count", words("7", "true"), "", ErrOEMForm, nil, "", ""},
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
		body := s.foundAt(boundsPath, s.m.View())
		at, err := redfish.Locate(body, c.at)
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
