// SPDX-License-Identifier: BSD-3-Clause

package machines_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// freshly is the machine of name in a copy of the test roost, kept apart from the test roost's own reading.
func freshly(t *testing.T, name string, changes ...machines.Change) *machines.M {
	t.Helper()
	ms, err := machines.Of(machines.Crafted(t, changes...))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == name })
	if i < 0 {
		t.Fatalf("no machine %s", name)
	}
	return ms[i]
}

// What a caller does to the families of a machine reaches no later caller, however deep the edit.
func TestFamiliesAreCopies(t *testing.T) {
	t.Parallel()
	relay := ours(t, "relay")
	id := relay.RelayID(t)
	if id == "" {
		t.Fatal("the relay machine's family relays none: the edit below tests nothing")
	}
	family := relay.Machine.Family
	want := freshly(t, "relay").Families(t)
	pragmas := 0
	for _, c := range want.Rules[family].Fingerprint.Controllers {
		if c.Pragma != nil {
			pragmas++
		}
	}
	if heads := want.Defaults[family].Sessions.Unauthorized.V.Headers; pragmas == 0 || len(heads) == 0 || len(heads[0]) == 0 {
		t.Fatal("the relay machine's family has no pragma mark or no header to refuse with: the edits below test nothing")
	}
	for i := range 2 {
		got := relay.Families(t)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("read %d: the families differ from a fresh read of the roost", i)
		}
		p := got.Defaults[family]
		p.Relays[id] = profile.Relay{}
		p.Sessions.Unauthorized.V.Headers[0][0] = "edited"
		for _, c := range got.Rules[family].Fingerprint.Controllers {
			if c.Pragma != nil {
				*c.Pragma = !*c.Pragma
			}
		}
		delete(got.Defaults, family)
		got.Images[profile.Key{Family: "nope"}] = profile.Profile{}
	}
}

// What a caller does to the starts of a machine reaches no later caller, however deep the edit.
func TestStartsAreCopies(t *testing.T) {
	t.Parallel()
	m := ours(t, "levels")
	want := freshly(t, "levels").Starts(t)
	if len(m.On(t, "b2")) == 0 {
		t.Fatal("the levels machine starts at b2 with no switches: the edit below tests nothing")
	}
	for i := range 2 {
		got := m.Starts(t)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("read %d: the starts %+v differ from a fresh read %+v", i, got, want)
		}
		for j := range got {
			got[j].Bundle = "edited"
			if len(got[j].On) > 0 {
				got[j].On[0] = "edited"
			}
		}
		m.On(t, "b2")[0] = "edited"
	}
}

// What a caller does to a machine reaches no later caller: not to what it declares, nor to its capabilities and offers.
func TestMachinesAreCopies(t *testing.T) {
	t.Parallel()
	read := func() *machines.M {
		ms, err := machines.Of(machines.Own(t))
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "levels" })
		if i < 0 {
			t.Fatal("the test roost has no levels machine")
		}
		return ms[i]
	}
	m := read()
	family, capability, offer := m.Machine.Family, m.Capabilities[0], m.Offers[0]
	m.Machine.Family, m.Capabilities[0], m.Offers[0] = "edited", "edited", "edited"
	if m = read(); m.Machine.Family != family || m.Capabilities[0] != capability || m.Offers[0] != offer {
		t.Errorf("an edit reached a later reader: family %q, capability %q, offer %q; want %q, %q, %q",
			m.Machine.Family, m.Capabilities[0], m.Offers[0], family, capability, offer)
	}
}

