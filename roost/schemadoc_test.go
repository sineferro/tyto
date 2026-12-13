// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The schema goldens of every package that decodes a file of a roost, and the pages that document their keys.
var (
	schemaGoldens = []string{"testdata/roost-schema.txt", "../platform/testdata/roost-schema.txt",
		"../platform/profile/testdata/roost-schema.txt"}
	schemaPages = []string{"../docs/reference/roost.md", "../docs/reference/capabilities.md"}
)

var (
	fileRow   = regexp.MustCompile(`^file (.+) kind (\S+) reader \S+ type (\S+)$`)
	keysMark  = regexp.MustCompile(`^<!-- keys ((?:\S+ )+)-->$`)
	codeSpan  = regexp.MustCompile("^`([^`]+)`")
	valueType = regexp.MustCompile(`^profile\.Value\[.*\]$`)
)

// headerType is the block that documents the apiVersion and kind every root opens with, once for them all.
const headerType = "platform.Header"

// documented is what the goldens hold: the keys of each type block, and each kind's file pattern.
type documented struct {
	keys  map[string][]string
	files []string
}

// readGoldens is the blocks of the goldens. A Value[T] block is one block whatever T is, since a family writes each
// alike as {value, from}; and a root's apiVersion and kind are left to the header's block.
func readGoldens(texts []string) documented {
	d := documented{keys: map[string][]string{}}
	roots := map[string]bool{}
	var block string
	for _, text := range texts {
		for line := range strings.Lines(text) {
			line = strings.TrimRight(line, "\n")
			switch {
			case fileRow.MatchString(line):
				m := fileRow.FindStringSubmatch(line)
				roots[m[3]] = true
				if m[2] != "-" {
					d.files = append(d.files, m[1])
				}
			case strings.HasPrefix(line, "type "):
				block = strings.TrimPrefix(line, "type ")
				if valueType.MatchString(block) {
					block = "profile.Value"
				}
				if d.keys[block] == nil {
					d.keys[block] = []string{}
				}
			case strings.HasPrefix(line, "  ") && block != "":
				key, _, _ := strings.Cut(strings.TrimSpace(line), " ")
				if !slices.Contains(d.keys[block], key) {
					d.keys[block] = append(d.keys[block], key)
				}
			default:
				block = ""
			}
		}
	}
	for t := range roots {
		if t != headerType {
			d.keys[t] = slices.DeleteFunc(d.keys[t], func(k string) bool { return k == "apiVersion" || k == "kind" })
		}
	}
	return d
}

// readPages is the keys the pages document, by block: the rows of the table or list after each keys marker, up to the
// first blank line, a row's key the code span it opens with. A marker may name several blocks that share their keys.
// twice are the blocks marked more than once.
func readPages(texts []string) (keys map[string][]string, twice []string) {
	keys = map[string][]string{}
	for _, text := range texts {
		var blocks []string
		for line := range strings.Lines(text) {
			line = strings.TrimSpace(line)
			if m := keysMark.FindStringSubmatch(line); m != nil {
				blocks = strings.Fields(m[1])
				for _, b := range blocks {
					if _, ok := keys[b]; ok {
						twice = append(twice, b)
					}
					keys[b] = []string{}
				}
				continue
			}
			if line == "" && len(blocks) > 0 && rowsOf(keys, blocks) {
				blocks = nil
			}
			row, ok := strings.CutPrefix(line, "- ")
			if !ok {
				row, ok = strings.CutPrefix(line, "|")
				row = strings.TrimSpace(row)
			}
			m := codeSpan.FindStringSubmatch(row)
			if !ok || m == nil {
				continue
			}
			for _, b := range blocks {
				keys[b] = append(keys[b], m[1])
			}
		}
	}
	return keys, twice
}

// rowsOf says whether the blocks have rows yet, so that the blank line between a marker and its table does not end it.
func rowsOf(keys map[string][]string, blocks []string) bool { return len(keys[blocks[0]]) > 0 }

