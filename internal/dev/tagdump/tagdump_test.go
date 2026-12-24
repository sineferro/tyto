// SPDX-License-Identifier: BSD-3-Clause

package tagdump_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/dev/tagdump"
	"github.com/sineferro/tyto/internal/yamlread"
)

type baseKeys struct {
	ID string `yaml:"id" json:"id"`
}

type leafKeys struct {
	N int `yaml:"n" json:"n"`
}

// sampleKeys holds each way a field names its key.
type sampleKeys struct {
	baseKeys `yaml:",inline" json:",inline"`
	Plain    string
	Tagged   string                `yaml:"renamed" json:"renamed"`
	Skipped  string                `yaml:"-" json:"-"`
	Opt      *leafKeys             `yaml:"opt,omitempty" json:"opt,omitempty"`
	List     []leafKeys            `yaml:"list,flow" json:"list"`
	Table    map[string][]leafKeys `yaml:"table" json:"table"`
	hidden   int
}

// embedsKeys embeds a struct without inline: yaml reads it as a key, json promotes its fields.
type embedsKeys struct {
	baseKeys
	Count int `yaml:"count" json:"count"`
}

var _ = sampleKeys{}.hidden

// keyPool is every spelling a key of the samples might take.
var keyPool = []string{"id", "ID", "plain", "Plain", "renamed", "Tagged", "tagged", "Skipped", "skipped", "-", "opt", "Opt",
	"list", "List", "table", "Table", "hidden", "baseKeys", "basekeys", "count", "Count", "extra"}

// block is the keys the dump lists under the type of that name.
func block(t *testing.T, dump []byte, name string) []string {
	t.Helper()
	var keys []string
	in := false
	for line := range strings.Lines(string(dump)) {
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "type "+name:
			in = true
		case in && strings.HasPrefix(line, "  "):
			keys = append(keys, strings.Fields(line)[0])
		case in:
			return keys
		}
	}
	if !in {
		t.Fatalf("the dump holds no block for %s:\n%s", name, dump)
	}
	return keys
}

// readerAccepts says whether the real reader of the format takes key, with a null, as a member of a new v.
func readerAccepts(t *testing.T, reader string, typ reflect.Type, key string) bool {
	t.Helper()
	v := reflect.New(typ).Interface()
	if reader == "json" {
		return json.Unmarshal([]byte(fmt.Sprintf("{%q: null}", key)), v, json.RejectUnknownMembers(true)) == nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(fmt.Sprintf("%q: null", key)), &doc); err != nil {
		t.Fatal(err)
	}
	err := yamlread.Decode(&doc, v)
	if err != nil && !errors.Is(err, yamlread.ErrUnknownField) {
		t.Fatalf("%q: %v", key, err)
	}
	return err == nil
}

func dumped(t *testing.T, s tagdump.Layout) []byte {
	t.Helper()
	out, err := tagdump.Dump(s)
	if err != nil || len(out) == 0 {
		t.Fatalf("%d bytes, %v", len(out), err)
	}
	return out
}

func rootOf(reader string, v any) tagdump.Root {
	typ := reflect.TypeOf(v)
	return tagdump.Root{File: "f." + reader, Kind: typ.Name(), Reader: reader, Type: typ}
}

func TestKeysAgreeWithTheReader(t *testing.T) {
	for _, reader := range []string{"yaml", "json"} {
		for _, v := range []any{sampleKeys{}, embedsKeys{}} {
			typ := reflect.TypeOf(v)
			t.Run(reader+" "+typ.Name(), func(t *testing.T) {
				keys := block(t, dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf(reader, v)}}), "tagdump_test."+typ.Name())
				if len(keys) == 0 {
					t.Fatal("no keys dumped")
				}
				for _, k := range keyPool {
					if got, want := slices.Contains(keys, k), readerAccepts(t, reader, typ, k); got != want {
						t.Errorf("key %q: dumped %v, but the reader accepts it: %v", k, got, want)
					}
				}
			})
		}
	}
	t.Run("the keys of the samples", func(t *testing.T) {
		got := block(t, dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", sampleKeys{})}}), "tagdump_test.sampleKeys")
		want := []string{"id", "list", "opt", "plain", "renamed", "table"}
		if !slices.Equal(got, want) {
			t.Errorf("keys %v, want %v", got, want)
		}
	})
	t.Run("a key the reader refuses is not dumped", func(t *testing.T) {
		if readerAccepts(t, "yaml", reflect.TypeOf(sampleKeys{}), "extra") {
			t.Error("the reader takes a key no field names")
		}
	})
}

