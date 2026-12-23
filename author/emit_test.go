// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// plain is v as a document that was read back holds it.
func plain(v any) any {
	switch v := v.(type) {
	case Map:
		out := map[string]any{}
		for _, m := range v {
			out[strings.ToValidUTF8(m.Key, "\uFFFD")] = plain(m.Val)
		}
		return out
	case List:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = plain(e)
		}
		return out
	case string:
		return strings.ToValidUTF8(v, "\ufffd")
	}
	return v
}

// readBack parses data as the roost's reader does, and decodes it, returning the keys of each mapping in the order read.
func readBack(t testing.TB, data []byte) (any, []string) {
	t.Helper()
	y := yamlread.New(yamlread.Limits{Bytes: 1 << 20, Files: 1, Total: 1 << 20, Nodes: 1 << 16, Width: 1 << 12, Depth: 64,
		KeyWork: 1 << 26})
	doc, err := y.Parse(data)
	if err != nil {
		t.Fatalf("the emitted document does not parse: %v\n%s", err, data)
	}
	var got any
	if err := doc.Decode(&got); err != nil {
		t.Fatalf("the emitted document does not decode: %v\n%s", err, data)
	}
	var order []string
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i < len(n.Content); i += 2 {
				order = append(order, n.Content[i].Value)
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return got, order
}

func TestEmit(t *testing.T) {
	t.Run("T-ROOST-007", func(t *testing.T) {
		words := []string{"On", "off", "00", "1.0", "~", "", "null", "true", "y", "a: b", "- x", "# c", "multi\nline",
			"quote\"s", "back\\slash", "tab\t", "\x00", "\x7f", "caf\u00e9", "\U0001F600", "bad\xff", "  lead", "trail  ",
			"RLY-ALPHA-STD-L1.img", "/redfish/v1/Systems/1#/PowerState", "q:chassis.inlet", "{a}", "[a]", "*a", "&a", "!a",
			"@a", "%a", "`a", "|", ">", "?", "0x1F", "1e3", ".inf", ".nan", "2026-01-02", strings.Repeat("/", 1022),
			strings.Repeat("/", 1023), strings.Repeat("\u00e9", 171)}
		for _, w := range words {
			doc := Map{{"k", w}, {w, List{w, Map{{"n", 3}, {"b", true}}, List{w}, Map{{w, Map{{"n", 1}}}, {"b", 2}}}},
				{"a.b-c", Map{{"z", w}}}}
			got, _ := readBack(t, Emit(doc))
			if want := plain(doc); !reflect.DeepEqual(got, want) {
				t.Errorf("the emitted document of the word %q reads back as %#v, not %#v", w, got, want)
			}
		}
		t.Run("keeps its keys in the order written", func(t *testing.T) {
			_, order := readBack(t, Emit(Map{{"z", 1}, {"a", Map{{"y", 1}, {"b", 2}}}, {"m", 3}}))
			if want := []string{"z", "a", "m", "y", "b"}; !reflect.DeepEqual(order, want) {
				t.Errorf("keys read in the order %v, want %v", order, want)
			}
		})
		t.Run("writes nothing but ASCII", func(t *testing.T) {
			for _, c := range Emit(Map{{"caf\u00e9", "\U0001F600 bad\xff"}}) {
				if c >= utf8.RuneSelf {
					t.Fatalf("the emitted document holds the byte %#x", c)
				}
			}
		})
	})
}

// build is a document made of data's bytes: each byte picks a kind of node or the next character of a string.
func build(data []byte) Map {
	i := 0
	next := func() byte {
		if i >= len(data) {
			return 0
		}
		i++
		return data[i-1]
	}
	str := func() string {
		n := int(next() % 8)
		var b []byte
		for range n {
			b = append(b, next())
		}
		return string(b)
	}
	var val func(depth int) any
	val = func(depth int) any {
		switch k := next() % 6; {
		case k == 0 && depth < 4:
			var l List
			for range int(next() % 4) {
				l = append(l, val(depth+1))
			}
			return l
		case k == 1 && depth < 4:
			return mapOf(next, str, val, depth+1)
		case k == 2:
			return int(next())
		case k == 3:
			return next()%2 == 0
		}
		return str()
	}
	return mapOf(next, str, val, 0)
}

func mapOf(next func() byte, str func() string, val func(int) any, depth int) Map {
	var m Map
	seen := map[string]bool{}
	for range int(next() % 4) {
		k := str()
		if n := strings.ToValidUTF8(k, "\uFFFD"); !seen[n] {
			seen[n] = true
			m = append(m, Member{k, val(depth)})
		}
	}
	return m
}

func FuzzEmit(f *testing.F) {
	seeds := []string{"", "\x03a\x00b", "\x03\x01\x02\x03\x04\x05On\x00off", "\x02\x05~~~~~\x00\x00", "\x01\x04\xff\xfe\xfd\xfc"}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		doc := build(data)
		if len(doc) == 0 {
			return
		}
		got, _ := readBack(t, Emit(doc))
		if want := plain(doc); !reflect.DeepEqual(got, want) {
			t.Fatalf("the emitted document reads back as %#v, not %#v", got, want)
		}
	})
}
