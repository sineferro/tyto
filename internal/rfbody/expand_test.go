// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rfbody"
)

// tree is a lookup of bodies by path that counts what it is asked, and how many JSON objects it gave.
type tree struct {
	bodies map[string]string
	asked  int
	found  int
}

func (tr *tree) get(path string) ([]byte, bool) {
	tr.asked++
	b, ok := tr.bodies[path]
	if v := jsontext.Value(b); ok && v.IsValid() && v.Kind() == '{' {
		tr.found++
	}
	return []byte(b), ok
}

var wide = rfbody.Bounds{Bodies: 1 << 20, Bytes: 64 << 20}

func dot(levels int) rfbody.Expand { return rfbody.Expand{Kind: '.', Levels: levels} }

// inline is InlineAt for a lookup that bounds nothing below a body, its output whole.
func inline(body []byte, e rfbody.Expand, get func(string) ([]byte, bool), b rfbody.Bounds) ([]byte, error) {
	parts, err := rfbody.InlineAt(body, e, func(path string, _ int) ([]byte, int, bool) {
		b, ok := get(path)
		return b, e.Levels, ok
	}, b)
	return slices.Concat(parts...), err
}

// expandTree is a small tree: a collection, two members, each linking a metrics body, the first under Links too.
var expandTree = map[string]string{
	"/c": `{"@odata.id":"/c","Members@odata.count":2,"Members":[ {"@odata.id":"/c/1"}, {"@odata.id":"/c/2"} ]}`,
	"/c/1": `{"@odata.id":"/c/1","Id":"1","Metrics":{"@odata.id":"/c/1/m"},"Links":{"Peer":{"@odata.id":"/c/2"}},` +
		`"Big":9007199254740993}`,
	"/c/2":   `{"Id":"2","@odata.id":"/c/2","Metrics":{"@odata.id":"/c/2/m"}}`,
	"/c/1/m": `{"@odata.id":"/c/1/m","RXBytes":18446744073709551615}`,
	"/c/2/m": `{"@odata.id":"/c/2/m","Reading":1.50}`,
}

var expandCases = []struct {
	name string
	body string
	e    rfbody.Expand
	want string
}{
	{"level 0 changes nothing", "/c", dot(0), expandTree["/c"]},
	{"level 1 inlines the members as they are, whitespace and all", "/c", dot(1),
		`{"@odata.id":"/c","Members@odata.count":2,"Members":[ ` + expandTree["/c/1"] + `, ` + expandTree["/c/2"] + ` ]}`},
	{"level 2 inlines their links outside Links", "/c", dot(2),
		`{"@odata.id":"/c","Members@odata.count":2,"Members":[ {"@odata.id":"/c/1","Id":"1","Metrics":` +
			expandTree["/c/1/m"] + `,"Links":{"Peer":{"@odata.id":"/c/2"}},"Big":9007199254740993}, ` +
			`{"Id":"2","@odata.id":"/c/2","Metrics":` + expandTree["/c/2/m"] + `} ]}`},
	{"~ inlines only what Links holds", "/c/1", rfbody.Expand{Kind: '~', Levels: 1},
		`{"@odata.id":"/c/1","Id":"1","Metrics":{"@odata.id":"/c/1/m"},"Links":{"Peer":` + expandTree["/c/2"] + `},` +
			`"Big":9007199254740993}`},
	{"* inlines both", "/c/1", rfbody.Expand{Kind: '*', Levels: 1},
		`{"@odata.id":"/c/1","Id":"1","Metrics":` + expandTree["/c/1/m"] + `,"Links":{"Peer":` + expandTree["/c/2"] +
			`},"Big":9007199254740993}`},
}

