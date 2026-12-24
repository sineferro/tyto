// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/testing/machines"
)

func TestCrafted(t *testing.T) {
	t.Parallel()
	const file = "machines/plain.yaml"
	t.Run("a copy takes the changes in order and leaves tyto's own roost as it was", func(t *testing.T) {
		own, err := os.ReadFile(filepath.Join(machines.Own(t), file))
		if err != nil {
			t.Fatal(err)
		}
		dir := machines.Crafted(t, machines.Replace(file, "family: plain", "family: other"),
			machines.Replace(file, "family: other", "family: last"), machines.Write("scenarios/new.yaml", "body"),
			machines.Rename("scenarios/new.yaml", "scenarios/moved.yaml"))
		got, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Replace(string(own), "family: plain", "family: last", 1); string(got) != want {
			t.Errorf("the copy's machine differs from the roost's with its family replaced")
		}
		if moved, err := os.ReadFile(filepath.Join(dir, "scenarios", "moved.yaml")); err != nil || string(moved) != "body" {
			t.Errorf("the written, renamed file: %q, %v", moved, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "scenarios", "new.yaml")); err == nil {
			t.Error("the renamed file is still where it was")
		}
		if again, err := os.ReadFile(filepath.Join(machines.Own(t), file)); err != nil || string(again) != string(own) {
			t.Error("a change reached tyto's own roost")
		}
	})
	t.Run("a change that cannot be made is an error", func(t *testing.T) {
		dir := machines.Crafted(t)
		for name, c := range map[string]machines.Change{
			"text the file lacks":         machines.Replace(file, "HUNTER2", "x"),
			"text the file holds twice":   machines.Replace(file, "path:", "x"),
			"a file that is not there":    machines.Replace("machines/absent.yaml", "a", "b"),
			"a file the roost has":        machines.Write(file, "body"),
			"a place the roost has":       machines.Rename("scenarios/client.yaml", file),
			"a file that is not there to": machines.Rename("scenarios/absent.yaml", "scenarios/other.yaml"),
		} {
			if err := c(dir); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

// A machine of a copy that holds its platform tree alone is the one of the whole roost, with the same starts; a change that
// touches what the copy leaves out fails the test rather than go unread.
func TestCraftedNamed(t *testing.T) {
	t.Parallel()
	same := func(string) error { return nil }
	whole, err := machines.Of(machines.Crafted(t, same))
	if err != nil {
		t.Fatal(err)
	}
	startsOf := func(m *machines.M) []roost.Launch {
		all, err := machines.Starts(m.Roost)
		if err != nil {
			t.Fatalf("machine %s: %v", m.Name, err)
		}
		var out []roost.Launch
		for _, s := range all {
			if s.Machine == m.Name {
				out = append(out, s)
			}
		}
		return out
	}
	for _, want := range whole {
		got := machines.CraftedNamed(t, want.Name, same)
		if !reflect.DeepEqual(startsOf(got), startsOf(want)) {
			t.Errorf("machine %s starts at %+v, want %+v", want.Name, startsOf(got), startsOf(want))
		}
		if want.Roost = got.Roost; !reflect.DeepEqual(got, want) {
			t.Errorf("machine %s differs from the whole roost's", want.Name)
		}
	}
	for name, c := range map[string]machines.Change{
		"a scenario":            machines.Replace("scenarios/client.yaml", "kind: Scenario", "kind: Scenario # edited"),
		"another machine":       machines.Remove("machines/plain.yaml"),
		"another platform tree": machines.Rename("platforms/levels/topology.yaml", "platforms/levels/moved.yaml"),
	} {
		machines.Crafted(t, c)
		if !failsOn(&fatal{TB: t}, func(tb testing.TB) { machines.CraftedNamed(tb, "relay", c) }) {
			t.Errorf("a change to %s, which the copy leaves out, passes", name)
		}
	}
}

func TestCut(t *testing.T) {
	t.Parallel()
	const file = "families/relayed.yaml"
	read := func(dir string) string {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	t.Run("the text from the first mark to the second is gone, and the second stays", func(t *testing.T) {
		dir := machines.Crafted(t)
		head, _, _ := strings.Cut(read(dir), "  relays:\n")
		if err := machines.Cut(file, "  relays:\n", "  writes:\n")(dir); err != nil {
			t.Fatal(err)
		}
		got := read(dir)
		if strings.Contains(got, "  relays:\n") || !strings.Contains(got, "  writes:\n    precondition:") ||
			!strings.HasPrefix(got, head) {
			t.Errorf("the file after the cut is\n%s", got)
		}
	})
	t.Run("a mark the file lacks or holds twice, or marks the wrong way round, is an error", func(t *testing.T) {
		dir := machines.Crafted(t)
		for name, c := range map[string]machines.Change{
			"a first mark it lacks":  machines.Cut(file, "HUNTER2", "  writes:\n"),
			"a second mark it lacks": machines.Cut(file, "  relays:\n", "HUNTER2"),
			"a mark it holds twice":  machines.Cut(file, "from: manual", "  writes:\n"),
			"marks the wrong way":    machines.Cut(file, "  writes:\n", "  relays:\n"),
		} {
			if err := c(dir); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

// A machine's relayed controller is the one its family relays, and a roost crafted to give it another id gives that
// one throughout: the family, the machine and its platform tree load with no other.
func TestRelayedAs(t *testing.T) {
	t.Parallel()
	relayOf := func(t *testing.T, dir, name string) *machines.M {
		t.Helper()
		ms, err := machines.Of(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			if m.Name == name {
				return m
			}
		}
		t.Fatalf("no machine %s", name)
		return nil
	}
	if got := ours(t, "relay").RelayID(t); got != "satellite" {
		t.Errorf("the test roost's relayed controller is %q, want satellite", got)
	}
	if got := ours(t, "plain").RelayID(t); got != "" {
		t.Errorf("a machine whose family relays none has the relayed controller %q, want none", got)
	}
	for _, id := range []string{"zz1", "aa1"} {
		m := relayOf(t, machines.Crafted(t, machines.RelayedAs(id)...), "relay")
		if got := m.RelayID(t); got != id {
			t.Errorf("RelayedAs(%s): the relayed controller is %q", id, got)
		}
		for _, bundle := range m.Bundles(t) {
			if _, ok := m.PlatformAt(t, bundle).Sets[id]; !ok {
				t.Errorf("RelayedAs(%s): the platform at %s has no controller set of that id", id, bundle)
			}
		}
	}
}

// TestRelayIDs pins that every controller the family relays is listed, in id order, and that one relayed controller is
// still the machine's RelayID.
func TestRelayIDs(t *testing.T) {
	t.Parallel()
	two := machines.Crafted(t, machines.Replace("families/relayed.yaml", "  relays:\n    satellite:\n",
		"  relays:\n    another: {}\n    satellite:\n"))
	ms, err := machines.Of(two)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ms {
		if m.Name == "relay" {
			got = m.RelayIDs(t)
		}
	}
	if !slices.Equal(got, []string{"another", "satellite"}) {
		t.Errorf("RelayIDs of a family relaying two = %v", got)
	}
	if one := ours(t, "relay").RelayIDs(t); !slices.Equal(one, []string{"satellite"}) {
		t.Errorf("RelayIDs of the relay machine = %v, want its one controller", one)
	}
	if none := ours(t, "plain").RelayIDs(t); len(none) != 0 {
		t.Errorf("RelayIDs of a family relaying none = %v", none)
	}
}
