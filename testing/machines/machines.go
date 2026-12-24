// SPDX-License-Identifier: BSD-3-Clause

// Package machines runs a case on every one of tyto's own artificial machines that has what it needs. A machine is
// built from its file alone, never from the simulator's copy of a fact, so it stays an independent oracle.
package machines

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/roost/errobj"
	"github.com/sineferro/tyto/testing/build"
	"github.com/sineferro/tyto/testing/fixtures"
)

// Records are the answers of x as records hold them, the failures' error objects built.
func Records(x *roost.Expanded) []answerer.Record { return x.Records(errobj.For(x)) }

// M is one machine a case runs on, with the capabilities its platform tree switches on, and what it offers a case.
type M struct {
	Name         string
	Roost        string // the directory of the roost the machine is in
	Machine      *roost.Oracle
	Capabilities []string
	Offers       []string // the features of its shape and the needs of its platform tree, as roost.Offers derives them
}

// Platform is the need a machine meets when it names a platform tree.
const Platform = "platform"

// Has says whether the machine has each of needs: a feature of its shape, a capability of its platform tree, or the
// platform tree itself.
func (m *M) Has(needs ...string) bool {
	return !slices.ContainsFunc(needs, func(n string) bool {
		if n == Platform {
			return m.Machine.Platform == ""
		}
		return !slices.Contains(m.Offers, n)
	})
}

// Tree is the machine's tree with the switches on turned on.
func (m *M) Tree(t testing.TB, on ...string) *build.Tree {
	t.Helper()
	tree, err := m.TreeOf(on...)
	if err != nil {
		t.Fatalf("machine %s: %v", m.Name, err)
	}
	return tree
}

// TreeOf is Tree, with an error for a switch the machine lacks, or a tree that does not build, in place of a failed test.
func (m *M) TreeOf(on ...string) (*build.Tree, error) {
	x, err := m.Machine.Expand(on)
	if err != nil {
		return nil, fmt.Errorf("does not expand: %w", err)
	}
	tree, err := build.New(x)
	if err != nil {
		return nil, fmt.Errorf("does not build: %w", err)
	}
	return tree, nil
}

// The lookups answer from the machine file alone, in its default variant (no switch on), by the DMTF schema each
// resource is built as and the controller that owns it. A path the machine lacks is "": a case that needs it asks
// Each for the feature first.

// Path is the path of the i-th resource, in file order, built as the DMTF schema kind (ComputerSystem, Port).
func (m *M) Path(kind string, i int) string { return at(m.paths(kind, nil, false), i) }

// System is the first computer system a controller reached directly owns.
func (m *M) System() string { return at(m.paths("ComputerSystem", direct, false), 0) }

// Manager is the first manager a controller reached directly owns.
func (m *M) Manager() string { return at(m.paths("Manager", direct, false), 0) }

// Chassis is the first chassis a controller reached directly owns.
func (m *M) Chassis() string { return at(m.paths("Chassis", direct, false), 0) }

// Inventory is the first firmware inventory entry a controller reached directly owns.
func (m *M) Inventory() string { return at(m.paths("SoftwareInventory", direct, false), 0) }

// Relayed is the i-th computer system a relayed controller owns: one that goes dark with the host off.
func (m *M) Relayed(i int) string { return m.Behind("ComputerSystem", i) }

// Behind is the i-th resource built as kind that a relayed controller owns, or "". A resource below another of its kind
// is that one's settings object, not a member.
func (m *M) Behind(kind string, i int) string { return at(m.paths(kind, dark, true), i) }

// Ports is the path of the i-th port, whichever controller owns it.
func (m *M) Ports(i int) string { return m.Path("Port", i) }

// direct and dark pick the resources a controller reached directly owns, and those a relayed one does.
func direct(relayed bool) bool { return !relayed }
func dark(relayed bool) bool   { return relayed }

func at(paths []string, i int) string {
	if i < 0 || i >= len(paths) {
		return ""
	}
	return paths[i]
}

