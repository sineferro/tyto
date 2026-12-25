// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ungated are the case ids of the tests that no gates file lists, and why, since nothing says so when one of them skips.
var ungated = map[string]string{
	"T-EMUC-064": "waits for a firmware to ask its peer, which the public image does not",
	"T-EMUC-069": "boots a firmware that no journey has the image of",
	"T-EMUC-072": "boots the controller beside the guest, which no journey does, and part of it is pending",
	"T-EMUC-074": "is pending: the test guest has no driver of a USB network card",
	"T-EMUC-100": "holds T-EMUC-101 to 103, which are gated",
	"T-IPMI-090": "runs the machine's own ipmitool, which a developer may not have; CI's unit job fails without one",
}

var caseName = regexp.MustCompile(`"(T-[A-Z0-9]+(?:-[A-Z0-9]+)*-[0-9]+)\b`)

// noTests are the names of directories that hold no tests of this repository: fixtures, documents, what a run captured.
var noTests = []string{"testdata", "docs", "captures", "local"}

// testedCases are the case ids that name a test in the test files under root, each with a file it is in. The directories
// named by skip, relative to root, are left out.
func testedCases(root string, skip ...string) (map[string]string, error) {
	ids := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if rel != "." && strings.HasPrefix(name, ".") || slices.Contains(noTests, name) ||
				slices.Contains(skip, filepath.ToSlash(rel)) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range caseName.FindAllSubmatch(src, -1) {
			ids[string(m[1])] = filepath.ToSlash(rel)
		}
		return nil
	})
	return ids, err
}

// caseProblems are the tested case ids that are neither gated nor left out with a reason, the ones that are in more than
// one gates file, and the ones left out that are gated after all or name no test. Of gated it is in how many each is.
func caseProblems(tested map[string]string, gated map[string]int, left map[string]string) []string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(tested)) {
		if gated[id] == 0 && left[id] == "" {
			out = append(out, id+" in "+tested[id]+" is in no gates file, so nothing says when it skips")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(gated)) {
		if gated[id] > 1 {
			out = append(out, id+" is in more than one gates file, as if it were two cases")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(left)) {
		switch {
		case gated[id] > 0:
			out = append(out, id+" is left out of the gates files and in one")
		case tested[id] == "":
			out = append(out, id+" is left out of the gates files and names no test")
		}
	}
	return out
}

func TestCaseProblems(t *testing.T) {
	root := t.TempDir()
	for path, src := range map[string]string{
		"a/a_test.go":          `t.Run("T-GCX-001", f); t.Run("T-GCX-002 "+c.name, f)`,
		"a/deep/linux_test.go": "{name: \"T-GCX-A-003\"}",
		"a/a.go":               `"T-GCX-101"`,
		"a/testdata/x_test.go": `"T-GCX-102"`,
		"captures/x_test.go":   `"T-GCX-103"`,
		".git/x_test.go":       `"T-GCX-104"`,
		"own/x_test.go":        `"T-GCX-105"`,
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tested, err := testedCases(root, "own")
	want := map[string]string{"T-GCX-001": "a/a_test.go", "T-GCX-002": "a/a_test.go", "T-GCX-A-003": "a/deep/linux_test.go"}
	if err != nil || !maps.Equal(tested, want) {
		t.Fatalf("the cases are %v, %v; want %v", tested, err, want)
	}
	all := map[string]int{"T-GCX-001": 1, "T-GCX-002": 1, "T-GCX-A-003": 1}
	for name, c := range map[string]struct {
		gated map[string]int
		left  map[string]string
		want  []string
	}{
		"every case gated": {all, nil, nil},
		"one left out": {map[string]int{"T-GCX-001": 1, "T-GCX-A-003": 1},
			map[string]string{"T-GCX-002": "pending"}, nil},
		"one in two gates files": {map[string]int{"T-GCX-001": 1, "T-GCX-002": 2, "T-GCX-A-003": 1}, nil,
			[]string{"T-GCX-002 is in more than one gates file, as if it were two cases"}},
		"one in no gates file": {map[string]int{"T-GCX-001": 1, "T-GCX-A-003": 1}, nil,
			[]string{"T-GCX-002 in a/a_test.go is in no gates file, so nothing says when it skips"}},
		"one left out and gated": {all, map[string]string{"T-GCX-001": "pending"},
			[]string{"T-GCX-001 is left out of the gates files and in one"}},
		"one left out that is gone": {all, map[string]string{"T-GCX-009": "pending"},
			[]string{"T-GCX-009 is left out of the gates files and names no test"}},
	} {
		if got := caseProblems(tested, c.gated, c.left); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems %q, want %q", name, got, c.want)
		}
	}
}

// A test named by a case id is in a gates file, whose run fails where the test skips, or is left out here with why.
func TestRepoCasesAreGated(t *testing.T) {
	paths, err := filepath.Glob("../../../testing/gates/*.txt")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no gates files: %v", err)
	}
	gated := map[string]int{}
	for _, p := range paths {
		for _, s := range repoSuites(t, filepath.Base(p)) {
			for _, id := range s.IDs {
				gated[id]++
			}
		}
	}
	// This package is left out, as most ids in its tests are made up: a case of its own, as TestRoostProvenance holds, is
	// not looked for.
	tested, err := testedCases("../../..", "internal/dev/gatecheck")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range caseProblems(tested, gated, ungated) {
		t.Error(p)
	}
}
