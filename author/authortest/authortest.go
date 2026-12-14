// SPDX-License-Identifier: BSD-3-Clause

// Package authortest builds the roosts the authoring aids are tried on: an empty roost holding the families of tyto's own
// test roost and a sanitized capture of one of its machines, made as the tools make one, report included.
package authortest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// Roost is a new roost whose families are the test roost's, holding the sanitized capture name of machine, with its
// report beside it.
func Roost(tb testing.TB, machine, name string) string {
	tb.Helper()
	dir := Empty(tb)
	Capture(tb, dir, machine, name)
	return dir
}

// Empty is a new roost holding the test roost's families and nothing else.
func Empty(tb testing.TB) string {
	tb.Helper()
	dir := filepath.Join(tb.TempDir(), "roost")
	if err := roost.Init(dir); err != nil {
		tb.Fatal(err)
	}
	own := filepath.Join(machines.Own(tb), "families")
	es, err := os.ReadDir(own)
	if err != nil {
		tb.Fatal(err)
	}
	for _, e := range es {
		data, err := os.ReadFile(filepath.Join(own, e.Name()))
		if err != nil {
			tb.Fatal(err)
		}
		write(tb, filepath.Join(dir, "families", e.Name()), data)
	}
	return dir
}

// Capture adds to the roost at dir the sanitized capture name of the test roost's machine, with the switches on turned on,
// and its report beside it.
func Capture(tb testing.TB, dir, machine, name string, on ...string) {
	tb.Helper()
	m := machines.Named(tb, machine)
	capture(tb, dir, m, name, m.Machine.Family, on...)
}

// CaptureAs is Capture of a run that recorded family in place of the machine's, none when it is empty, as an older run,
// or one given the wrong --family, did.
func CaptureAs(tb testing.TB, dir, machine, name, family string) {
	tb.Helper()
	capture(tb, dir, machines.Named(tb, machine), name, family)
}

// CaptureOf is Capture of the machine of the roost at from, a copy of the test roost that has been changed.
func CaptureOf(tb testing.TB, dir, from, machine, name string, on ...string) {
	tb.Helper()
	m := of(tb, from, machine)
	capture(tb, dir, m, name, m.Machine.Family, on...)
}

// CaptureOff is CaptureOf of the machine with its host off, in its host-off form: its dark controllers' resources gone
// and its host-off edits made.
func CaptureOff(tb testing.TB, dir, from, machine, name string) {
	tb.Helper()
	m := of(tb, from, machine)
	tree := m.Tree(tb)
	if err := tree.Shut([]byte(`{"error":"off"}`)); err != nil {
		tb.Fatal(err)
	}
	captureTree(tb, dir, tree, name, m.Machine.Family)
}

// of is the machine of the roost at from.
func of(tb testing.TB, from, machine string) *machines.M {
	tb.Helper()
	ms, err := machines.Of(from)
	if err != nil {
		tb.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == machine })
	if i < 0 {
		tb.Fatalf("authortest: no machine %s", machine)
	}
	return ms[i]
}

func capture(tb testing.TB, dir string, m *machines.M, name, family string, on ...string) {
	tb.Helper()
	captureTree(tb, dir, m.Tree(tb, on...), name, family)
}

func captureTree(tb testing.TB, dir string, tree *build.Tree, name, family string) {
	tb.Helper()
	s := fixtures.SanitizedTree(tb, fixtures.CaptureDir, tree, fixtures.Tree{Seed: 7, Now: machines.Crawled, Family: family})
	out := filepath.Join(dir, roost.SanitizedDir)
	if err := os.MkdirAll(out, 0o750); err != nil {
		tb.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(out, name), os.DirFS(s.Dir)); err != nil {
		tb.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(filepath.Dir(s.Dir), "report.json"))
	if err != nil {
		tb.Fatal(err)
	}
	write(tb, filepath.Join(out, name+".sanitize-report.json"), report)
}

// Tag records the named states the sanitized capture name of the roost at dir shows, as a run given them does.
func Tag(tb testing.TB, dir, name string, states ...string) {
	tb.Helper()
	file := filepath.Join(dir, roost.SanitizedDir, name, "capture.json")
	data, err := os.ReadFile(file)
	if err != nil {
		tb.Fatal(err)
	}
	c := map[string]any{}
	if err := json.Unmarshal(data, &c); err != nil {
		tb.Fatal(err)
	}
	c["states"] = states
	if data, err = json.Marshal(c); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(file, append(data, '\n'), 0o600); err != nil {
		tb.Fatal(err)
	}
}

// write puts data in a new file where the test says, which gosec reads as a path that came in from outside.
func write(tb testing.TB, path string, data []byte) {
	tb.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // a test helper
		tb.Fatal(err)
	}
}