func TestKeyLinesCarryTypesAndFlags(t *testing.T) {
	out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", sampleKeys{})}}))
	for _, line := range []string{"  opt *tagdump_test.leafKeys omitempty", "  list []tagdump_test.leafKeys flow",
		"  table map[string][]tagdump_test.leafKeys", "  plain string", "  id string inline",
		"file f.yaml kind sampleKeys reader yaml type tagdump_test.sampleKeys"} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("the dump lacks the line %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "hidden") || strings.Contains(out, "Skipped") {
		t.Errorf("the dump names a field the reader skips:\n%s", out)
	}
}

type withChan struct {
	Ch chan int `yaml:"ch"`
}

type withFunc struct {
	Fn func() `yaml:"fn"`
}

type withComplex struct {
	Z complex128 `yaml:"z"`
}

type withAny struct {
	A any `yaml:"a"`
}

type withNode struct {
	N yaml.Node `yaml:"n"`
}

type withAnon struct {
	Rows []struct {
		Name string    `yaml:"name"`
		Raw  yaml.Node `yaml:"raw"`
	} `yaml:"rows"`
}

type renderable struct {
	S string  `yaml:"s"`
	I int     `yaml:"i"`
	B bool    `yaml:"b"`
	F float64 `yaml:"f"`
	U uint8   `yaml:"u"`
}

func TestUnknownKindsFail(t *testing.T) {
	t.Run("renderable kinds dump", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", renderable{})}}))
		for _, line := range []string{"  s string", "  i int", "  b bool", "  f float64", "  u uint8"} {
			if !strings.Contains(out, line+"\n") {
				t.Errorf("the dump lacks %q:\n%s", line, out)
			}
		}
	})
	for _, c := range []struct {
		v    any
		name string
	}{{withChan{}, "withChan.ch"}, {withFunc{}, "withFunc.fn"}, {withComplex{}, "withComplex.z"}, {withAny{}, "withAny.a"},
		{withNode{}, "withNode.n"}} {
		t.Run("an unregistered "+c.name, func(t *testing.T) {
			_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", c.v)}})
			if err == nil || !strings.Contains(err.Error(), "tagdump_test."+c.name) {
				t.Errorf("error %v, want one naming tagdump_test.%s", err, c.name)
			}
		})
	}
	t.Run("a registered free node dumps with its row", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", withAny{})},
			Nodes: map[string]string{"tagdump_test.withAny.a": "free data"}}))
		if !strings.Contains(out, "node tagdump_test.withAny.a: free data\n") {
			t.Errorf("no node row:\n%s", out)
		}
	})
	t.Run("an anonymous struct is named by its owner and key", func(t *testing.T) {
		out := dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", withAnon{})},
			Nodes: map[string]string{"tagdump_test.withAnon.rows.raw": "free data"}})
		if got := block(t, out, "tagdump_test.withAnon.rows"); !slices.Equal(got, []string{"name", "raw"}) {
			t.Errorf("keys %v", got)
		}
		if !strings.Contains(string(out), "  rows []tagdump_test.withAnon.rows\n") {
			t.Errorf("the field does not name the anonymous struct:\n%s", out)
		}
	})
}

type customYAML struct{ Secret string }

func (*customYAML) UnmarshalYAML(*yaml.Node) error { return nil }

type customWord int

func (*customWord) UnmarshalText([]byte) error { return nil }

type holdsCustom struct {
	C customYAML `yaml:"c"`
	W customWord `yaml:"w"`
}

// customKeyed decodes itself, as a type that takes a name and hands a mapping back to the reader does.
type customKeyed struct {
	Outcome string `yaml:"outcome"`
}

func (*customKeyed) UnmarshalYAML(*yaml.Node) error { return nil }

type holdsKeyed struct {
	K *customKeyed `yaml:"k"`
}

