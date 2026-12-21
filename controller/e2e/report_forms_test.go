// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/platform/profile"
)

const staleAt = "/Oem/Synthetic/MetricValueStale"

// entryKinds is a report holding an entry of each kind: a number, a duration, a boolean spelt as a word and one spelt
// as a digit, and a number whose quantity cannot be read. The first and last carry a stale mark; the first was
// captured marked, so a valid read must clear it.
func entryKinds() string {
	e := func(i int, value, more string) string {
		return `{"MetricId":"M` + string(rune('0'+i)) + `","MetricValue":"` + value +
			`","Timestamp":"2026-01-01T00:00:00Z"` + more + `}`
	}
	return `{"MetricValues":[` + strings.Join([]string{
		e(0, "44.500000", `,"Oem":{"Synthetic":{"MetricValueStale":true}}`),
		e(1, "PT5M", ""),
		e(2, "true", ""),
		e(3, "1", ""),
		e(4, "38.000000", `,"Oem":{"Synthetic":{"MetricValueStale":false}}`),
	}, ",") + `]}`
}

// entryValues are what the report read for each entry: every one valid but the last, which its controller cannot read.
// The first has a trailing zero, which a shortest form drops.
var entryValues = map[string]machine.Value{"e0": valid("40.250"), "e1": valid("PT1M30S"), "e2": valid("false"),
	"e3": valid("false"), "e4": {Text: "39.5", Validity: machine.Unpowered}}

