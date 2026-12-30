// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// FuzzEntryForms holds a report entry's writer to its word: whatever the captured entry, its stale mark's place and
// the value, the body stays JSON, an entry captured as a string or a JSON boolean keeps its type and one captured as
// null stays null or takes a string, nothing but the value, its Timestamp and its stale mark moves, an invalid value
// captured as a string takes the stated form, and a captured mark says whether the value can be read.
func FuzzEntryForms(f *testing.F) {
	for _, s := range []struct {
		captured               string
		raw                    bool
		mark, value            string
		valid                  bool
		kind, number, spelling byte
		invalid                string
		stale                  byte
	}{
		{"44.500000", false, "true", "40.25", true, 0, 1, 1, "nan", 1},
		{"PT5M", false, "false", "PT1M30S", true, 2, 0, 0, "", 0},
		{"true", false, "false", "false", true, 1, 0, 1, "nan", 1},
		{"1", false, "false", "false", true, 1, 0, 2, "", 1},
		{"38.000000", false, "false", "39.5", false, 0, 0, 0, "nan", 1},
		{"38.000000", false, `"false"`, "39.5", false, 0, 0, 1, "nan", 1},
		{"nan", false, "true", "40.25", true, 0, 2, 0, "", 0},
		{"nan", false, "0", "1e400", true, 0, 1, 0, `"\`, 1},
		{"2.45e+01", false, "true", "40", true, 0, 1, 0, "", 0},
		{"true", true, "true", "true", true, 1, 0, 1, "nan", 2},
		{"true", true, "false", "false", true, 1, 0, 2, "", 0},
		{"null", true, "false", "39.5", false, 0, 0, 0, "nan", 1},
		{"null", true, "true", "40.25", true, 0, 0, 0, "", 1},
		{"38.5", true, "false", "39.5", true, 0, 2, 0, "", 2},
	} {
		f.Add(s.captured, s.raw, s.mark, s.value, s.valid, s.kind, s.number, s.spelling, s.invalid, s.stale)
	}
	f.Fuzz(func(t *testing.T, captured string, raw bool, mark, value string, valid bool, kind, number, spelling byte,
		invalid string, stale byte) {
		q, err := jsontext.AppendQuote(nil, captured)
		if raw {
			q, err = []byte(captured), nil
		}
		if err != nil || !jsontext.Value(q).IsValid() || !jsontext.Value(mark).IsValid() || len(invalid) > 64 ||
			strings.ContainsFunc(invalid, func(r rune) bool { return r < ' ' || r > '~' }) {
			return
		}
		body := `{"MetricValues":[{"MetricValue":` + string(q) + `,"Timestamp":"2026-01-01T00:00:00Z",` +
			`"Oem":{"Synthetic":{"MetricValueStale":` + mark + `}}}]}`
		var was, is struct {
			MetricValues []map[string]any
		}
		if decoded([]byte(body), &was) != nil {
			return
		}
		forms := profile.EntryForms{Bools: profile.Spelling(spelling % 3), Invalid: invalid,
			Stale: []string{"", staleAt, "/MetricValue"}[stale%3]}
		v := machine.Value{Text: value, Validity: machine.Valid}
		if !valid {
			v.Validity = machine.Unpowered
		}
		row := controller.BoundProperty{Pointer: "/MetricValues/0/MetricValue", Key: "q0", Entry: "e0",
			Stamp: "/MetricValues/0/Timestamp", Forms: forms,
			Kind:   []controller.Kind{controller.Number, controller.Bool, controller.Text}[kind%3],
			Number: []profile.Number{profile.AsCaptured, profile.Shortest, profile.IntString}[number%3]}
		stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		src := held{answers: map[string]controller.Resource{report: {Status: 200, Body: []byte(body)}}, head: own}
		clk := clock.NewDriven(epoch)
		s, err := controller.New(src, wrapped, machinetest.New(clk, map[statekey.Key]machine.Value{}), clk,
			controller.WithBinding(controller.Binding{
				Report: func(string) (machine.Value, time.Time, bool) { return v, stamp, true },
				At: func(path string) []controller.BoundProperty {
					return map[string][]controller.BoundProperty{report: {row}}[path]
				}}))
		if err != nil {
			t.Fatal(err)
		}
		got := get(s, report).Body
		if err := decoded(got, &is); err != nil || len(is.MetricValues) != 1 {
			t.Fatalf("served %q, which is no report of one entry", got)
		}
		entry, before := is.MetricValues[0], was.MetricValues[0]["MetricValue"]
		switch after := entry["MetricValue"]; before.(type) {
		case string, bool:
			if reflect.TypeOf(after) != reflect.TypeOf(before) {
				t.Fatalf("served the value %#v, captured %#v: want its type kept", after, before)
			}
		case nil:
			if _, isString := after.(string); after != nil && !isString {
				t.Fatalf("served the value %#v, captured null: want null or a string", after)
			}
		}
		if text, _ := entry["MetricValue"].(string); !valid && invalid != "" && !raw && text != invalid {
			t.Errorf("served the invalid value as %q, want the stated %q", text, invalid)
		}
		if _, captured := synthetic(was.MetricValues[0])["MetricValueStale"].(bool); forms.Stale == staleAt && captured &&
			synthetic(entry)["MetricValueStale"] != !valid {
			t.Errorf("served the stale mark %v for a value valid %v", synthetic(entry)["MetricValueStale"], valid)
		}
		for _, e := range []map[string]any{was.MetricValues[0], entry} {
			delete(e, "MetricValue")
			delete(e, "Timestamp")
			if forms.Stale == staleAt {
				delete(synthetic(e), "MetricValueStale")
			}
		}
		if !reflect.DeepEqual(was, is) {
			t.Errorf("served %s from %s: more than the value, its Timestamp and its mark moved", got, body)
		}
	})
}

// decoded is body read into v, its numbers kept as written, since a JSON number may lie past a float64's range.
func decoded(body []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	return d.Decode(v)
}

// synthetic is the object an entry's stale mark sits in.
func synthetic(entry map[string]any) map[string]any {
	return entry["Oem"].(map[string]any)["Synthetic"].(map[string]any)
}