func TestCustomTypesAreNotWalked(t *testing.T) {
	rows := map[reflect.Type]string{reflect.TypeFor[customYAML](): "a | b", reflect.TypeFor[customWord](): "one two"}
	t.Run("a registered type prints its row and none of its fields", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", holdsCustom{})}, Custom: rows}))
		for _, line := range []string{"custom tagdump_test.customYAML: a | b", "custom tagdump_test.customWord: one two",
			"  c tagdump_test.customYAML", "  w tagdump_test.customWord"} {
			if !strings.Contains(out, line+"\n") {
				t.Errorf("the dump lacks %q:\n%s", line, out)
			}
		}
		if strings.Contains(out, "type tagdump_test.customYAML") || strings.Contains(strings.ToLower(out), "secret") {
			t.Errorf("the dump walks into a custom type:\n%s", out)
		}
	})
	t.Run("a registered type of tagged fields prints its row and its keys", func(t *testing.T) {
		out := dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", holdsKeyed{})},
			Custom: map[reflect.Type]string{reflect.TypeFor[customKeyed](): "a name | its keys"}})
		if got := block(t, out, "tagdump_test.customKeyed"); !slices.Equal(got, []string{"outcome"}) {
			t.Errorf("keys %v, want outcome alone", got)
		}
		for _, line := range []string{"custom tagdump_test.customKeyed: a name | its keys", "  k *tagdump_test.customKeyed"} {
			if !strings.Contains(string(out), line+"\n") {
				t.Errorf("the dump lacks %q:\n%s", line, out)
			}
		}
	})
	for name, miss := range map[string]reflect.Type{"a structural unmarshaler": reflect.TypeFor[customYAML](),
		"a text unmarshaler": reflect.TypeFor[customWord]()} {
		t.Run("an unregistered "+name, func(t *testing.T) {
			part := map[reflect.Type]string{}
			for k, v := range rows {
				if k != miss {
					part[k] = v
				}
			}
			_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", holdsCustom{})}, Custom: part})
			if err == nil || !strings.Contains(err.Error(), miss.Name()) {
				t.Errorf("error %v, want one naming %s", err, miss.Name())
			}
		})
	}
}

func TestStaleRows(t *testing.T) {
	root := rootOf("yaml", renderable{})
	t.Run("a custom row no root reaches", func(t *testing.T) {
		stale := map[reflect.Type]string{reflect.TypeFor[customYAML](): "x"}
		_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{root}, Custom: stale})
		if err == nil || !strings.Contains(err.Error(), "customYAML") {
			t.Errorf("error %v, want the stale row named", err)
		}
	})
	t.Run("a node row no root reaches", func(t *testing.T) {
		stale := map[string]string{"tagdump_test.renderable.gone": "x"}
		_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{root}, Nodes: stale})
		if err == nil || !strings.Contains(err.Error(), "tagdump_test.renderable.gone") {
			t.Errorf("error %v, want the stale row named", err)
		}
	})
	t.Run("rows every root reaches are no error", func(t *testing.T) {
		dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", holdsCustom{})},
			Custom: map[reflect.Type]string{reflect.TypeFor[customYAML](): "a", reflect.TypeFor[customWord](): "b"}})
	})
}

type loopTree struct {
	Next *loopTree  `yaml:"next"`
	Kids []loopTree `yaml:"kids"`
}

type genVal[T any] struct {
	V T `yaml:"v"`
}

type genHolder struct {
	A genVal[leafKeys] `yaml:"a"`
	B genVal[string]   `yaml:"b"`
}

func TestShapesOfTypes(t *testing.T) {
	t.Run("a self-referencing type dumps once", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", loopTree{})}}))
		if n := strings.Count(out, "\ntype tagdump_test.loopTree\n"); n != 1 {
			t.Errorf("%d blocks:\n%s", n, out)
		}
	})
	t.Run("each instantiation of a generic is its own block, named with short packages", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", genHolder{})}}))
		for _, line := range []string{"type tagdump_test.genVal[tagdump_test.leafKeys]", "type tagdump_test.genVal[string]"} {
			if !strings.Contains(out, line+"\n") {
				t.Errorf("the dump lacks %q:\n%s", line, out)
			}
		}
		if strings.Contains(out, "github.com") {
			t.Errorf("an import path is in the dump:\n%s", out)
		}
	})
}

func twinA() reflect.Type {
	type twin struct{ A int }
	return reflect.TypeFor[twin]()
}

func twinB() reflect.Type {
	type twin struct{ B int }
	return reflect.TypeFor[twin]()
}

type inlineMap struct {
	M map[string]string `yaml:",inline"`
}

func TestReadersDisagree(t *testing.T) {
	t.Run("a type reached under both readers", func(t *testing.T) {
		_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", leafKeys{}), rootOf("json", leafKeys{})}})
		if err == nil || !strings.Contains(err.Error(), "leafKeys") {
			t.Errorf("error %v, want one naming leafKeys", err)
		}
	})
	t.Run("one type under one reader at two roots", func(t *testing.T) {
		a, b := rootOf("yaml", leafKeys{}), rootOf("yaml", leafKeys{})
		a.File, b.File = "a.yaml", "b.yaml"
		dumped(t, tagdump.Layout{Roots: []tagdump.Root{a, b}})
	})
	t.Run("two types of one name", func(t *testing.T) {
		_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{{File: "a", Kind: "A", Reader: "yaml", Type: twinA()},
			{File: "b", Kind: "B", Reader: "yaml", Type: twinB()}}})
		if err == nil || !strings.Contains(err.Error(), "twin") {
			t.Errorf("error %v, want one naming twin", err)
		}
	})
	t.Run("an inline map accepts any key", func(t *testing.T) {
		_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", inlineMap{})}})
		if err == nil || !strings.Contains(err.Error(), "inlineMap") {
			t.Errorf("error %v, want one naming inlineMap", err)
		}
	})
	t.Run("a reader that is neither", func(t *testing.T) {
		if _, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{rootOf("toml", leafKeys{})}}); err == nil {
			t.Error("a root of an unknown reader dumps")
		}
	})
}