func TestInline(t *testing.T) {
	t.Run("references are replaced by their bodies' bytes, levels deep", func(t *testing.T) {
		for _, c := range expandCases {
			tr := &tree{bodies: expandTree}
			got, err := inline([]byte(expandTree[c.body]), c.e, tr.get, wide)
			if err != nil || string(got) != c.want {
				t.Errorf("%s: %s, %v;\nwant %s", c.name, got, err, c.want)
			}
		}
	})
	t.Run("what is no reference, or has no body, stays", func(t *testing.T) {
		body := `{"A":{"@odata.id":"/gone"},"B":{"@odata.id":"/c/1#/x"},"C":{"@odata.id":"/c/1","Name":"x"},` +
			`"D":[{"@odata.id":"/c/2/m"}],"E":{"@odata.id":"/html"},"F":{"@odata.id":7}}`
		tr := &tree{bodies: map[string]string{"/c/1": expandTree["/c/1"], "/c/2/m": expandTree["/c/2/m"],
			"/html": "<html></html>", "/c/1#/x": expandTree["/c/2/m"]}}
		got, err := inline([]byte(body), dot(1), tr.get, wide)
		want := strings.Replace(body, `[{"@odata.id":"/c/2/m"}]`, "["+expandTree["/c/2/m"]+"]", 1)
		if err != nil || string(got) != want {
			t.Errorf("got %s, %v;\nwant %s", got, err, want)
		}
	})
	t.Run("only a clean path to a JSON object is inlined, and only a clean path is looked up", func(t *testing.T) {
		m := expandTree["/c/2/m"]
		tr := &tree{bodies: map[string]string{"/c/2/m": m, "/arr": "[1]", "/str": `"s"`}}
		for _, c := range []struct {
			ref     string
			inlined bool
		}{
			{`{ "@odata.id" : "/c/2/m" }`, true}, {`{"\u0040odata.id":"/c/2/m"}`, true},
			{`{"@odata.id":"/c/2/m?x=1"}`, false}, {`{"@odata.id":"https://bmc/c/2/m"}`, false},
			{`{"@odata.id":"/c/../c/2/m"}`, false}, {`{"@odata.id":"/c/./2/m"}`, false},
			{`{"@odata.id":"/c//2/m"}`, false}, {`{"@odata.id":"c/2/m"}`, false},
			{`{"@odata.id":"/arr"}`, false}, {`{"@odata.id":"/str"}`, false},
		} {
			tr.asked = 0
			body := `{"M":` + c.ref + `}`
			got, err := inline([]byte(body), dot(1), tr.get, wide)
			want := body
			if c.inlined {
				want = `{"M":` + m + `}`
			}
			if err != nil || string(got) != want {
				t.Errorf("%s: %s, %v; want %s", c.ref, got, err, want)
			}
			var ref struct {
				ID string `json:"@odata.id"`
			}
			if err := json.Unmarshal([]byte(c.ref), &ref); err != nil {
				t.Fatal(err)
			}
			clean := strings.HasPrefix(ref.ID, "/") && !strings.ContainsAny(ref.ID, "?#:") &&
				!strings.Contains(ref.ID, "//") && !slices.Contains(strings.Split(ref.ID, "/"), ".") &&
				!slices.Contains(strings.Split(ref.ID, "/"), "..")
			if want := map[bool]int{true: 1, false: 0}[clean]; tr.asked != want {
				t.Errorf("%s: %d lookups, want %d", c.ref, tr.asked, want)
			}
		}
	})
	t.Run("a reference's escapes are read before the lookup", func(t *testing.T) {
		tr := &tree{bodies: expandTree}
		got, err := inline([]byte(`{"M":{"@odata.id":"\/c\/2\/m"}}`), dot(1), tr.get, wide)
		if want := `{"M":` + expandTree["/c/2/m"] + `}`; err != nil || string(got) != want {
			t.Errorf("got %s, %v; want %s", got, err, want)
		}
	})
	t.Run("a cycle ends at its level", func(t *testing.T) {
		tr := &tree{bodies: map[string]string{"/a": `{"Self":{"@odata.id":"/a"}}`}}
		got, err := inline([]byte(`{"Self":{"@odata.id":"/a"}}`), dot(3), tr.get, wide)
		if want := `{"Self":{"Self":{"Self":{"Self":{"@odata.id":"/a"}}}}}`; err != nil || string(got) != want {
			t.Errorf("got %s, %v; want %s", got, err, want)
		}
	})
	t.Run("a body that is not JSON is refused; one nested past the bound is too", func(t *testing.T) {
		tr := &tree{bodies: expandTree}
		for _, body := range []string{"<html>", `{"a":1} trailing`, `{"a":`, strings.Repeat("[", 100000) +
			strings.Repeat("]", 100000), `{"a":{"@odata.id":"/c/2/m","@odata.id":"/c/1"}}`, "{\"a\":\"\xff\"}"} {
			if _, err := inline([]byte(body), dot(1), tr.get, wide); !errors.Is(err, rfbody.ErrBody) {
				t.Errorf("Inline(%.40q) = %v, want ErrBody", body, err)
			}
		}
		for _, kind := range []byte{0, 'x', '$'} {
			e := rfbody.Expand{Kind: kind, Levels: 1}
			if _, err := inline([]byte(expandTree["/c"]), e, tr.get, wide); !errors.Is(err, rfbody.ErrExpand) {
				t.Errorf("Inline with kind %q = %v, want ErrExpand", kind, err)
			}
		}
		// The positive half: the same nesting under the bound is served.
		nested := strings.Repeat("[", 32) + `{"@odata.id":"/c/2/m"}` + strings.Repeat("]", 32)
		got, err := inline([]byte(nested), dot(1), tr.get, wide)
		if want := strings.Replace(nested, `{"@odata.id":"/c/2/m"}`, expandTree["/c/2/m"], 1); err != nil || string(got) != want {
			t.Errorf("nested 32 deep: %.100s, %v", got, err)
		}
	})
}

