// SPDX-License-Identifier: BSD-3-Clause

package redfish_test

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
)

// readObjects are objects and the names of their members, in order.
var readObjects = []struct {
	body  string
	names []string
}{
	{`{}`, nil},
	{`{"a":1}`, []string{"a"}},
	{` { "a" : 1 , "b":{"c":[1,{"d":2}]},"e":null } `, []string{"a", "b", "e"}},
	{`{"\u0041":"x","B\"":[]}`, []string{"A", `B"`}},
	{`{"Members":[{"@odata.id":"/a"},{"@odata.id":"/b"}],"Members@odata.count":2}`,
		[]string{"Members", "Members@odata.count"}},
}

// unreadObjects are bodies Members refuses: no object, more than one value, cut short, a name given twice at any
// depth, or past the nesting bound.
var unreadObjects = []string{
	``, `[]`, `"a"`, `1`, `{} {}`, `{"a":1}x`, `{"a":`, `{"a"}`, `{"a":1,"a":2}`, `{"a":1,"\u0061":2}`,
	`{"x":{"a":1,"a":2}}`, `{"x":[{"a":1,"a":2}]}`, "{\"a\":\"\xff\"}", `{"a":` + strings.Repeat("[", 100000),
}

func TestMembers(t *testing.T) {
	t.Run("an object reads as its members, each by where its key and value sit", func(t *testing.T) {
		for _, c := range readObjects {
			body := []byte(c.body)
			got, err := redfish.Members(body)
			if err != nil {
				t.Errorf("Members(%s): %v", c.body, err)
				continue
			}
			var names []string
			for _, m := range got {
				names = append(names, m.Name)
				var key string
				if err := jsonUnquote(body[m.Key.Start:m.Key.End], &key); err != nil || key != m.Name {
					t.Errorf("Members(%s): the key span of %q holds %q", c.body, m.Name, body[m.Key.Start:m.Key.End])
				}
				if v := jsontext.Value(body[m.Value.Start:m.Value.End]); !v.IsValid() {
					t.Errorf("Members(%s): the value span of %q holds %q", c.body, m.Name, v)
				}
			}
			if !slices.Equal(names, c.names) {
				t.Errorf("Members(%s) names %q, want %q", c.body, names, c.names)
			}
		}
	})
	t.Run("anything but one object with each name once is refused", func(t *testing.T) {
		for _, body := range unreadObjects {
			if got, err := redfish.Members([]byte(body)); !errors.Is(err, redfish.ErrShape) {
				t.Errorf("Members(%.40q) = %v, %v; want ErrShape", body, got, err)
			}
		}
	})
	t.Run("Index finds the first member of a name, or none", func(t *testing.T) {
		ms, err := redfish.Members([]byte(`{"a":1,"b":2}`))
		if err != nil || redfish.Index(ms, "b") != 1 || redfish.Index(ms, "c") != -1 {
			t.Errorf("Index over %+v, %v", ms, err)
		}
	})
}

func jsonUnquote(b []byte, out *string) error {
	tok, err := jsontext.NewDecoder(bytes.NewReader(b)).ReadToken()
	if err != nil {
		return err
	}
	*out = tok.String()
	return nil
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
			spans, err := redfish.Elements([]byte(c.array))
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
			if got, err := redfish.Elements([]byte(array)); !errors.Is(err, redfish.ErrShape) {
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
			if got, ok := redfish.Reference([]byte(v)); !ok || got != want {
				t.Errorf("Reference(%s) = %q, %v; want %q", v, got, ok, want)
			}
		}
	})
	t.Run("anything else is none", func(t *testing.T) {
		for _, v := range []string{`{}`, `{"@odata.id":"/a","Name":"x"}`, `{"Name":"x"}`, `{"@odata.id":7}`,
			`{"@odata.id":"a/b"}`, `{"@odata.id":"/a?x=1"}`, `{"@odata.id":"/a#/b"}`, `{"@odata.id":"/a/../b"}`,
			`{"@odata.id":"/a/./b"}`, `{"@odata.id":"/a//b"}`, `{"@odata.id":"https://bmc/a"}`, `["/a"]`, `"/a"`,
			`{"@odata.id":"/a","@odata.id":"/a"}`, `{"@odata.id":"/a"} {}`} {
			if got, ok := redfish.Reference([]byte(v)); ok {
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
		if got := redfish.Reproduces([]byte(c.built), []byte(c.later)); got != c.same {
			t.Errorf("Reproduces(%s, %s) = %v, want %v", c.built, c.later, got, c.same)
		}
	}
}

func FuzzMembers(f *testing.F) {
	for _, c := range readObjects {
		f.Add([]byte(c.body))
	}
	for _, b := range unreadObjects {
		f.Add([]byte(b))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		ms, err := redfish.Members(body)
		if err != nil {
			if !errors.Is(err, redfish.ErrShape) {
				t.Fatalf("refused with %v, want ErrShape", err)
			}
			return
		}
		if !jsontext.Value(body).IsValid() {
			t.Fatalf("%.80q read although jsontext refuses it", body)
		}
		seen := map[string]bool{}
		at := 0
		for _, m := range ms {
			if seen[m.Name] || m.Key.Start < at || m.Key.End > m.Value.Start || m.Value.End > len(body) {
				t.Fatalf("member %q at %+v out of order or repeated", m.Name, m)
			}
			seen[m.Name] = true
			at = m.Value.End
			var key string
			if err := jsonUnquote(body[m.Key.Start:m.Key.End], &key); err != nil || key != m.Name {
				t.Fatalf("the key span of %q holds %q", m.Name, body[m.Key.Start:m.Key.End])
			}
		}
	})
}

func FuzzElements(f *testing.F) {
	f.Add([]byte(`[ 1 , {"a":[2]} ,"x",null ]`))
	f.Add([]byte(`[{"a":1,"a":2}]`))
	f.Add([]byte(`[1 2]`))
	f.Fuzz(func(t *testing.T, array []byte) {
		spans, err := redfish.Elements(array)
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
		p, ok := redfish.Reference(v)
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
		if jsontext.Value(built).IsValid() && !redfish.Reproduces(built, built) {
			t.Fatalf("%.80q does not reproduce itself", built)
		}
		if redfish.Reproduces(built, later) && len(later) < len(built) {
			t.Fatalf("%.80q reproduced by the shorter %.80q", built, later)
		}
	})
}