func TestWordsRows(t *testing.T) {
	out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", renderable{})},
		Words: map[string][]string{"Thing mode": {"b", "a", "c"}, "Another set": {"x"}, "Blank": {"", "none"}}}))
	for _, line := range []string{"words Thing mode: a b c", "words Another set: x", `words Blank: "" none`} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("the dump lacks %q:\n%s", line, out)
		}
	}
	if strings.Index(out, "words Another set") > strings.Index(out, "words Thing mode") {
		t.Errorf("the rows are not sorted by label:\n%s", out)
	}
}

func TestDeterminism(t *testing.T) {
	layout := func(reverse bool) tagdump.Layout {
		roots := []tagdump.Root{rootOf("yaml", holdsCustom{}), rootOf("yaml", sampleKeys{}), rootOf("yaml", loopTree{}),
			rootOf("yaml", withAny{})}
		if reverse {
			slices.Reverse(roots)
		}
		words := map[string][]string{}
		nodes := map[string]string{"tagdump_test.withAny.a": "free"}
		for i := range 20 {
			words[fmt.Sprint("label ", i)] = []string{"z", "y", fmt.Sprint(i)}
		}
		return tagdump.Layout{Roots: roots, Words: words, Nodes: nodes,
			Custom: map[reflect.Type]string{reflect.TypeFor[customYAML](): "a", reflect.TypeFor[customWord](): "b"}}
	}
	first := dumped(t, layout(false))
	for range 20 {
		if got := dumped(t, layout(false)); !bytes.Equal(got, first) {
			t.Fatal("two dumps of one layout differ")
		}
	}
	if !bytes.Equal(dumped(t, layout(true)), first) {
		t.Error("the order of the roots changes the dump")
	}
}

func TestGolden(t *testing.T) {
	path := filepath.Join(t.TempDir(), "golden.txt")
	t.Run("a missing file is no match and is not written", func(t *testing.T) {
		if err := tagdump.Golden(path, []byte("a\n"), false); err == nil || !strings.Contains(err.Error(), "-update") {
			t.Errorf("error %v, want the words that name -update", err)
		}
		if _, err := os.Stat(path); err == nil {
			t.Error("the compare wrote the file")
		}
	})
	t.Run("update writes the file, which then matches", func(t *testing.T) {
		if err := tagdump.Golden(path, []byte("a\n"), true); err != nil {
			t.Fatal(err)
		}
		if err := tagdump.Golden(path, []byte("a\n"), false); err != nil {
			t.Errorf("a file written by update does not match: %v", err)
		}
	})
	t.Run("a different dump is no match, and the file keeps its text", func(t *testing.T) {
		err := tagdump.Golden(path, []byte("b\n"), false)
		if err == nil || !strings.Contains(err.Error(), "the roost schema differs from "+path) {
			t.Errorf("error %v", err)
		}
		if got, _ := os.ReadFile(path); string(got) != "a\n" {
			t.Errorf("the file holds %q", got)
		}
	})
}

