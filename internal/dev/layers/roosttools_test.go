// SPDX-License-Identifier: BSD-3-Clause

package layers

import (
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// toolTrees are the roost, what fills it (capture, record, sanitize) and what reads its platform data. They stand on as little
// of the rest of the module as they can: each lists the packages its files still import, and the list only gets shorter.
var toolTrees = []string{"roost", "capture", "sanitize", "record", "platform"}

// useList names one of a tree's two lists: what its code files import, or what its test files import. Test imports are
// listed apart because a tree's tests stand and fall with its code, while test code never reaches a release. A code file that
// only the hooks' tag compiles is a code file here, though no release links it.
type useList struct {
	tree string
	test bool
}

// uses holds module-relative packages by the list that holds them.
type uses map[useList]map[string]bool

func pkgs(p ...string) map[string]bool {
	set := make(map[string]bool, len(p))
	for _, name := range p {
		set[name] = true
	}
	return set
}

// toolUses are the listed imports. Imports between the five trees are not listed.
var toolUses = uses{
	{"roost", false}: pkgs("internal/atrest", "internal/clone", "internal/format/capdir", "internal/identity", "internal/ipmi",
		"internal/redfish", "internal/rules", "internal/yamlread"),
	{"roost", true}: pkgs("internal/dev/tagdump", "internal/identity", "internal/ipmi", "internal/rules",
		"internal/yamlread"),
	{"capture", false}: pkgs("clock", "internal/atrest", "internal/config", "internal/credential", "internal/exit",
		"internal/format/capdir", "internal/logx", "internal/marker", "internal/redfish", "internal/transport",
		"internal/version", "internal/wire"),
	{"capture", true}: pkgs("admission", "clock", "ingest/importer", "internal/atrest", "internal/cli/command",
		"internal/config", "internal/credential", "internal/exit", "internal/format/capdir", "internal/logx",
		"internal/marker", "internal/redfish", "internal/version", "internal/wire", "testing/admitted",
		"testing/machines", "testing/stubbmc", "testing/testkit"),
	{"sanitize", false}: pkgs("clock", "internal/atrest", "internal/config", "internal/credential", "internal/exit",
		"internal/format/capdir", "internal/format/ipmi", "internal/format/trace", "internal/identity",
		"internal/logx", "internal/marker", "internal/marker/unmark", "internal/redfish", "internal/rules",
		"internal/scan", "internal/version", "internal/yamlread"),
	{"sanitize", true}: pkgs("clock", "internal/atrest", "internal/cli", "internal/cli/command", "internal/config",
		"internal/credential", "internal/exit", "internal/format/capdir", "internal/format/trace",
		"internal/identity", "internal/marker", "internal/rules", "internal/scan", "internal/version",
		"testing/fixtures", "testing/testkit"),
	{"record", false}: pkgs("clock", "internal/atrest", "internal/config", "internal/credential", "internal/exit",
		"internal/format/trace", "internal/logx", "internal/marker", "internal/redfish", "internal/tlscert",
		"internal/version", "internal/wire", "internal/yamlread"),
	{"record", true}: pkgs("clock", "internal/atrest", "internal/cli", "internal/cli/command", "internal/config",
		"internal/credential", "internal/exit", "internal/format/trace", "internal/logx", "internal/marker",
		"internal/scan", "internal/version", "internal/wire", "testing/stubbmc", "testing/testkit"),
	{"platform", false}: pkgs("internal/clone", "internal/format/capdir", "internal/ipmi", "internal/ipmi/records",
		"internal/ipmi/sel", "internal/redfish", "internal/rules", "internal/yamlread"),
	{"platform", true}: pkgs("internal/dev/tagdump", "internal/format/capdir", "internal/ipmi",
		"internal/ipmi/records", "internal/redfish", "internal/rules", "internal/yamlread", "testing/machines"),
}

// toolOnly are the packages that the trees need and the rest of the module should not, each with the packages of the rest that
// still import it, test files included. A package that a code list names is none of those: it stands under the trees itself.
var toolOnly = map[string]map[string]bool{
	"internal/clone":         pkgs(),
	"internal/credential":    pkgs(),
	"internal/format/ipmi":   pkgs(),
	"internal/format/trace":  pkgs("testing/fixtures"),
	"internal/logx":          pkgs(),
	"internal/marker/unmark": pkgs(),
	"internal/rules":         pkgs("internal/dev/vocabgen"),
	"internal/scan":          pkgs(),
	"internal/transport":     pkgs(),
}

// edge is an import of one of the module's packages by a file of another.
type edge struct {
	from, to string
	test     bool
}

// treeOf names the tree pkg is within, or "" when it is none of them.
func treeOf(pkg string) string {
	for _, tree := range toolTrees {
		if within(pkg, tree) {
			return tree
		}
	}
	return ""
}

// edges returns the imports that the Go files of the module at root make of the module's other packages. A file is a test
// file by its name, whatever its package, and a code file otherwise, whatever its build tags.
func edges(root string) ([]edge, error) {
	var out []edge
	err := goFiles(root, func(file, dir string) error {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			imported, _ := strconv.Unquote(imp.Path.Value)
			if to, ok := strings.CutPrefix(imported, module+"/"); ok && to != dir {
				out = append(out, edge{dir, to, strings.HasSuffix(file, "_test.go")})
			}
		}
		return nil
	})
	return out, err
}