// A roost other than the test roost is read for each content it has: a copy a test edits shows its edit, and the test
// roost does not.
func TestEditedRoostIsNotKept(t *testing.T) {
	t.Parallel()
	skew := func(m *machines.M) time.Duration {
		return m.Families(t).Defaults[m.Machine.Family].Relays[m.RelayID(t)].Skew.V
	}
	own := skew(ours(t, "relay"))
	edited := skew(freshly(t, "relay", machines.Replace("families/relayed.yaml", "skew: {value: 3s", "skew: {value: 5s")))
	if own != 3*time.Second || edited != 5*time.Second {
		t.Errorf("the skew is %v in the test roost and %v in the edited copy, want 3s and 5s", own, edited)
	}
	if again := skew(ours(t, "relay")); again != own {
		t.Errorf("the test roost's skew is %v after a copy was read, want %v", again, own)
	}
}

// A roost that is refused is refused each time it is asked, never answered as the test roost, whose starts it leaves
// readable.
func TestRefusedRoostStaysRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for range 2 {
		if _, err := machines.Starts(dir); err == nil {
			t.Fatal("an empty directory has starts")
		}
	}
	if starts, err := machines.Starts(""); err != nil || len(starts) == 0 {
		t.Errorf("the test roost's starts after a refused roost: %v, %v", starts, err)
	}
}

// A roost edited where it lies is read afresh: what is kept is kept by content, never by directory.
func TestRoostEditedInPlaceIsReadAgain(t *testing.T) {
	t.Parallel()
	dir := machines.Crafted(t)
	m := freshly(t, "levels")
	m.Roost = dir
	before := m.Families(t)
	starts, err := machines.Starts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := before.Defaults["zz"]; ok {
		t.Fatal("the roost holds the family the edit adds")
	}
	if len(starts) == 0 {
		t.Fatal("the roost has no start")
	}
	for _, c := range []machines.Change{machines.Write("families/zz.yaml", "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"),
		machines.Remove("machines/" + starts[0].Machine + ".yaml")} {
		if err := c(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := m.Families(t).Defaults["zz"]; !ok {
		t.Error("a family written into the roost after a read is not in the next")
	}
	if again, err := machines.Starts(dir); err == nil && reflect.DeepEqual(again, starts) {
		t.Error("a roost whose machine was removed after a read has the starts it had")
	}
}

// A capture of one of tyto's own machines is the one a fresh build writes, and each caller gets a directory of its own.
func TestCrawlsAreCopies(t *testing.T) {
	t.Parallel()
	m := ours(t, "relay")
	want := m.Capture(t, fixtures.CrawlDir, m.Tree(t))
	first := m.Crawl(t, fixtures.CrawlDir)
	if err := os.WriteFile(filepath.Join(first, "edited"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again := m.Crawl(t, fixtures.CrawlDir)
	if first == again || !reflect.DeepEqual(tree(t, again), tree(t, want)) {
		t.Error("a second crawl shares the first's directory, or differs from a fresh build")
	}
	if early := m.Crawl(t, fixtures.CrawlDir, "early"); reflect.DeepEqual(tree(t, early), tree(t, want)) {
		t.Error("a crawl with a switch on is the crawl without it")
	}
	edited, oracle := *ours(t, "relay"), *m.Machine // copies: the machines Named gives are the process's
	oracle.Resources = oracle.Resources[:len(oracle.Resources)-1]
	edited.Machine = &oracle
	if reflect.DeepEqual(tree(t, edited.Crawl(t, fixtures.CrawlDir)), tree(t, want)) {
		t.Error("a crawl of a machine its case changed is the crawl of the machine as its file has it")
	}
}

// A capture of a crawl built before is refused, as the first was not, once the roost it is taken into is broken.
func TestCapturedReadsTheRoost(t *testing.T) {
	t.Parallel()
	capture := machines.Captured("relay", "a", "relayed")
	machines.Crafted(t, capture)
	broken := machines.Crafted(t, func(dir string) error {
		return os.WriteFile(filepath.Join(dir, "machines", "zz.yaml"), []byte("{"), 0o600)
	})
	if err := capture(broken); err == nil {
		t.Error("a crawl was captured into a broken roost")
	}
}

// tree is every file under dir, by its path there.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
