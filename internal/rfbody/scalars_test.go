// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// scalarBodies are bodies and the scalars VisitScalars reads in them, as pointer, kind and literal.
var scalarBodies = []struct {
	body string
	want []string
}{
	{`7`, []string{"|0|7"}},
	{`{}`, nil},
	{` {"a" : -1.50 ,"b":{"c":[true,{"d":null}, "x\"y"]},"e":false } `,
		[]string{"/a|0|-1.50", "/b/c/0|t|true", "/b/c/1/d|n|null", `/b/c/2|"|"x\"y"`, "/e|f|false"}},
	{`{"a/b":1,"m~n":[2,3e5],"A":"41.625000"}`, []string{"/a~1b|0|1", "/m~0n/0|0|2", "/m~0n/1|0|3e5",
		`/A|"|"41.625000"`}},
	{`[[],{},[[1]],{"x":[{"y":2},3]}]`, []string{"/2/0/0|0|1", "/3/x/0/y|0|2", "/3/x/1|0|3"}},
}

// unreadScalars are bodies VisitScalars refuses as no JSON value: none, more than one, cut short, a name given twice
// at any depth, bytes that are not UTF-8, or past the nesting bound.
var unreadScalars = []string{
	``, `{} {}`, `1 2`, `{"a":1}x`, `{"a":`, `{"a"}`, `{"a":1,"a":2}`, `{"x":[{"a":1,"a":2}]}`, "{\"a\":\"\xff\"}",
	strings.Repeat("[", 65) + strings.Repeat("]", 65), `{"a":` + strings.Repeat("[", 100000),
}

// visitor is VisitScalars or VisitStrict.
type visitor func(body []byte, most int, visit func(p []byte, kind byte, at redfish.Span) error) error

func scalarsOf(body string, most int) ([]string, error) {
	return visitedBy(rfbody.VisitScalars, body, most)
}

func visitedBy(v visitor, body string, most int) ([]string, error) {
	var out []string
	err := v([]byte(body), most, func(p []byte, kind byte, at redfish.Span) error {
		out = append(out, string(p)+"|"+string(kind)+"|"+body[at.Start:at.End])
		return nil
	})
	return out, err
}

func TestVisitScalars(t *testing.T) {
	t.Run("every scalar by its pointer, kind and literal as written", func(t *testing.T) {
		for _, c := range scalarBodies {
			if got, err := scalarsOf(c.body, 64); err != nil || !slices.Equal(got, c.want) {
				t.Errorf("VisitScalars(%s) = %q, %v; want %q", c.body, got, err, c.want)
			}
		}
	})
	t.Run("a body of names given once is read, or refused, alike where that is known", func(t *testing.T) {
		for _, c := range scalarBodies {
			if got, err := visitedBy(rfbody.VisitStrict, c.body, 64); err != nil || !slices.Equal(got, c.want) {
				t.Errorf("VisitStrict(%s) = %q, %v; want %q", c.body, got, err, c.want)
			}
		}
		for _, b := range unreadScalars {
			if strings.Count(b, `"a":`) == 2 {
				continue // a name given twice, which its caller says there is none of
			}
			if got, err := visitedBy(rfbody.VisitStrict, b, 64); !errors.Is(err, redfish.ErrShape) {
				t.Errorf("VisitStrict(%.40q) = %v, %v; want ErrShape", b, got, err)
			}
		}
	})
	t.Run("a body nested to the bound is read", func(t *testing.T) {
		body := strings.Repeat("[", 64) + "1" + strings.Repeat("]", 64)
		if got, err := scalarsOf(body, 1); err != nil || len(got) != 1 {
			t.Errorf("64 levels deep: %v, %v; want the one scalar", got, err)
		}
	})
	t.Run("a body that is not one JSON value within the bounds is refused", func(t *testing.T) {
		for _, b := range unreadScalars {
			if got, err := scalarsOf(b, 64); !errors.Is(err, redfish.ErrShape) {
				t.Errorf("VisitScalars(%.40q) = %v, %v; want ErrShape", b, got, err)
			}
		}
	})
	t.Run("a body holding more scalars than the bound is refused, one holding as many is read", func(t *testing.T) {
		if _, err := scalarsOf(`[1,2,3]`, 2); !errors.Is(err, rfbody.ErrTooMany) {
			t.Errorf("three scalars under a bound of two: %v; want ErrTooMany", err)
		}
		if got, err := scalarsOf(`[1,2,3]`, 3); err != nil || len(got) != 3 {
			t.Errorf("three scalars under a bound of three: %v, %v; want all three", got, err)
		}
	})
	t.Run("a pointer past its bound is refused, one at it is read", func(t *testing.T) {
		at := `{"` + strings.Repeat("n", rfbody.MaxPointer-1) + `":1}`
		past := `{"` + strings.Repeat("n", rfbody.MaxPointer) + `":1}`
		deep := strings.Repeat(`{"`+strings.Repeat("n", 30)+`":`, 40) + "1" + strings.Repeat("}", 40)
		if got, err := scalarsOf(at, 4); err != nil || len(got) != 1 {
			t.Errorf("a pointer of %d bytes: %v, %v; want it read", rfbody.MaxPointer, len(got), err)
		}
		for name, b := range map[string]string{"one long name": past, "many names": deep} {
			if _, err := scalarsOf(b, 4); !errors.Is(err, rfbody.ErrTooMany) {
				t.Errorf("%s: %v, want ErrTooMany", name, err)
			}
		}
	})
	t.Run("an error visit gives ends the walk and is returned", func(t *testing.T) {
		stop := errors.New("stop")
		n := 0
		err := rfbody.VisitScalars([]byte(`[1,2,3]`), 8, func([]byte, byte, redfish.Span) error { n++; return stop })
		if !errors.Is(err, stop) || n != 1 {
			t.Errorf("visited %d, then %v; want one visit and its error", n, err)
		}
	})
}