// paths are the paths of the resources built as kind, in file order, those of the controllers keep accepts, or all of
// them when it is nil; a controller is relayed when it goes dark with the host off. Members only leaves out a resource
// below another of its kind.
func (m *M) paths(kind string, keep func(relayed bool) bool, members bool) []string {
	x, err := m.Machine.Expand(nil)
	if err != nil {
		return nil // no switch is asked for, so the machine, read whole, always expands
	}
	var gone []string
	if m.Machine.HostOff != nil {
		gone = m.Machine.HostOff.Dark
	}
	own := map[string]bool{}
	for _, r := range x.Resources {
		own[r.Path] = r.Build == kind
	}
	var out []string
	for _, r := range x.Resources {
		if r.Build == kind && (!members || !own[path.Dir(r.Path)]) && (keep == nil || keep(slices.Contains(gone, r.Style))) {
			out = append(out, r.Path)
		}
	}
	return out
}

// Crawled is when the captures of a machine are taken.
var Crawled = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// Capture writes a capture of the machine's tree in form to a new path under the test's directory, and returns it.
func (m *M) Capture(t testing.TB, form fixtures.Form, tree *build.Tree) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	if _, err := fixtures.BuildTree(out, form, tree, fixtures.Tree{Seed: 7, Now: Crawled}); err != nil {
		t.Fatalf("machine %s builds no capture: %v", m.Name, err)
	}
	return out
}

// Crawl is Capture of the machine's tree with the switches on turned on. A capture of one of tyto's own machines, which
// no case changes, is built once for the process, and each caller gets a copy of its own.
func (m *M) Crawl(t testing.TB, form fixtures.Form, on ...string) string {
	t.Helper()
	return m.once(t, fmt.Sprintf("crawl %d", form), on, func(out string) error {
		tree, err := m.TreeOf(on...)
		if err == nil {
			_, err = fixtures.BuildTree(out, form, tree, fixtures.Tree{Seed: 7, Now: Crawled})
		}
		return err
	})
}

// Sanitized is the directory of a capture of the machine's tree with the switches on turned on, built in form, which is
// CaptureDir or CaptureDirPasses, and sanitized clean, as fixtures.SanitizedTree makes one. One of tyto's own machines is
// built and sanitized once for the process, and each caller gets a copy of its own.
func (m *M) Sanitized(t testing.TB, form fixtures.Form, on ...string) string {
	t.Helper()
	return m.once(t, fmt.Sprintf("sanitized %d", form), on, func(out string) error {
		tree, err := m.TreeOf(on...)
		if err != nil {
			return err
		}
		return os.CopyFS(out, os.DirFS(fixtures.SanitizedTree(t, form, tree, fixtures.Tree{Seed: 7, Now: Crawled}).Dir))
	})
}

// once is the directory build writes, new under the test's, built once for the process for one of tyto's own machines.
func (m *M) once(t testing.TB, what string, on []string, build func(out string) error) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	err := error(nil)
	if key, ok := m.content(); ok {
		err = BuiltOnce(fmt.Sprintf("%s %s %s %q", what, m.Name, key, on), out, build)
	} else {
		err = build(out)
	}
	if err != nil {
		t.Fatalf("machine %s builds no capture: %v", m.Name, err)
	}
	return out
}

// content names what a capture of one of tyto's own machines is made of: its file, and the machine as the caller holds
// it, which a case may have changed. A machine of another roost, or one that cannot be named, is built each time.
func (m *M) content() (string, bool) {
	own, err := OwnDir()
	if err != nil || filepath.Clean(m.Roost) != own {
		return "", false
	}
	src, err := os.ReadFile(filepath.Join(own, "machines", m.Name+".yaml"))
	if err != nil {
		return "", false
	}
	held, err := json.Marshal(m.Machine)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%x %x", sha256.Sum256(src), sha256.Sum256(held)), true
}