// schemaDrift is how the pages and the goldens differ: a key a block has that no page documents, a key a page
// documents that the block lacks, a block no page marks or that is marked twice, a marker for no block, and a kind's
// file the pages never name.
func schemaDrift(goldens, pages []string) []string {
	g := readGoldens(goldens)
	doc, twice := readPages(pages)
	var out []string
	for _, b := range slices.Sorted(slices.Values(twice)) {
		out = append(out, "the block "+b+" is marked twice")
	}
	for _, b := range slices.Sorted(maps.Keys(g.keys)) {
		want, ok := doc[b]
		if !ok {
			if len(g.keys[b]) > 0 {
				out = append(out, "the block "+b+" is documented nowhere")
			}
			continue
		}
		for _, k := range g.keys[b] {
			if !slices.Contains(want, k) {
				out = append(out, "the key "+b+"."+k+" is documented nowhere")
			}
		}
		for _, k := range want {
			if !slices.Contains(g.keys[b], k) {
				out = append(out, "the key "+b+"."+k+" is documented but decoded by no block")
			}
		}
	}
	for _, b := range slices.Sorted(maps.Keys(doc)) {
		if _, ok := g.keys[b]; !ok {
			out = append(out, "the marker for "+b+" names no block")
		}
	}
	all := strings.Join(pages, "\n")
	for _, f := range g.files {
		if !strings.Contains(all, "`"+f+"`") {
			out = append(out, "the file "+f+" is named nowhere")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func readAll(t *testing.T, paths []string) []string {
	t.Helper()
	var out []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(data))
	}
	return out
}

func TestSchemaReference(t *testing.T) {
	goldens, pages := readAll(t, schemaGoldens), readAll(t, schemaPages)
	if got := readGoldens(goldens); len(got.keys) < 50 || len(got.files) < 11 {
		t.Fatalf("the goldens read as %d blocks and %d files: their form has changed", len(got.keys), len(got.files))
	}
	for _, p := range schemaDrift(goldens, pages) {
		t.Error(p)
	}
}

func TestSchemaDrift(t *testing.T) {
	const golden = "file a.yaml kind A reader yaml type p.A\n\ntype p.A\n  apiVersion string\n  kind string\n" +
		"  one string\n  two p.B\n\ntype p.B\n  three profile.Value[int]\n\ntype profile.Value[int]\n  from profile.From\n" +
		"  v int\n\ntype profile.Value[string]\n  from profile.From\n  v string\n\ntype p.Empty\n"
	const header = "file roost.yaml kind Roost reader yaml type platform.Header\n\ntype platform.Header\n" +
		"  apiVersion string\n  kind string\n"
	const page = "`a.yaml` and `roost.yaml`\n\n<!-- keys platform.Header -->\n\n| Key | Holds |\n|---|---|\n" +
		"| `apiVersion` | the version |\n| `kind` | the kind |\n\n<!-- keys p.A -->\n- `one`: a text\n- `two`: a B\n\n" +
		"<!-- keys p.B -->\n| `three` | a value |\n\n<!-- keys profile.Value -->\n- `v`\n- `from`\n"
	if got := schemaDrift([]string{golden, header}, []string{page}); len(got) > 0 {
		t.Fatalf("a page that documents every key drifts: %q", got)
	}
	for _, c := range []struct {
		name, golden, page, want string
	}{
		{"a key no page documents", golden + "\ntype p.C\n  four int\n", page + "\n<!-- keys p.C -->\n- `five`\n",
			"the key p.C.four is documented nowhere"},
		{"a key no block has", golden, strings.Replace(page, "- `two`: a B\n", "- `two`: a B\n- `gone`: none\n", 1),
			"the key p.A.gone is documented but decoded by no block"},
		{"a block no page marks", golden + "\ntype p.C\n  four int\n", page, "the block p.C is documented nowhere"},
		{"a marker for no block", golden, page + "\n<!-- keys p.Gone -->\n- `x`\n", "the marker for p.Gone names no block"},
		{"a block marked twice", golden, page + "\n<!-- keys p.B -->\n- `three`\n", "the block p.B is marked twice"},
		{"a file named nowhere", golden, strings.Replace(page, "`a.yaml`", "a.yaml", 1), "the file a.yaml is named nowhere"},
		{"a root's header key left to the root", golden, strings.Replace(page, "- `one`", "- `kind`\n- `one`", 1),
			"the key p.A.kind is documented but decoded by no block"},
	} {
		t.Run(c.name+" drifts", func(t *testing.T) {
			if got := schemaDrift([]string{c.golden, header}, []string{c.page}); !slices.Contains(got, c.want) {
				t.Errorf("schemaDrift = %q, want it to hold %q", got, c.want)
			}
		})
	}
}