// foundUses is what each tree imports from outside its own tree and the other four.
func foundUses(all []edge) uses {
	found := uses{}
	for _, e := range all {
		list := useList{treeOf(e.from), e.test}
		if list.tree == "" || treeOf(e.to) != "" {
			continue
		}
		if found[list] == nil {
			found[list] = pkgs()
		}
		found[list][e.to] = true
	}
	return found
}

// under is every package that a code list names: what the trees' code stands on.
func under(listed uses) map[string]bool {
	out := pkgs()
	for list, names := range listed {
		if !list.test {
			maps.Copy(out, names)
		}
	}
	return out
}

// leaks lists each import by which a package under the trees would bring them one that no code list names, the shared test
// support under testing among them: what moves may not rest on it unseen.
func leaks(all []edge, listed uses) []string {
	names := under(listed)
	var out []string
	for _, e := range all {
		if e.test {
			continue
		}
		if names[e.from] && !names[e.to] && treeOf(e.to) == "" {
			out = append(out, fmt.Sprintf("%s, which the trees stand on, imports %s, which no code list names", e.from, e.to))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// strays lists each package of the rest of the module that imports a tool-only one unlisted, and each listed that does not.
func strays(all []edge, listed uses, only map[string]map[string]bool) []string {
	names := under(listed)
	found := map[edge]bool{}
	var out []string
	for _, e := range all {
		if users, ok := only[e.to]; ok && treeOf(e.from) == "" && !names[e.from] {
			found[edge{from: e.from, to: e.to}] = true
			if !users[e.from] {
				out = append(out, fmt.Sprintf("%s imports %s, which only the trees should need", e.from, e.to))
			}
		}
	}
	for to, users := range only {
		for from := range users {
			if !found[edge{from: from, to: to}] {
				out = append(out, fmt.Sprintf("%s is listed as importing %s and does not", from, to))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// faults lists, per tree and list, each import found and not listed, and each one listed and not found.
func faults(found, listed uses) []string {
	var out []string
	for _, tree := range toolTrees {
		for _, test := range []bool{false, true} {
			list, kind := useList{tree, test}, "code"
			if test {
				kind = "test"
			}
			for pkg := range found[list] {
				if !listed[list][pkg] {
					out = append(out, fmt.Sprintf("%s %s files import %s, which the list does not name", tree, kind, pkg))
				}
			}
			for pkg := range listed[list] {
				if !found[list][pkg] {
					out = append(out, fmt.Sprintf("%s %s list names %s, which no file imports", tree, kind, pkg))
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestToolTreesImports(t *testing.T) {
	all, err := edges("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range slices.Concat(faults(foundUses(all), toolUses), leaks(all, toolUses), strays(all, toolUses, toolOnly)) {
		t.Error(fault)
	}
}

// The check finds an import that is new to a list and one that no file keeps, per tree and per list, one that reaches a tree
// through a package it stands on, and a user of a tool-only package, through real files.
func TestToolTreesPlanted(t *testing.T) {
	for _, c := range []struct {
		name   string
		files  map[string]string
		listed uses
		only   map[string]map[string]bool
		want   []string
	}{
		{"a new code import", map[string]string{"roost/a.go": "serve"},
			uses{{"roost", false}: pkgs()}, nil,
			[]string{"roost code files import serve, which the list does not name"}},
		{"a new test import", map[string]string{"capture/a_test.go": "serve"},
			uses{{"capture", true}: pkgs()}, nil,
			[]string{"capture test files import serve, which the list does not name"}},
		{"a code import that only the test list has", map[string]string{"sanitize/a.go": "serve"},
			uses{{"sanitize", false}: pkgs(), {"sanitize", true}: pkgs("serve")}, nil,
			[]string{"sanitize code files import serve, which the list does not name",
				"sanitize test list names serve, which no file imports"}},
		{"a test import that only the code list has", map[string]string{"record/a_test.go": "serve"},
			uses{{"record", false}: pkgs("serve")}, nil,
			[]string{"record code list names serve, which no file imports",
				"record test files import serve, which the list does not name"}},
		{"a stale entry", map[string]string{"platform/a.go": "serve"},
			uses{{"platform", false}: pkgs("serve", "node")}, nil,
			[]string{"platform code list names node, which no file imports"}},
		{"an import of a listed package", map[string]string{"roost/sub/a.go": "serve", "roost/a_test.go": "node"},
			uses{{"roost", false}: pkgs("serve"), {"roost", true}: pkgs("node")}, nil, nil},
		{"an import between the trees", map[string]string{"roost/a.go": "capture", "capture/a.go": "platform/profile",
			"sanitize/a_test.go": "record/e2e", "platform/a.go": "roost/errobj"}, uses{}, nil, nil},
		{"a package that only starts as a tree's name",
			map[string]string{"roostery/a.go": "serve", "platformer/a_test.go": "node"}, uses{}, nil, nil},
		{"an import that a package under the trees brings them", map[string]string{"roost/a.go": "internal/exit",
			"internal/exit/a.go": "machine/signal"}, uses{{"roost", false}: pkgs("internal/exit")}, nil,
			[]string{"internal/exit, which the trees stand on, imports machine/signal, which no code list names"}},
		{"imports under the trees of a listed package, of a tree and by a test", map[string]string{"roost/a.go": "internal/exit",
			"capture/a.go": "clock", "internal/exit/a.go": "clock", "internal/exit/b.go": "platform",
			"internal/exit/a_test.go": "serve"},
			uses{{"roost", false}: pkgs("internal/exit"), {"capture", false}: pkgs("clock")}, nil, nil},
		{"test support that a package under the trees brings them, and what it brings", map[string]string{
			"roost/a.go": "internal/exit", "internal/exit/a.go": "testing/stamp", "testing/stamp/a.go": "node"},
			uses{{"roost", false}: pkgs("internal/exit")}, nil,
			[]string{"internal/exit, which the trees stand on, imports testing/stamp, which no code list names"}},
		{"what listed test support brings them", map[string]string{"roost/a.go": "testing/stamp", "testing/stamp/a.go": "node"},
			uses{{"roost", false}: pkgs("testing/stamp")}, nil,
			[]string{"testing/stamp, which the trees stand on, imports node, which no code list names"}},
		{"a new user of a tool-only package, in code and in a test",
			map[string]string{"node/a.go": "internal/scan", "serve/a_test.go": "internal/scan"}, uses{},
			map[string]map[string]bool{"internal/scan": pkgs()},
			[]string{"node imports internal/scan, which only the trees should need",
				"serve imports internal/scan, which only the trees should need"}},
		{"a listed user that uses a tool-only package no more", map[string]string{"node/a.go": "clock"}, uses{},
			map[string]map[string]bool{"internal/scan": pkgs("node")},
			[]string{"node is listed as importing internal/scan and does not"}},
		{"the users a tool-only package may have", map[string]string{"node/a.go": "internal/scan", "roost/a.go": "internal/exit",
			"internal/exit/a.go": "internal/scan", "capture/a.go": "internal/scan", "internal/scan/a_test.go": "internal/scan"},
			uses{{"roost", false}: pkgs("internal/exit"), {"capture", false}: pkgs("internal/scan")},
			map[string]map[string]bool{"internal/scan": pkgs("node")}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for file, imported := range c.files {
				if err := os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o700); err != nil {
					t.Fatal(err)
				}
				src := "package p\n\nimport _ \"" + module + "/" + imported + "\"\n"
				if err := os.WriteFile(filepath.Join(root, file), []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			all, err := edges(root)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Concat(faults(foundUses(all), c.listed), leaks(all, c.listed),
				strays(all, c.listed, c.only)); !slices.Equal(got, c.want) {
				t.Errorf("faults %q, want %q", got, c.want)
			}
		})
	}
}
