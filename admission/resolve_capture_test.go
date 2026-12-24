// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
)

// machineStore is the capture a start of machine name serves, replayed, as Resolve imports it from the roost at dir.
func machineStore(t *testing.T, dir, name string) *importer.Store {
	t.Helper()
	res, err := admission.Resolve(openRoost(t, dir), admission.Request{Capture: &admission.Capture{Machine: name}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Store()
}

// The capture a machine resolves to is the one the importer makes of the machine's dump: a session the crawler made is
// dropped, and the resources are in its order, whatever order the machine lists them in.
func TestCaptureIsTheImporters(t *testing.T) {
	t.Parallel()
	const stage = "machines/stage.yaml"
	extra := "  - path: /redfish/v1/SessionService/Sessions/1\n    style: bmc\n    allow: GET\n    body: {Name: Session}\n"
	at := "  - path: /redfish/v1/Systems\n"
	for name, change := range map[string]machines.Change{
		"after":  machines.Replace(stage, at, extra+at),
		"before": machines.Replace(stage, "  - path: /redfish/v1/Systems/1\n", extra+"  - path: /redfish/v1/Systems/1\n"),
	} {
		t.Run("the extra resources listed "+name, func(t *testing.T) {
			dir := machines.Crafted(t, change)
			ms, err := machines.Of(dir)
			if err != nil {
				t.Fatal(err)
			}
			m := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "stage" })]
			got := machineStore(t, dir, "stage")
			x, err := m.Machine.Expand(nil)
			if err != nil {
				t.Fatal(err)
			}
			want, _, err := importer.ImportRecords(machines.Records(x), importer.Options{Family: m.Machine.Family,
				Families: m.Families(t)})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Resources(), want.Resources()) {
				t.Errorf("the resolved capture holds %d resources, the importer's %d", len(got.Resources()),
					len(want.Resources()))
			}
			if _, ok := got.Resource("/redfish/v1/SessionService/Sessions/1"); ok {
				t.Error("a session the crawler made was resolved")
			}
			if n := len(got.Resources()); n != len(x.Resources)-1 {
				t.Errorf("%d resources of the %d the machine serves, want one fewer", n, len(x.Resources))
			}
			byPath := func(a, b importer.Resource) int { return strings.Compare(a.Path, b.Path) }
			if !slices.IsSortedFunc(got.Resources(), byPath) {
				t.Error("the resolved capture is not in the importer's order")
			}
		})
	}
}

// What a machine resolves to is what the importer makes of the capture its fixtures write of it: the same paths,
// answers, bodies, controllers and forms of its failures, and the paths of its resources. A failure dropped would leave
// a path found that the capture answers with an error, and the ownership the importer reads from it.
func TestCaptureIsTheFixtures(t *testing.T) {
	t.Parallel()
	type answer struct {
		Path    string
		Status  int
		Body    string
		Ctl     string
		Form    importer.BodyClass
		Headers []string
	}
	project := func(rs []importer.Resource) []answer {
		out := make([]answer, len(rs))
		for i, r := range rs {
			out[i] = answer{Path: r.Path, Status: r.Status, Body: string(r.Body), Ctl: string(r.Controller), Form: r.Form}
			for _, h := range r.Headers {
				out[i].Headers = append(out[i].Headers, h.Name)
			}
		}
		slices.SortFunc(out, func(a, b answer) int { return cmp.Compare(a.Path, b.Path) })
		return out
	}
	paths := func(rs []importer.Resource) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.Path
		}
		return out
	}
	ms, err := machines.Of(machines.Own(t))
	if err != nil {
		t.Fatal(err)
	}
	failing := 0
	for _, m := range ms {
		t.Run(m.Name, func(t *testing.T) {
			got := machineStore(t, machines.Own(t), m.Name)
			tree, err := m.TreeOf()
			if err != nil {
				t.Fatal(err)
			}
			want, _, err := importer.Import(m.Capture(t, fixtures.CrawlDir, tree),
				importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
			if err != nil {
				t.Fatal(err)
			}
			// The crawl's own answers to the seeds a machine lacks are failures of the fixtures alone.
			declared := slices.DeleteFunc(want.Failures(), func(r importer.Resource) bool {
				return !slices.ContainsFunc(m.Machine.Failures, func(f machinefile.Failure) bool { return f.Path == r.Path })
			})
			if g, w := project(got.Failures()), project(declared); !reflect.DeepEqual(g, w) {
				t.Errorf("the resolved capture's failures are %+v, the fixtures' %+v", g, w)
			}
			if len(got.Failures()) > 0 {
				failing++
			}
			// Every resource the machine serves is resolved, which the crawl does not fetch where no link it follows
			// reaches it.
			unreached := m.Unreached(t)
			for _, p := range unreached {
				if _, ok := got.Resource(p); !ok {
					t.Errorf("the resolved capture lacks %s, which the machine serves", p)
				}
			}
			reached := slices.DeleteFunc(paths(got.Resources()), func(p string) bool { return slices.Contains(unreached, p) })
			if w := paths(want.Resources()); !slices.Equal(reached, w) {
				t.Errorf("the resolved capture's resources are %v, the fixtures' %v", reached, w)
			}
		})
	}
	if failing == 0 {
		t.Error("no machine of the roost has a failure, so nothing was compared")
	}
}