func TestKinds(t *testing.T) {
	src := map[string]string{
		"a.go": `package p
func f() {
	yamlread.Header(doc, yamlread.APIVersion, "Alpha")
	l.r.decode("x.yaml", "Beta", &v)
	decodeJSON(name, "Gamma", &v)
	header(name, "Delta", doc)
	document(data, "Doc", limits, nil)
	for _, f := range []struct{ name, kind string; v any }{{"a.yaml", "Eps", &x}, {"b.json", "Zeta", &y, false}} {
	}
}`,
		"b.go": `package p
func g() {
	yamlread.Header(doc, v, kind)
	decode(name, kind, &v)
	n.Decode("a.yaml", "Upper")
	other(name, "Other", doc)
	_ = []any{{"a.txt", "Text"}, {"c.yaml", name}, {name, "Var"}}
	_ = []row{{name: "d.yaml", kind: "Keyed"}}
	yamlread.Header(doc, "Short")
}`}
	got, err := tagdump.Kinds(src)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Alpha", "Beta", "Delta", "Doc", "Eps", "Gamma", "Zeta"}; !slices.Equal(got, want) {
		t.Errorf("kinds %v, want %v", got, want)
	}
	t.Run("a novel kind is reported", func(t *testing.T) {
		got, err := tagdump.Kinds(map[string]string{"n.go": `package p
func f() { l.r.decode("x.yaml", "Novel", &v) }`, "o.go": `package p
var rows = []row{{"x.json", "Other", &v, true}}`})
		if err != nil || !slices.Equal(got, []string{"Novel", "Other"}) {
			t.Errorf("kinds %v, %v", got, err)
		}
	})
	t.Run("a source that does not parse is an error", func(t *testing.T) {
		if _, err := tagdump.Kinds(map[string]string{"bad.go": "package"}); err == nil {
			t.Error("no error")
		}
	})
	t.Run("a directory of sources is read, tests apart", func(t *testing.T) {
		got, err := tagdump.KindsIn("testdata/kinds")
		if err != nil || !slices.Equal(got, []string{"Disk"}) {
			t.Errorf("kinds %v, %v", got, err)
		}
		if _, err := tagdump.KindsIn("testdata/none"); err == nil {
			t.Error("a missing directory reads")
		}
	})
}

type selfJSON struct{ X string }

func (*selfJSON) UnmarshalJSON([]byte) error { return nil }

// A named field inlined keeps the unmarshaler of its type to itself: only an embedded one is promoted to the owner.
type inlinesCustom struct {
	Base customYAML `yaml:",inline"`
	N    int        `yaml:"n"`
}

type inlinesSelfJSON struct {
	Base selfJSON `json:",inline"`
	N    int      `json:"n"`
}

func TestSelfDecodingRootsAndEmbeds(t *testing.T) {
	custom := map[reflect.Type]string{reflect.TypeFor[customYAML](): "a | b"}
	for name, c := range map[string]struct {
		root   tagdump.Root
		custom map[reflect.Type]string
		naming string
	}{
		"a yaml root":         {rootOf("yaml", customYAML{}), nil, "customYAML"},
		"a json root":         {rootOf("json", selfJSON{}), nil, "selfJSON"},
		"a yaml inlined type": {rootOf("yaml", inlinesCustom{}), nil, "customYAML"},
		"a json inlined type": {rootOf("json", inlinesSelfJSON{}), nil, "selfJSON"},
	} {
		t.Run(name+" that decodes itself, with no row, fails", func(t *testing.T) {
			_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{c.root}, Custom: c.custom})
			if err == nil || !strings.Contains(err.Error(), c.naming) {
				t.Errorf("error %v, want one naming %s", err, c.naming)
			}
		})
	}
	t.Run("an inlined type with its custom row dumps", func(t *testing.T) {
		out := string(dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", inlinesCustom{})}, Custom: custom}))
		if !strings.Contains(out, "custom tagdump_test.customYAML: a | b\n") {
			t.Errorf("the dump lacks the custom row:\n%s", out)
		}
	})
}

type optionsOf struct {
	A int `yaml:"a,omitempty,flow" json:"a,omitempty,omitzero"`
}

type badYAMLOption struct {
	A int `yaml:"a,omitzero"`
}

type stringJSON struct {
	A int `json:"a,string"`
}

type caseJSON struct {
	A int `json:"a,case:ignore"`
}

type flowJSON struct {
	A []int `json:"a,flow"` //nolint:staticcheck // the unknown option is the test
}

type stringYAML struct {
	A int `yaml:"a,string"`
}

func TestTagOptionsAreAllowListed(t *testing.T) {
	t.Run("the options each reader knows dump", func(t *testing.T) {
		dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("yaml", optionsOf{})}})
		dumped(t, tagdump.Layout{Roots: []tagdump.Root{rootOf("json", optionsOf{})}})
	})
	for name, root := range map[string]tagdump.Root{"yaml omitzero": rootOf("yaml", badYAMLOption{}),
		"yaml string": rootOf("yaml", stringYAML{}), "json string": rootOf("json", stringJSON{}),
		"json case:ignore": rootOf("json", caseJSON{}), "json flow": rootOf("json", flowJSON{})} {
		t.Run("an option no reader of the format knows fails: "+name, func(t *testing.T) {
			_, err := tagdump.Dump(tagdump.Layout{Roots: []tagdump.Root{root}})
			if err == nil || !strings.Contains(err.Error(), "option") {
				t.Errorf("error %v, want one naming the option", err)
			}
		})
	}
}