func TestInlineAt(t *testing.T) {
	// /x links /c, whose members link their metrics: three levels below /x.
	bodies := map[string]string{"/x": `{"C":{"@odata.id":"/c"}}`}
	for k, v := range expandTree {
		bodies[k] = v
	}
	full := func(levels int) string {
		got, err := inline([]byte(bodies["/x"]), dot(levels), (&tree{bodies: bodies}).get, wide)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	// capped looks up as tree does, but lets nothing below /c/1 be expanded past below levels.
	capped := func(below int) func(string, int) ([]byte, int, bool) {
		tr := &tree{bodies: bodies}
		return func(path string, level int) ([]byte, int, bool) {
			b, ok := tr.get(path)
			if path == "/c/1" {
				return b, below, ok
			}
			return b, 1 << 10, ok
		}
	}
	t.Run("a lookup bounds how deep its body is expanded in turn", func(t *testing.T) {
		unexpanded := strings.Replace(full(3), `"Metrics":`+expandTree["/c/1/m"], `"Metrics":{"@odata.id":"/c/1/m"}`, 1)
		if unexpanded == full(3) {
			t.Fatal("the full expansion does not inline /c/1's metrics")
		}
		for _, c := range []struct {
			below int
			want  string
		}{{0, unexpanded}, {1, full(3)}, {2, full(3)}} {
			parts, err := rfbody.InlineAt([]byte(bodies["/x"]), dot(3), capped(c.below), wide)
			if got := string(bytes.Join(parts, nil)); err != nil || got != c.want {
				t.Errorf("/c/1 expanded at most %d below: %s, %v;\nwant %s", c.below, got, err, c.want)
			}
		}
	})
	t.Run("a bound on a body holds for all below it", func(t *testing.T) {
		tr := &tree{bodies: bodies}
		parts, err := rfbody.InlineAt([]byte(bodies["/x"]), dot(3), func(path string, _ int) ([]byte, int, bool) {
			b, ok := tr.get(path)
			if path == "/c" {
				return b, 1, ok
			}
			return b, 1 << 10, ok
		}, wide)
		if got := string(bytes.Join(parts, nil)); err != nil || got != full(2) {
			t.Errorf("/c expanded at most one below: %s, %v;\nwant %s", got, err, full(2))
		}
	})
	t.Run("a lookup cannot expand past the levels asked", func(t *testing.T) {
		parts, err := rfbody.InlineAt([]byte(bodies["/x"]), dot(2), capped(5), wide)
		if got := string(bytes.Join(parts, nil)); err != nil || got != full(2) {
			t.Errorf("two levels with a lookup allowing five: %s, %v;\nwant %s", got, err, full(2))
		}
	})
	t.Run("each lookup is told the level of its reference", func(t *testing.T) {
		levels := map[string]int{}
		tr := &tree{bodies: bodies}
		_, err := rfbody.InlineAt([]byte(bodies["/x"]), dot(3), func(path string, level int) ([]byte, int, bool) {
			levels[path] = level
			b, ok := tr.get(path)
			return b, 1 << 10, ok
		}, wide)
		want := map[string]int{"/c": 1, "/c/1": 2, "/c/2": 2, "/c/1/m": 3, "/c/2/m": 3}
		if err != nil || !maps.Equal(levels, want) {
			t.Errorf("levels %v, %v; want %v", levels, err, want)
		}
	})
}

// fan is a tree whose root links itself width times.
func fan(width int) *tree {
	refs := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"/f"},`, width), ",")
	return &tree{bodies: map[string]string{"/f": `{"Fan":[` + refs + `],"Pad":"` + strings.Repeat("x", 512) + `"}`}}
}

// spent is what f allocated, in bytes.
func spent(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestInlineBounds(t *testing.T) {
	t.Run("the bounds are exact", func(t *testing.T) {
		body := []byte(expandTree["/c"])
		full, err := inline(body, dot(2), (&tree{bodies: expandTree}).get, wide)
		if err != nil {
			t.Fatalf("the tree within wide bounds: %v", err)
		}
		for _, c := range []struct {
			b      rfbody.Bounds
			served bool
		}{
			{rfbody.Bounds{Bodies: 4, Bytes: len(full)}, true},
			{rfbody.Bounds{Bodies: 3, Bytes: len(full)}, false},
			{rfbody.Bounds{Bodies: 4, Bytes: len(full) - 1}, false},
		} {
			got, err := inline(body, dot(2), (&tree{bodies: expandTree}).get, c.b)
			if c.served && (err != nil || !bytes.Equal(got, full)) || !c.served && !errors.Is(err, rfbody.ErrBounds) {
				t.Errorf("bounds %+v: %d bytes, %v; want served %v", c.b, len(got), err, c.served)
			}
		}
	})
	t.Run("a wide expansion served allocates in proportion to its output", func(t *testing.T) {
		tr := fan(64)
		var got []byte
		var err error
		used := spent(func() { got, err = inline([]byte(tr.bodies["/f"]), dot(2), tr.get, wide) })
		if err != nil || used > 8*uint64(len(got))+(256<<10) {
			t.Errorf("%d bytes out allocated %d, %v", len(got), used, err)
		}
	})
	t.Run("a fan-out past the bodies bound is refused, having asked little", func(t *testing.T) {
		tr := fan(20)
		b := rfbody.Bounds{Bodies: 1000, Bytes: 64 << 20}
		var err error
		used := spent(func() { _, err = inline([]byte(tr.bodies["/f"]), dot(6), tr.get, b) })
		if !errors.Is(err, rfbody.ErrBounds) || tr.asked > b.Bodies+1 {
			t.Errorf("20^6 bodies: %v after %d lookups, want ErrBounds within %d", err, tr.asked, b.Bodies+1)
		}
		if used > 16<<20 {
			t.Errorf("the refused fan-out allocated %d bytes", used)
		}
	})
	t.Run("an output past the bytes bound is refused, having allocated little", func(t *testing.T) {
		big := `{"Pad":"` + strings.Repeat("y", 256<<10) + `"}`
		refs := strings.TrimSuffix(strings.Repeat(`{"@odata.id":"/big"},`, 256), ",")
		tr := &tree{bodies: map[string]string{"/big": big}}
		b := rfbody.Bounds{Bodies: 1 << 20, Bytes: 1 << 20}
		var err error
		used := spent(func() { _, err = inline([]byte(`{"M":[`+refs+`]}`), dot(1), tr.get, b) })
		if !errors.Is(err, rfbody.ErrBounds) {
			t.Errorf("64 MiB from 256 lookups: %v, want ErrBounds", err)
		}
		if used > 16*uint64(b.Bytes) {
			t.Errorf("the refused output allocated %d bytes against a bound of %d", used, b.Bytes)
		}
	})
}

// depth is how many objects and arrays body nests, read as tokens.
func depth(body []byte) int {
	dec := json.NewDecoder(bytes.NewReader(body))
	most, now := 0, 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return most
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			now++
			most = max(most, now)
		case json.Delim('}'), json.Delim(']'):
			now--
		}
	}
}

// inlineErrors are the refusals InlineAt gives.
var inlineErrors = []error{rfbody.ErrBody, rfbody.ErrBounds, rfbody.ErrExpand}

func FuzzInline(f *testing.F) {
	for _, c := range expandCases {
		f.Add([]byte(expandTree[c.body]), c.e.Kind, uint8(c.e.Levels), []byte(expandTree["/c/1"]))
		f.Add([]byte(expandTree[c.body]), c.e.Kind, uint8(0), []byte(expandTree["/c/1"]))
	}
	f.Add([]byte(fan(3).bodies["/f"]), byte('.'), uint8(4), []byte(`{"@odata.id":"/f"}`))
	f.Add([]byte(`{"a":[{"@odata.id":"/c/1"},{"@odata.id":"\/c\/1"}]}`), byte('*'), uint8(2), []byte(`[`))
	f.Add([]byte(`{"a":{"@odata.id":"/c/1","@odata.id":"/c/1"}}`), byte('.'), uint8(1), []byte(`{}`))
	f.Fuzz(func(t *testing.T, body []byte, kind byte, levels uint8, member []byte) {
		bodies := map[string]string{"/c/1": string(member), "/f": string(body)}
		for k, v := range expandTree {
			if k != "/c/1" {
				bodies[k] = v
			}
		}
		tr := &tree{bodies: bodies}
		b := rfbody.Bounds{Bodies: 64, Bytes: 1 << 16}
		e := rfbody.Expand{Kind: kind, Levels: int(levels % 8)}
		got, err := inline(body, e, tr.get, b)
		valid := jsontext.Value(body).IsValid()
		kindOK := strings.IndexByte(".~*", kind) >= 0
		servable := valid && kindOK && depth(body) <= 32 && len(body) <= b.Bytes
		switch {
		case err != nil && !slices.ContainsFunc(inlineErrors, func(e error) bool { return errors.Is(err, e) }):
			t.Fatalf("a refusal outside the fixed set: %v", err)
		case servable && err != nil && !errors.Is(err, rfbody.ErrBounds):
			t.Fatalf("a servable body refused with %v", err)
		case !valid && kindOK && !errors.Is(err, rfbody.ErrBody):
			t.Fatalf("a body jsontext rejects gave %v, want ErrBody", err)
		case tr.asked > b.Bodies+1:
			t.Fatalf("%d lookups against a bound of %d", tr.asked, b.Bodies)
		}
		if err != nil {
			return
		}
		if len(got) > b.Bytes || !jsontext.Value(got).IsValid() {
			t.Fatalf("%d bytes out, valid %v, against a bound of %d", len(got), jsontext.Value(got).IsValid(), b.Bytes)
		}
		if (e.Levels == 0 || tr.found == 0) && !bytes.Equal(got, body) {
			t.Fatalf("with nothing to inline %.80q became %.80q", body, got)
		}
		again, err := inline(body, e, (&tree{bodies: bodies}).get, b)
		if err != nil || !bytes.Equal(again, got) {
			t.Fatalf("a second expansion differs: %v", err)
		}
	})
}