// read is the machines of the roost at dir, in name order, each with its platform tree's capabilities.
func read(dir string) ([]*M, error) {
	r, err := roost.Open(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	table, err := profile.Families(r.Families())
	if err != nil {
		return nil, err
	}
	var out []*M
	err = r.EachMachine(func(name string, m *roost.Oracle) error {
		var caps []string
		if m.Platform != "" {
			var err error
			if caps, err = r.Capabilities(m.Platform); err != nil {
				return err
			}
		}
		out = append(out, &M{Name: name, Roost: dir, Machine: m, Capabilities: caps, Offers: roost.Offers(m, table, caps)})
		return nil
	})
	return out, err
}

// Of is the machines of the roost at dir, in name order, each with its platform tree's capabilities: read once for each
// content the roost has had, and each caller gets copies of its own.
func Of(dir string) ([]*M, error) {
	ms, err := roosts.of(dir)
	for _, m := range ms {
		m.Roost = dir
	}
	return ms, err
}

var roosts = byContent[[]*M]{read: read, copy: func(ms []*M) []*M {
	out := make([]*M, len(ms))
	for i, m := range ms {
		c := *m
		c.Machine, c.Capabilities, c.Offers = m.Machine.Clone(), slices.Clone(m.Capabilities), slices.Clone(m.Offers)
		out[i] = &c
	}
	return out
}}

// Own is tyto's own test roost as a case reads it: a read-only copy of the roost in the repository with the machine made
// from the DMTF mockup added, which the repository does not hold. A case that changes the roost changes a copy of this
// one (Crafted). Where the copy cannot be made, the test fails.
func Own(tb testing.TB) string {
	tb.Helper()
	dir, err := OwnDir()
	if err != nil {
		tb.Fatalf("machines: the test roost: %v", err)
	}
	return dir
}

// OwnDir is the directory Own names, for a caller with no test to fail.
func OwnDir() (string, error) { return testRoost() }

// Prepare is dir, or when dir is tyto's own test roost in the repository, the copy of it Own names, which holds the machine
// the repository does not.
func Prepare(dir string) (string, error) {
	given, err := os.Stat(dir)
	if err != nil {
		return dir, nil
	}
	if repo, err := os.Stat(own()); err != nil || !os.SameFile(given, repo) {
		return dir, nil
	}
	return testRoost()
}

// own is the test roost of the module under test, empty where the process did not start within one: another module that
// takes this package from its release has a test roost of its own.
func own() string { return ownRoost }

// ownRoost is found before a test can change the working directory, which go test makes the package's.
var ownRoost = func() string {
	dir, err := os.Getwd()
	for err == nil {
		at := filepath.Join(dir, "testing", "roost")
		if _, err := os.Stat(filepath.Join(at, "roost.yaml")); err == nil {
			return at
		}
		if dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	return ""
}()

// ownRead is tyto's own machines, read once.
var ownRead struct {
	once     sync.Once
	machines []*M
	err      error
}

// machinesOf is tyto's own machines, read once.
func machinesOf() ([]*M, error) {
	ownRead.once.Do(func() {
		dir, err := OwnDir()
		if err != nil {
			ownRead.err = err
			return
		}
		ownRead.machines, ownRead.err = read(dir)
	})
	return ownRead.machines, ownRead.err
}

// Named is tyto's own machine of that name, for a case about one machine alone.
func Named(t testing.TB, name string) *M {
	t.Helper()
	ms, err := machinesOf()
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ms, func(m *M) bool { return m.Name == name }); i >= 0 {
		return ms[i]
	}
	t.Fatalf("machines: no machine %s", name)
	return nil
}

// Each runs run as a subtest machine=<name> on each machine that has every need, and lists the others as n/a. A case
// no machine has the needs of fails, so none passes on no machine at all.
func Each(t *testing.T, needs []string, run func(t *testing.T, m *M)) {
	t.Helper()
	ms, err := machinesOf()
	if err != nil {
		t.Fatal(err)
	}
	var on, na []*M
	for _, m := range ms {
		if m.Has(needs...) {
			on = append(on, m)
		} else {
			na = append(na, m)
		}
	}
	for _, m := range na {
		t.Logf("n/a: %s", m.Name)
	}
	if len(on) == 0 {
		t.Fatalf("no machine has %v", needs)
	}
	for _, m := range on {
		t.Run("machine="+m.Name, func(t *testing.T) { run(t, m) })
	}
}

// Sample is Each for a case that holds of every machine alike: it runs on the first machine of each family that has
// every need, first in the roost's file order, so a break peculiar to one family is still seen. The rest are not listed.
func Sample(t *testing.T, needs []string, run func(t *testing.T, m *M)) {
	t.Helper()
	ms, err := machinesOf()
	if err != nil {
		t.Fatal(err)
	}
	var on []*M
	for _, m := range ms {
		if m.Has(needs...) && !slices.ContainsFunc(on, func(o *M) bool { return o.Machine.Family == m.Machine.Family }) {
			on = append(on, m)
		}
	}
	if len(on) == 0 {
		t.Fatalf("no machine has %v", needs)
	}
	for _, m := range on {
		t.Run("machine="+m.Name, func(t *testing.T) { run(t, m) })
	}
}
