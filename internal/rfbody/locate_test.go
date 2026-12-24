// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// pointed is a body whose names need every escape a pointer has, with an array of an object, kept as written.
const pointed = `{"A" : {"b/c":1, "d~e": [10 , {"F":"x"}]}, "G":"y", "":3, "H":{"":{"i":null}}, "t~":4, "u~2":5}`

// locatedAt are pointers into pointed and the bytes each names, exactly as written.
var locatedAt = []struct{ pointer, want string }{
	{"/A/b~1c", "1"},
	{"/A/d~0e/0", "10"},
	{"/A/d~0e/1/F", `"x"`},
	{"/A/d~0e", `[10 , {"F":"x"}]`},
	{"/A", `{"b/c":1, "d~e": [10 , {"F":"x"}]}`},
	{"/G", `"y"`},
	{"/", "3"},
	{"/H//i", "null"},
}

// unlocated are pointers that name nothing in pointed, or are not pointers, though a name as written matches.
var unlocated = []string{
	"", "A", "/t~", "/u~2", "/Z", "/a", "/A/b~2c", "/A/b~", "/A/b~1c~", "/A/b/c", "/A/d~0e/2", "/A/d~0e/01", "/A/d~0e/-",
	"/A/d~0e/+1", "/A/d~0e/1e0", "/A/d~0e/ 0", "/A/d~0e/99999999999999999999", "/G/0", "/A/b~1c/0", "/A/d~0e/0/x",
	"/" + strings.Repeat("H/", 70),
}

func TestLocate(t *testing.T) {
	t.Run("a pointer names the value it points at, as the body writes it", func(t *testing.T) {
		for _, c := range locatedAt {
			s, err := rfbody.Locate([]byte(pointed), c.pointer)
			if err != nil || pointed[s.Start:s.End] != c.want {
				t.Errorf("Locate(%q) = %+v %v, want %q", c.pointer, s, err, c.want)
			}
		}
	})
	t.Run("a pointer that names nothing the body holds, or is malformed, is refused", func(t *testing.T) {
		for _, p := range unlocated {
			if s, err := rfbody.Locate([]byte(pointed), p); !errors.Is(err, rfbody.ErrPointer) {
				t.Errorf("Locate(%q) = %+v %v, want ErrPointer", p, s, err)
			}
		}
	})
	t.Run("a body that is not one well-formed object is refused", func(t *testing.T) {
		for _, body := range []string{`[{"A":1}]`, `{"A":1,"A":2}`, `{"B":{"A":1,"A":2},"A":1}`, `{"A":`, `{"A":1} x`, `"A"`,
			``} {
			if s, err := rfbody.Locate([]byte(body), "/A"); err == nil {
				t.Errorf("Locate in %q = %+v, want refused", body, s)
			}
		}
	})
}

// report is a metric report whose entries hold every case: a property of its own, a property two entries share with
// their ids apart, an entry with no property, one with no value, and one whose property is not a string.
const report = `{"Id":"R","MetricValues":[` +
	`{"MetricId":"T","MetricProperty":"/p#/a","MetricValue":"1","Timestamp":"t"},` +
	`{"MetricId":"U","MetricProperty":"/p#/b","MetricValue":"2"},` +
	`{"MetricProperty":"/p#/b","MetricId":"V","MetricValue":"3"},` +
	`{"MetricId":"W","MetricValue":"4"},` +
	`{"MetricId":"X","MetricProperty":"/p#/e"},` +
	`{"MetricId":"Y","MetricProperty":7,"MetricValue":"6"}]}`

// metricValue is where the MetricValue sits of the one entry of body that reports property, and whose MetricId is id where
// id is given, by LocateAll alone.
func metricValue(body []byte, property, id string) (redfish.Span, error) {
	spans, found, err := rfbody.LocateAll(body, []rfbody.Address{{Property: property, ID: id}})
	switch {
	case err != nil:
		return redfish.Span{}, err
	case !found[0]:
		return redfish.Span{}, rfbody.ErrPointer
	}
	return spans[0], nil
}

func TestMetricValue(t *testing.T) {
	t.Run("an entry is named by its property, and by its id where two share the property", func(t *testing.T) {
		for _, c := range []struct{ property, id, want string }{
			{"/p#/a", "", `"1"`}, {"/p#/a", "T", `"1"`}, {"/p#/b", "U", `"2"`}, {"/p#/b", "V", `"3"`},
		} {
			s, err := metricValue([]byte(report), c.property, c.id)
			if err != nil || report[s.Start:s.End] != c.want {
				t.Errorf("MetricValue(%q, %q) = %+v %v, want %q", c.property, c.id, s, err, c.want)
			}
		}
	})
	t.Run("a tie left open, an id that is not the entry's, or an entry not there is refused", func(t *testing.T) {
		for _, c := range []struct{ property, id string }{
			{"/p#/b", ""}, {"/p#/a", "U"}, {"/p#/c", ""}, {"", "W"}, {"", ""}, {"/p#/e", ""}, {"7", ""}, {"/p#/b", "W"},
		} {
			if s, err := metricValue([]byte(report), c.property, c.id); !errors.Is(err, rfbody.ErrPointer) {
				t.Errorf("MetricValue(%q, %q) = %+v %v, want ErrPointer", c.property, c.id, s, err)
			}
		}
	})
	t.Run("a body with no list of entries is refused", func(t *testing.T) {
		for _, body := range []string{`{"Id":"R"}`, `{"MetricValues":{"MetricProperty":"/p#/a","MetricValue":"1"}}`,
			`{"MetricValues":["/p#/a"]}`, `[{"MetricProperty":"/p#/a","MetricValue":"1"}]`, `{"MetricValues":[`} {
			if s, err := metricValue([]byte(body), "/p#/a", ""); err == nil {
				t.Errorf("MetricValue in %q = %+v, want refused", body, s)
			}
		}
	})
}

