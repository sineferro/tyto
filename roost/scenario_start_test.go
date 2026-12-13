// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

// startRoost is a roost of the machine m1 on the tree p1, whose capture turns on m1's switch s1 and which can reset, with
// the bundles b1 and b2 when two is set, and the machine bare, which has no tree.
func startRoost(t testing.TB, two bool) *roost.Roost {
	t.Helper()
	const set = "controllers/ctl/L1.yaml"
	edits := map[string]string{set: strings.Replace(tree[set], "captures: [{machine: m1}]",
		"captures: [{machine: m1, on: [s1]}]", 1) + "capabilities:\n  reset: {}\n"}
	if two {
		edits["bundles/b2.yaml"] = tree["bundles/b1.yaml"]
	}
	files := platformAt("p1", edits)
	files["machines/m1.yaml"] += "switches: [s1]\n"
	files["machines/bare.yaml"] = root
	files["scenarios/s.yaml"] = scWith("start: {bundle: b2}\n")
	r, err := roost.Open(made(t, files))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// scWith is a scenario of one request, with the head's lines before its steps.
func scWith(head string) string {
	return scHead + head + strings.TrimPrefix(scReq(scRead), scHead)
}

func startScenario(t *testing.T, head string) *roost.Scenario {
	t.Helper()
	s, err := roost.ReadScenario([]byte(scWith(head)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStartOf(t *testing.T) {
	t.Run("T-MODEL-336", func(t *testing.T) {
		for _, c := range []struct {
			name, head, machine, tree string
			two                       bool
			want                      roost.Launch
			ok                        bool
		}{
			{"the machine's own start wins over the scenario's", "start: {bundle: b2}\nmachines:\n  m1: {start: {bundle: b1}}\n",
				"m1", "p1", true, roost.Launch{Tree: "p1", Bundle: "b1", Machine: "m1", On: []string{"s1"}}, true},
			{"the scenario's start serves a machine it has no entry for",
				"start: {bundle: b2}\nmachines:\n  other: {start: {bundle: b1}}\n",
				"m1", "p1", true, roost.Launch{Tree: "p1", Bundle: "b2", Machine: "m1", On: []string{"s1"}}, true},
			{"an entry with no start leaves the scenario's", "start: {bundle: b2}\nmachines:\n  m1: {with: {}}\n",
				"m1", "p1", true, roost.Launch{Tree: "p1", Bundle: "b2", Machine: "m1", On: []string{"s1"}}, true},
			{"the tree's only bundle, when nothing names one", "", "m1", "p1", false,
				roost.Launch{Tree: "p1", Bundle: "b1", Machine: "m1", On: []string{"s1"}}, true},
			{"a tree of several bundles and no start is none", "", "m1", "p1", true, roost.Launch{}, false},
			{"a machine with no tree starts on no bundle, whatever is named", "start: {bundle: b2}\n", "bare", "", true,
				roost.Launch{Machine: "bare"}, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, ok, err := startRoost(t, c.two).StartOf(startScenario(t, c.head), c.machine, c.tree)
				if err != nil || ok != c.ok || got.Tree != c.want.Tree || got.Bundle != c.want.Bundle ||
					got.Machine != c.want.Machine || !slices.Equal(got.On, c.want.On) {
					t.Errorf("StartOf = %+v, %v, %v; want %+v, %v", got, ok, err, c.want, c.ok)
				}
			})
		}
		t.Run("a start the tree lacks is an error, not a launch", func(t *testing.T) {
			_, ok, err := startRoost(t, false).StartOf(startScenario(t, "start: {bundle: b9}\n"), "m1", "p1")
			if err == nil || ok {
				t.Errorf("StartOf = %v, %v; want an error", ok, err)
			}
		})
		t.Run("a tree the roost lacks is an error", func(t *testing.T) {
			if _, ok, err := startRoost(t, false).StartOf(startScenario(t, ""), "m1", "none"); err == nil || ok {
				t.Errorf("StartOf = %v, %v; want an error", ok, err)
			}
		})
	})
}

func TestScenarioNamed(t *testing.T) {
	r := startRoost(t, true)
	t.Run("a scenario of the roost reads as EachScenario reads it", func(t *testing.T) {
		s, err := r.Scenario("s")
		if err != nil || s.Start == nil || s.Start.Bundle != "b2" {
			t.Errorf("Scenario(s) = %+v, %v; want its start b2", s, err)
		}
	})
	t.Run("a name the roost lacks, or no name, is missing", func(t *testing.T) {
		for _, name := range []string{"nope", "", "../machines/m1", "a/b", ".s", "./s", "S"} {
			if _, err := r.Scenario(name); !errors.Is(err, yamlread.ErrMissing) {
				t.Errorf("Scenario(%q) = %v, want ErrMissing", name, err)
			}
		}
	})
	t.Run("a scenarios directory outside the layout is refused, not missing", func(t *testing.T) {
		files := platformAt("p1", nil)
		files["scenarios/s.yaml"], files["scenarios/notes.txt"] = scWith(""), "x"
		stray, err := roost.Open(made(t, files))
		if err != nil {
			t.Fatal(err)
		}
		defer stray.Close()
		if _, err := stray.Scenario("s"); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Scenario(s) = %v, want ErrLayout", err)
		}
	})
	t.Run("a roost with no scenarios has none to read", func(t *testing.T) {
		bare, err := roost.Open(made(t, platformAt("p1", nil)))
		if err != nil {
			t.Fatal(err)
		}
		defer bare.Close()
		if _, err := bare.Scenario("s"); !errors.Is(err, yamlread.ErrMissing) {
			t.Errorf("Scenario(s) = %v, want ErrMissing", err)
		}
	})
}

func TestOffered(t *testing.T) {
	r := startRoost(t, false)
	table, err := profile.Families(r.Families())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"m1": true, "bare": false} {
		o, err := r.Machine(name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Offered(o, table)
		if err != nil || slices.Contains(got, "reset") != want {
			t.Errorf("%s offers %v, %v; want reset %v, as its tree has it", name, got, err, want)
		}
	}
}

func FuzzScenarioName(f *testing.F) {
	for _, s := range []string{"s", "nope", "", "../machines/m1", "a/b", ".s", "./s", "S", "s.yaml", "s\x00"} {
		f.Add(s)
	}
	r := startRoost(f, true)
	f.Fuzz(func(t *testing.T, name string) {
		s, err := r.Scenario(name)
		if (err == nil) != (name == "s") || err == nil && s.Start == nil {
			t.Errorf("Scenario(%q) = %v, %v; only s reads", name, s, err)
		}
	})
}