// entrySim answers the report of entryKinds with each entry bound in the forms bodies gives a report, read from
// values, the report's, or where it holds none from inMachine, the machine's by key.
func entrySim(t *testing.T, bodies profile.Bodies, body string, values map[string]machine.Value,
	inMachine map[machine.Key]machine.Value, opts ...controller.Option) *controller.Sim {
	t.Helper()
	kinds := []controller.Kind{controller.Number, controller.Text, controller.Bool, controller.Bool, controller.Number}
	var rows []controller.Bound
	for i, k := range kinds {
		at := "/MetricValues/" + string(rune('0'+i))
		rows = append(rows, controller.Bound{Pointer: at + "/MetricValue", Key: machine.Quantity("q" + string(rune('0'+i))),
			Kind: k, Number: bodies.Numbers[profile.Report].V, Entry: "e" + string(rune('0'+i)), Stamp: at + "/Timestamp",
			Forms: bodies.Report.V})
	}
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	read := func(id string) (machine.Value, time.Time, bool) { v, ok := values[id]; return v, stamp, ok }
	src := held{answers: map[string]controller.Resource{report: {Status: 200, Body: []byte(body)}}, head: own}
	clk := clock.NewDriven(epoch)
	m := machinetest.New(clk, inMachine)
	opts = append(opts, controller.WithBinding(controller.Binding{Report: read,
		At: func(path string) []controller.Bound { return map[string][]controller.Bound{report: rows}[path] }}))
	s, err := controller.New(src, wrapped, m, clk, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// stating is a family that states every report form: numbers shortest, booleans as words, an invalid value as
// "nan", and a stale mark.
var stating = profile.Bodies{
	Numbers: map[profile.Surface]profile.Value[profile.Number]{profile.Report: {V: profile.Shortest, From: profile.Manual}},
	Report: profile.Value[profile.EntryForms]{V: profile.EntryForms{Bools: profile.Words, Invalid: "nan", Stale: staleAt},
		From: profile.Manual},
}

// unmarked is stating with no stale mark: an invalid form stated does not imply one.
var unmarked = profile.Bodies{Numbers: stating.Numbers,
	Report: profile.Value[profile.EntryForms]{V: profile.EntryForms{Bools: profile.Words, Invalid: "nan"}, From: profile.Manual}}

// A report entry's MetricValue is a string in the form its family states, or in the generic default where it states
// none; an invalid quantity's entry takes the family's invalid form, and its stale mark where the family states one.
func TestRenderEntryForms(t *testing.T) {
	t.Run("T-TELEM-004", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			bodies profile.Bodies
			want   []string // each entry's MetricValue and mark, in order
		}{
			{"a family that states its forms", stating, []string{`"40.25"`, `"PT1M30S"`, `"false"`, `"false"`, `"nan"`,
				`"MetricValueStale":false`, `"MetricValueStale":true`}},
			{"a family that states none", profile.Bodies{}, []string{`"40.250000"`, `"PT1M30S"`, `"false"`, `"0"`,
				`"38.000000"`, `"MetricValueStale":true`, `"MetricValueStale":false`}},
			{"a family that states an invalid form and no stale mark", unmarked, []string{`"40.25"`, `"PT1M30S"`, `"false"`,
				`"false"`, `"nan"`, `"MetricValueStale":true`, `"MetricValueStale":false`}},
		} {
			t.Run(c.name, func(t *testing.T) {
				got := string(get(entrySim(t, c.bodies, entryKinds(), entryValues, nil), report).Body)
				if want := renderedKinds(c.want); got != want {
					t.Errorf("%s,\nwant %s", got, want)
				}
			})
		}
	})
	t.Run("an entry captured as a JSON literal keeps its type", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"MetricValue":"true"`, `"MetricValue":true`, 1)
		body = strings.Replace(body, `"MetricValue":"38.000000"`, `"MetricValue":null`, 1)
		got := string(get(entrySim(t, stating, body, entryValues, nil), report).Body)
		for _, want := range []string{`"MetricId":"M2","MetricValue":false,`, `"MetricId":"M4","MetricValue":null,`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s, want %s", got, want)
			}
		}
	})
	t.Run("an entry captured as null with a value now read takes its number form as a string", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"MetricValue":"44.500000"`, `"MetricValue":null`, 1)
		for _, c := range []struct {
			number profile.Number
			want   string
		}{{profile.AsCaptured, `"40.25"`}, {profile.Shortest, `"40.25"`}, {profile.IntString, `"40"`}} {
			b := profile.Bodies{Numbers: map[profile.Surface]profile.Value[profile.Number]{profile.Report: {V: c.number}}}
			got := string(get(entrySim(t, b, body, entryValues, nil), report).Body)
			if !strings.Contains(got, `"MetricId":"M0","MetricValue":`+c.want+`,`) {
				t.Errorf("%v: %s, want the first entry %s", c.number, got, c.want)
			}
		}
	})
	t.Run("a stale mark stated at the entry's value yields to the value", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"MetricValue":"true"`, `"MetricValue":true`, 1)
		b := stating
		b.Report.V.Stale = "/MetricValue"
		values := maps.Clone(entryValues)
		values["e2"] = valid("true")
		got := string(get(entrySim(t, b, body, values, nil), report).Body)
		if want := `"MetricId":"M2","MetricValue":true,`; !strings.Contains(got, want) {
			t.Errorf("%s, want %s", got, want)
		}
	})
	t.Run("a stale mark is written only where the entry was captured holding it as true or false", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"Oem":{"Synthetic":{"MetricValueStale":false}}`,
			`"Oem":{"Synthetic":{"MetricValueStale":"false"}}`, 1)
		body = strings.Replace(body, `,"Oem":{"Synthetic":{"MetricValueStale":true}}`, "", 1)
		got := string(get(entrySim(t, stating, body, entryValues, nil), report).Body)
		want := strings.Replace(strings.Replace(body, `"44.500000"`, `"40.25"`, 1), `"38.000000"`, `"nan"`, 1)
		want = strings.NewReplacer(`"PT5M"`, `"PT1M30S"`, `"true"`, `"false"`, `"1"`, `"false"`).Replace(want)
		if got != want {
			t.Errorf("%s,\nwant %s", got, want)
		}
	})
	t.Run("a pinned entry is left whole, its mark with it", func(t *testing.T) {
		const was, is = `"MetricValueStale":false}`, `"MetricValueStale":false} `
		pin := stubPins{"/MetricValues/4/Oem/Synthetic/MetricValueStale", was, is}
		got := string(get(entrySim(t, stating, entryKinds(), entryValues, nil, controller.WithPins(pin, false)), report).Body)
		if !strings.Contains(got, `"MetricValue":"38.000000","Timestamp":"2026-01-01T00:00:00Z","Oem":{"Synthetic":{`+is) {
			t.Errorf("%s, want the pinned entry as captured, its mark too", got)
		}
	})
	t.Run("an entry whose quantity neither the report nor the machine holds is left whole, its mark too", func(t *testing.T) {
		values := maps.Clone(entryValues)
		delete(values, "e4")
		got := string(get(entrySim(t, stating, entryKinds(), values, nil), report).Body)
		if !strings.Contains(got, `"MetricValue":"38.000000","Timestamp":"2026-01-01T00:00:00Z",`+
			`"Oem":{"Synthetic":{"MetricValueStale":false}}`) {
			t.Errorf("%s, want the last entry as captured, its mark too", got)
		}
	})
	t.Run("an entry the report does not know shows the machine's value, in its forms and marked by it", func(t *testing.T) {
		values := maps.Clone(entryValues)
		delete(values, "e0")
		for _, c := range []struct {
			v     machine.Value
			value string
			mark  string
		}{{valid("40.25"), `"40.25"`, "false"}, {machine.Value{Text: "40.25", Validity: machine.Absent}, `"nan"`, "true"}} {
			inMachine := map[machine.Key]machine.Value{machine.Quantity("q0"): c.v}
			got := string(get(entrySim(t, stating, entryKinds(), values, inMachine), report).Body)
			if want := `"MetricId":"M0","MetricValue":` + c.value + `,"Timestamp":"2026-01-01T00:00:00Z",` +
				`"Oem":{"Synthetic":{"MetricValueStale":` + c.mark + `}}`; !strings.Contains(got, want) {
				t.Errorf("%s, want the first entry %s", got, want)
			}
		}
	})
	t.Run("an entry captured in exponent form keeps it", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"44.500000"`, `"2.45e+01"`, 1)
		values := maps.Clone(entryValues)
		values["e0"] = valid("40")
		for _, c := range []struct {
			name   string
			number profile.Number
			want   string
		}{{"as captured", profile.AsCaptured, `"4.00e+01"`}, {"shortest", profile.Shortest, `"4e+01"`}} {
			b := profile.Bodies{Numbers: map[profile.Surface]profile.Value[profile.Number]{profile.Report: {V: c.number}}}
			got := string(get(entrySim(t, b, body, values, nil), report).Body)
			if !strings.Contains(got, `"MetricId":"M0","MetricValue":`+c.want+`,`) {
				t.Errorf("%s: %s, want the first entry %s", c.name, got, c.want)
			}
		}
	})
	t.Run("a signal fixed in exponent form is written as it is where the entry shows no decimals", func(t *testing.T) {
		values := maps.Clone(entryValues)
		values["e0"] = valid("1.50e-254")
		for _, c := range []struct {
			captured string
			number   profile.Number
			want     string
		}{
			{`""`, profile.AsCaptured, `"1.50e-254"`},
			{`"N/A"`, profile.AsCaptured, `"1.50e-254"`},
			{`null`, profile.AsCaptured, `"1.50e-254"`},
			{`"44.500000"`, profile.Shortest, `"1.50e-254"`},
			{`"44.500000"`, profile.AsCaptured, `"0.000000"`},
			{`"N/A"`, profile.IntString, `"0"`},
		} {
			body := strings.Replace(entryKinds(), `"44.500000"`, c.captured, 1)
			b := profile.Bodies{Numbers: map[profile.Surface]profile.Value[profile.Number]{profile.Report: {V: c.number}}}
			got := string(get(entrySim(t, b, body, values, nil), report).Body)
			if !strings.Contains(got, `"MetricId":"M0","MetricValue":`+c.want+`,`) {
				t.Errorf("captured %s in form %v: %s, want the first entry %s", c.captured, c.number, got, c.want)
			}
		}
	})
	t.Run("an entry captured with no number in it takes its family's number form, shortest by default", func(t *testing.T) {
		body := strings.Replace(entryKinds(), `"44.500000"`, `"nan"`, 1)
		for _, c := range []struct {
			name   string
			number profile.Number
			want   string
		}{{"as captured", profile.AsCaptured, `"40.25"`}, {"int-string", profile.IntString, `"40"`}} {
			b := profile.Bodies{Numbers: map[profile.Surface]profile.Value[profile.Number]{profile.Report: {V: c.number}}}
			got := string(get(entrySim(t, b, body, entryValues, nil), report).Body)
			if !strings.Contains(got, `"MetricId":"M0","MetricValue":`+c.want+`,`) {
				t.Errorf("%s: %s, want the first entry %s", c.name, got, c.want)
			}
		}
	})
}

// renderedKinds is entryKinds with its five values and two marks, in order, as want gives them.
func renderedKinds(want []string) string {
	out := entryKinds()
	for i, was := range []string{`"44.500000"`, `"PT5M"`, `"true"`, `"1"`, `"38.000000"`} {
		out = strings.Replace(out, `"MetricId":"M`+string(rune('0'+i))+`","MetricValue":`+was,
			`"MetricId":"M`+string(rune('0'+i))+`","MetricValue":`+want[i], 1)
	}
	out = strings.Replace(out, `"MetricValueStale":true`, "\x00", 1)
	out = strings.Replace(out, `"MetricValueStale":false`, want[6], 1)
	return strings.Replace(out, "\x00", want[5], 1)
}