// Addresses that lie inside one another are each located, as each is when asked for alone.
func TestLocateAll(t *testing.T) {
	t.Run("a value and what lies inside it, asked for at once, are each located", func(t *testing.T) {
		var as []rfbody.Address
		for _, c := range locatedAt {
			as = append(as, rfbody.Address{Pointer: c.pointer})
		}
		spans, found, err := rfbody.LocateAll([]byte(pointed), as)
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range locatedAt {
			if !found[i] || pointed[spans[i].Start:spans[i].End] != c.want {
				t.Errorf("%q = %+v %v, want %q", c.pointer, spans[i], found[i], c.want)
			}
		}
	})
	t.Run("an entry's value and places in the list of entries, asked for at once, are each located", func(t *testing.T) {
		as := []rfbody.Address{{Pointer: "/MetricValues"}, {Pointer: "/MetricValues/1/MetricValue"}, {Property: "/p#/a"}}
		spans, found, err := rfbody.LocateAll([]byte(report), as)
		if err != nil {
			t.Fatal(err)
		}
		whole := report[strings.IndexByte(report, '[') : len(report)-1]
		for i, want := range []string{whole, `"2"`, `"1"`} {
			if !found[i] || report[spans[i].Start:spans[i].End] != want {
				t.Errorf("%+v = %+v %v, want %q", as[i], spans[i], found[i], want)
			}
		}
	})
}

// FuzzLocateAll holds that whatever is asked for at once, each address is answered as when it is asked for alone.
func FuzzLocateAll(f *testing.F) {
	f.Add([]byte(pointed), "/A", "/A/d~0e", "/A/d~0e/1/F", "")
	f.Add([]byte(pointed), "/A/d~0e/1", "/A/b~1c", "/A/d~0e/2", "")
	f.Add([]byte(pointed), "/H", "/H//i", "/G/0", "")
	f.Add([]byte(report), "/MetricValues", "/MetricValues/1/MetricValue", "/Id", "/p#/a")
	f.Add([]byte(`{"A":{"B":[{"C":{}}]}}`), "/A", "/A/B/0", "/A/B/0/C", "")
	f.Add([]byte(`{"A":{"B":1,"B":2}}`), "/A", "/A/B", "", "")
	f.Add([]byte(`{"A":[{"B":1}`), "/A", "/A/0/B", "", "")
	f.Add([]byte(`{"A":`+strings.Repeat("[", 80)+strings.Repeat("]", 80)+`}`), "/A", "/A/0/0", "/A/0/0/0", "")
	f.Fuzz(func(t *testing.T, body []byte, one, two, three, property string) {
		parent := one[:max(strings.LastIndexByte(one, '/'), 0)]
		as := []rfbody.Address{{Pointer: one}, {Pointer: two}, {Pointer: three}, {Pointer: parent}, {Property: property}}
		spans, found, err := rfbody.LocateAll(body, as)
		for i, a := range as {
			var alone redfish.Span
			var e error
			switch {
			case a.Property != "":
				alone, e = metricValue(body, a.Property, "")
			default:
				alone, e = rfbody.Locate(body, a.Pointer)
			}
			switch {
			case err != nil:
				if e == nil || errors.Is(e, rfbody.ErrPointer) {
					t.Fatalf("%+v alone = %v, and refused among others: %v", a, e, err)
				}
			case e == nil:
				if !found[i] || spans[i] != alone {
					t.Fatalf("%+v = %+v %v among others, %+v alone", a, spans[i], found[i], alone)
				}
			case !errors.Is(e, rfbody.ErrPointer) || found[i]:
				t.Fatalf("%+v = %v among others, %v alone", a, found[i], e)
			}
		}
	})
}

// FuzzLocate holds that whatever the body and pointer, a located span lies within the body and holds one JSON value.
func FuzzLocate(f *testing.F) {
	for _, c := range locatedAt {
		f.Add([]byte(pointed), c.pointer, "", "")
	}
	for _, p := range unlocated {
		f.Add([]byte(pointed), p, "", "")
	}
	f.Add([]byte(report), "/MetricValues/0", "/p#/a", "")
	f.Add([]byte(report), "/Id", "/p#/b", "V")
	f.Add([]byte(`{"A":`+strings.Repeat("[", 80)+strings.Repeat("]", 80)+`}`), "/A/0/0/0", "", "")
	f.Fuzz(func(t *testing.T, body []byte, pointer, property, id string) {
		check := func(what string, s redfish.Span, err error) {
			if err != nil {
				return
			}
			if s.Start < 0 || s.End > len(body) || s.Start >= s.End {
				t.Fatalf("%s: span %+v outside a body of %d bytes", what, s, len(body))
			}
			if !jsontext.Value(body[s.Start:s.End]).IsValid() {
				t.Fatalf("%s: the span holds no one JSON value", what)
			}
		}
		s, err := rfbody.Locate(body, pointer)
		check("Locate", s, err)
		s, err = metricValue(body, property, id)
		check("MetricValue", s, err)
	})
}
