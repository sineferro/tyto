// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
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
			s, err := redfish.Locate([]byte(pointed), c.pointer)
			if err != nil || pointed[s.Start:s.End] != c.want {
				t.Errorf("Locate(%q) = %+v %v, want %q", c.pointer, s, err, c.want)
			}
		}
	})
	t.Run("a pointer that names nothing the body holds, or is malformed, is refused", func(t *testing.T) {
		for _, p := range unlocated {
			if s, err := redfish.Locate([]byte(pointed), p); !errors.Is(err, redfish.ErrPointer) {
				t.Errorf("Locate(%q) = %+v %v, want ErrPointer", p, s, err)
			}
		}
	})
	t.Run("a body that is not one well-formed object is refused", func(t *testing.T) {
		for _, body := range []string{`[{"A":1}]`, `{"A":1,"A":2}`, `{"B":{"A":1,"A":2},"A":1}`, `{"A":`, `{"A":1} x`, `"A"`,
			``} {
			if s, err := redfish.Locate([]byte(body), "/A"); err == nil {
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

func TestMetricValue(t *testing.T) {
	t.Run("an entry is named by its property, and by its id where two share the property", func(t *testing.T) {
		for _, c := range []struct{ property, id, want string }{
			{"/p#/a", "", `"1"`}, {"/p#/a", "T", `"1"`}, {"/p#/b", "U", `"2"`}, {"/p#/b", "V", `"3"`},
		} {
			s, err := redfish.MetricValue([]byte(report), c.property, c.id)
			if err != nil || report[s.Start:s.End] != c.want {
				t.Errorf("MetricValue(%q, %q) = %+v %v, want %q", c.property, c.id, s, err, c.want)
			}
		}
	})
	t.Run("a tie left open, an id that is not the entry's, or an entry not there is refused", func(t *testing.T) {
		for _, c := range []struct{ property, id string }{
			{"/p#/b", ""}, {"/p#/a", "U"}, {"/p#/c", ""}, {"", "W"}, {"", ""}, {"/p#/e", ""}, {"7", ""}, {"/p#/b", "W"},
		} {
			if s, err := redfish.MetricValue([]byte(report), c.property, c.id); !errors.Is(err, redfish.ErrPointer) {
				t.Errorf("MetricValue(%q, %q) = %+v %v, want ErrPointer", c.property, c.id, s, err)
			}
		}
	})
	t.Run("a body with no list of entries is refused", func(t *testing.T) {
		for _, body := range []string{`{"Id":"R"}`, `{"MetricValues":{"MetricProperty":"/p#/a","MetricValue":"1"}}`,
			`{"MetricValues":["/p#/a"]}`, `[{"MetricProperty":"/p#/a","MetricValue":"1"}]`, `{"MetricValues":[`} {
			if s, err := redfish.MetricValue([]byte(body), "/p#/a", ""); err == nil {
				t.Errorf("MetricValue in %q = %+v, want refused", body, s)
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
		s, err := redfish.Locate(body, pointer)
		check("Locate", s, err)
		s, err = redfish.MetricValue(body, property, id)
		check("MetricValue", s, err)
	})
}
