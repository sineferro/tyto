// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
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
	codeSpans = regexp.MustCompile("^`[^`]+`(?:, `[^`]+`)*")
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
// first blank line, a row's keys the code spans it opens with. A marker may name several blocks that share their keys.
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
			spans := codeSpans.FindString(row)
			if !ok || spans == "" {
				continue
			}
			for _, b := range blocks {
				keys[b] = append(keys[b], strings.Split(strings.Trim(spans, "`"), "`, `")...)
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

var (
	ipmiRow   = regexp.MustCompile("^\\| `([^`]+)` \\| (.*) \\|$")
	byDefault = regexp.MustCompile("by default `([^`]+)`")
	roleLevel = regexp.MustCompile("`([A-Za-z]+)` up to `([a-z]+)`")
)

// ipmiRows is what a page says of each IPMI key, by the key's block and name.
func ipmiRows(page string) map[string]string {
	out := map[string]string{}
	block := ""
	for line := range strings.Lines(page) {
		line = strings.TrimSpace(line)
		if m := keysMark.FindStringSubmatch(line); m != nil {
			block = strings.TrimSpace(m[1])
		}
		if m := ipmiRow.FindStringSubmatch(line); m != nil {
			out[block+"."+m[1]] = m[2]
		}
	}
	return out
}

// baselineIPMI is the default of each IPMI key as the status lists it, by the key's block and name, empty for a key with
// none, and the level of each role.
func baselineIPMI(t *testing.T) (defaults, roles map[string]string) {
	t.Helper()
	table, err := profile.Families()
	if err != nil {
		t.Fatal(err)
	}
	p := table.Defaults["dmtf"]
	listed := map[string]string{}
	for _, s := range p.Sourced(profile.Scope{IPMI: true}) {
		listed[s.Name], _ = s.Value.(string)
	}
	roles = map[string]string{}
	for role, level := range p.IPMI.Roles {
		roles[role] = level.V.String()
	}
	number, limit := platform.IPMIChannel{}.InEffect()
	defaults = map[string]string{"platform.IPMIChannel.number": strconv.Itoa(int(number)),
		"platform.IPMIChannel.limit": limit.String()}
	var add func(block reflect.Type)
	add = func(block reflect.Type) {
		for f := range block.Fields() {
			key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			row, _, _ := strings.Cut(f.Tag.Get("sourced"), ",")
			switch {
			case row != "" && f.Type.Kind() != reflect.Map:
				defaults["profile."+block.Name()+"."+key] = listed["IPMI "+row]
			case row == "":
				add(f.Type)
			}
		}
	}
	add(reflect.TypeFor[profile.IPMI]())
	return defaults, roles
}

// The page gives each IPMI default as the baseline has it, and the cipher suites that tyto has.
func TestIPMIReference(t *testing.T) {
	page := readAll(t, schemaPages[:1])[0]
	rows := ipmiRows(page)
	defaults, roles := baselineIPMI(t)
	if len(defaults) < 20 || len(roles) == 0 {
		t.Fatalf("the code gives %d defaults and %d roles: their form has changed", len(defaults), len(roles))
	}
	for key, want := range defaults {
		got := ""
		if m := byDefault.FindStringSubmatch(rows[key]); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("the page gives %s the default %q, and the code %q", key, got, want)
		}
	}
	documented := map[string]string{}
	for _, m := range roleLevel.FindAllStringSubmatch(page, -1) {
		documented[m[1]] = m[2]
	}
	if !maps.Equal(documented, roles) {
		t.Errorf("the page gives the roles %v, and the baseline %v", documented, roles)
	}
	var ids []string
	for id := range 256 {
		if _, ok := ipmi.LookupSuite(uint8(id)); ok {
			ids = append(ids, strconv.Itoa(id))
		}
	}
	last := len(ids) - 1
	if want := "its id: " + strings.Join(ids[:last], ", ") + " or " + ids[last] + ","; !strings.Contains(
		rows["profile.CipherSuite.id"], want) {
		t.Errorf("the page does not say of a suite %q", want)
	}
}

func TestSchemaDrift(t *testing.T) {
	const golden = "file a.yaml kind A reader yaml type p.A\n\ntype p.A\n  apiVersion string\n  kind string\n" +
		"  one string\n  two p.B\n\ntype p.B\n  three profile.Value[int]\n\ntype profile.Value[int]\n  from profile.From\n" +
		"  v int\n\ntype profile.Value[string]\n  from profile.From\n  v string\n\ntype p.Empty\n"
	const header = "file roost.yaml kind Roost reader yaml type platform.Header\n\ntype platform.Header\n" +
		"  apiVersion string\n  kind string\n"
	const page = "`a.yaml` and `roost.yaml`\n\n<!-- keys platform.Header -->\n\n| Key | Holds |\n|---|---|\n" +
		"| `apiVersion`, `kind` | the version and the kind |\n\n<!-- keys p.A -->\n- `one`: a text\n- `two`: a B\n\n" +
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