// referencePointers are the pointers jsontext names for body's scalars, or nil where it reads no one value.
func referencePointers(body []byte) []string {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	var out []string
	for {
		switch dec.PeekKind() {
		case 0:
			return out
		case '{', '[', '}', ']':
			if _, err := dec.ReadToken(); err != nil {
				return nil
			}
			continue
		}
		if d := dec.StackDepth(); d > 0 {
			if kind, n := dec.StackIndex(d); kind == '{' && n%2 == 0 {
				if _, err := dec.ReadToken(); err != nil {
					return nil
				}
				continue
			}
		}
		if _, err := dec.ReadValue(); err != nil {
			return nil
		}
		out = append(out, string(dec.StackPointer()))
	}
}

func FuzzVisitScalars(f *testing.F) {
	for _, c := range scalarBodies {
		f.Add([]byte(c.body))
	}
	for _, b := range unreadScalars {
		f.Add([]byte(b))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		var got []string
		at := 0
		err := rfbody.VisitScalars(body, 1<<10, func(p []byte, kind byte, s redfish.Span) error {
			lit := jsontext.Value(body[s.Start:s.End])
			if s.Start < at || !lit.IsValid() || lit.Kind() != jsontext.Kind(kind) || len(p) > rfbody.MaxPointer {
				t.Fatalf("scalar %q at %+v out of order, or not the literal of its kind %c", p, s, kind)
			}
			at = s.End
			got = append(got, string(p))
			return nil
		})
		if err != nil {
			if !errors.Is(err, redfish.ErrShape) && !errors.Is(err, rfbody.ErrTooMany) {
				t.Fatalf("refused with %v; want ErrShape or ErrTooMany", err)
			}
			return
		}
		if !jsontext.Value(body).IsValid() {
			t.Fatalf("%.80q read although jsontext refuses it", body)
		}
		if want := referencePointers(body); !slices.Equal(got, want) {
			t.Fatalf("pointers %q, want jsontext's %q", got, want)
		}
		scalars, _ := scalarsOf(string(body), 1<<10)
		if strict, err := visitedBy(rfbody.VisitStrict, string(body), 1<<10); err != nil || !slices.Equal(strict, scalars) {
			t.Fatalf("VisitStrict reads %q, %v; want %q", strict, err, scalars)
		}
	})
}
