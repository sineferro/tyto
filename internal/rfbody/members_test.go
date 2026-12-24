// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

func TestIndex(t *testing.T) {
	ms, err := redfish.Members([]byte(`{"a":1,"b":2}`))
	if err != nil || rfbody.Index(ms, "b") != 1 || rfbody.Index(ms, "c") != -1 {
		t.Errorf("Index over %+v, %v", ms, err)
	}
}

func TestElements(t *testing.T) {
	t.Run("an array reads as its elements, each by where it sits", func(t *testing.T) {
		for _, c := range []struct {
			array string
			want  []string
		}{
			{`[]`, nil}, {`[ 1 , {"a":[2]} ,"x",null ]`, []string{`1`, `{"a":[2]}`, `"x"`, `null`}},
			{`[{"@odata.id":"/a"},{"@odata.id":"/b"}]`, []string{`{"@odata.id":"/a"}`, `{"@odata.id":"/b"}`}},
		} {
			spans, err := rfbody.Elements([]byte(c.array))
			var got []string
			for _, sp := range spans {
				got = append(got, c.array[sp.Start:sp.End])
			}
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("Elements(%s) = %q, %v; want %q", c.array, got, err, c.want)
			}
		}
	})
	t.Run("anything but one array of readable values is refused", func(t *testing.T) {
		for _, array := range []string{``, `{}`, `1`, `[] []`, `[1]x`, `[1,`, `[1 2]`, `[{"a":1,"a":2}]`,
			"[\"\xff\"]", strings.Repeat("[", 100000)} {
			if got, err := rfbody.Elements([]byte(array)); !errors.Is(err, redfish.ErrShape) {
				t.Errorf("Elements(%.40q) = %v, %v; want ErrShape", array, got, err)
			}
		}
	})
}

func TestReference(t *testing.T) {
	t.Run("a reference names a clean absolute path", func(t *testing.T) {
		for _, c := range [][2]string{
			{`{"@odata.id":"/redfish/v1/Systems/1"}`, "/redfish/v1/Systems/1"}, {` { "@odata.id" : "/a/" } `, "/a/"},
			{`{"@odata.id":"\/a\/b"}`, "/a/b"}, {`{"\u0040odata.id":"/a"}`, "/a"},
		} {
			v, want := c[0], c[1]
			if got, ok := rfbody.Reference([]byte(v)); !ok || got != want {
				t.Errorf("Reference(%s) = %q, %v; want %q", v, got, ok, want)
			}
		}
	})
	t.Run("anything else is none", func(t *testing.T) {
		for _, v := range []string{`{}`, `{"@odata.id":"/a","Name":"x"}`, `{"Name":"x"}`, `{"@odata.id":7}`,
			`{"@odata.id":"a/b"}`, `{"@odata.id":"/a?x=1"}`, `{"@odata.id":"/a#/b"}`, `{"@odata.id":"/a/../b"}`,
			`{"@odata.id":"/a/./b"}`, `{"@odata.id":"/a//b"}`, `{"@odata.id":"https://bmc/a"}`, `["/a"]`, `"/a"`,
			`{"@odata.id":"/a","@odata.id":"/a"}`, `{"@odata.id":"/a"} {}`} {
			if got, ok := rfbody.Reference([]byte(v)); ok {
				t.Errorf("Reference(%s) = %q, want none", v, got)
			}
		}
	})
}

// reproductions are a body built and a body captured, and whether the capture is the build.
var reproductions = []struct {
	built, later string
	same         bool
}{
	{`{"a":1}`, `{"a":1}`, true},
	{`{"RXBytes":10,"TXBytes":20}`, `{"RXBytes":10,"TXBytes":20}`, true},
	{`{"RXBytes":10,"TXBytes":20}`, `{"RXBytes":11,"TXBytes":200}`, true},
	{`{"M":[{"RXBytes":9},{"RXBytes":0}]}`, `{"M":[{"RXBytes":10},{"RXBytes":7}]}`, true},
	{`{"RXBytes":10}`, `{"RXBytes":9}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":010}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10.5}`, false},
	{`{"RXBytes":10.0}`, `{"RXBytes":11.0}`, false},
	{`{"Reading":10}`, `{"Reading":11}`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10 }`, false},
	{`{"RXBytes":10}`, `{"RXBytes":10}x`, false},
	{`{"RXBytes":10,"a":1}`, `{"RXBytes":11,"a":2}`, false},
	{`{"a":"RXBytes"}`, `{"a":"RXBytes"}`, true},
}

func TestReproduces(t *testing.T) {
	for _, c := range reproductions {
		if got := rfbody.Reproduces([]byte(c.built), []byte(c.later)); got != c.same {
			t.Errorf("Reproduces(%s, %s) = %v, want %v", c.built, c.later, got, c.same)
		}
	}
}

func FuzzElements(f *testing.F) {
	f.Add([]byte(`[ 1 , {"a":[2]} ,"x",null ]`))
	f.Add([]byte(`[{"a":1,"a":2}]`))
	f.Add([]byte(`[1 2]`))
	f.Fuzz(func(t *testing.T, array []byte) {
		spans, err := rfbody.Elements(array)
		if err != nil {
			if !errors.Is(err, redfish.ErrShape) {
				t.Fatalf("refused with %v, want ErrShape", err)
			}
			return
		}
		at := 0
		for _, sp := range spans {
			if sp.Start < at || sp.End > len(array) || !jsontext.Value(array[sp.Start:sp.End]).IsValid() {
				t.Fatalf("element at %+v of %.80q", sp, array)
			}
			at = sp.End
		}
	})
}

func FuzzReference(f *testing.F) {
	f.Add([]byte(`{"@odata.id":"/redfish/v1/Systems/1"}`))
	f.Add([]byte(`{"@odata.id":"/a/../b"}`))
	f.Add([]byte(`{"@odata.id":"/a","@odata.id":"/a"}`))
	f.Fuzz(func(t *testing.T, v []byte) {
		p, ok := rfbody.Reference(v)
		if !ok {
			return
		}
		ms, err := redfish.Members(v)
		if err != nil || len(ms) != 1 || ms[0].Name != "@odata.id" || !strings.HasPrefix(p, "/") ||
			strings.ContainsAny(p, "?#") || strings.Contains(p, "//") ||
			slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return s == "." || s == ".." }) {
			t.Fatalf("%.80q names %q as a reference", v, p)
		}
	})
}

func FuzzReproduces(f *testing.F) {
	for _, c := range reproductions {
		f.Add([]byte(c.built), []byte(c.later))
	}
	f.Fuzz(func(t *testing.T, built, later []byte) {
		if jsontext.Value(built).IsValid() && !rfbody.Reproduces(built, built) {
			t.Fatalf("%.80q does not reproduce itself", built)
		}
		if rfbody.Reproduces(built, later) && len(later) < len(built) {
			t.Fatalf("%.80q reproduced by the shorter %.80q", built, later)
		}
	})
}
