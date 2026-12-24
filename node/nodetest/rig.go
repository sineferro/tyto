// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/testing/local"
)

// Rig is what a test holds of a node before its start is resolved: the settings that name no type of node's, the capture
// a test imported, the families it is served on, and the platform tree and bundle it is modelled on. A package that sees
// node embeds it in a rig of its own, which holds the rest of the settings and builds the node.
type Rig struct {
	RedfishAddr string
	AdminAddr   string
	AdminToken  string
	Seed        []byte
	Accounts    []controller.Account
	Generated   bool
	Index       int
	Log         *GuardedBuffer

	Capture   *importer.Store
	Profiles  profile.Table
	Platform  string // the platform tree to model the capture on; none replays
	Bundle    string
	PinWrites bool
	Level     func(bundle string) (*admission.Resolved, error)
	Roost     string // the roost the families and the platform tree come from; tyto's test roost for a replay where empty
}

// RigOf is a rig on loopback, with the operator API open to AdminSecret, that serves s on table to ReplayAccount.
func RigOf(s *importer.Store, table profile.Table) Rig {
	return Rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: AdminSecret, Capture: s,
		Profiles: table, Accounts: []controller.Account{ReplayAccount}}
}

// Resolved is the start the rig holds, resolved as the roost does where the capture and the families are the roost's own,
// and assembled from its parts where a test has changed them or derived the capture, which needs the test hooks. A rig
// with no capture resolves to none.
func (c Rig) Resolved(t testing.TB) (*admission.Resolved, error) {
	t.Helper()
	if c.Capture == nil {
		return nil, nil
	}
	if c.Platform != "" && c.Roost == "" {
		t.Fatal("a modelled rig names the roost its platform tree is of")
	}
	o, ok := origins.Load(c.Capture)
	if !ok {
		return assembled(t, c, origin{})
	}
	from := o.(origin)
	req := admission.Request{Platform: c.Platform, Bundle: c.Bundle, Capture: &admission.Capture{Dir: from.dir},
		Family: from.family, Pin: c.PinWrites}
	if len(c.Profiles.Defaults) == 0 {
		return admission.Resolve(nil, req)
	}
	if res, err, ok := admitted.ResolvedAs(t, c.Roost, c.Profiles, req); ok {
		return res, err
	}
	return assembled(t, c, from)
}

// origin is where a capture a test imported came from.
type origin struct {
	dir, family string
	report      importer.Report
}

// origins are the captures that running tests imported, by store, which Resolved imports again from the directory.
var origins sync.Map

// ImportedFrom is ImportedAs for a caller that wants the error.
func ImportedFrom(t *testing.T, dir, family string, table profile.Table) (*importer.Store, error) {
	t.Helper()
	s, rep, err := importer.Import(dir, importer.Options{Family: family, Families: table})
	if err == nil {
		origins.Store(s, origin{dir, family, rep})
		t.Cleanup(func() { origins.Delete(s) })
	}
	return s, err
}

// ImportedAs is the capture at dir imported as family of table, remembered as imported from there.
func ImportedAs(t *testing.T, dir, family string, table profile.Table) *importer.Store {
	t.Helper()
	s, err := ImportedFrom(t, dir, family, table)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return s
}

// StoredAs is the capture of a as family of table imports it, remembered as imported from its directory.
func StoredAs(t *testing.T, a Answers, family string, table profile.Table) *importer.Store {
	t.Helper()
	return ImportedAs(t, DumpedAnswers(t, a), family, table)
}

// SessionStore imports a as a capture of SessionFamily.
func SessionStore(t *testing.T, a Answers) *importer.Store {
	t.Helper()
	return StoredAs(t, a, SessionFamily, local.TestRoost(t))
}

// ImportedMachine imports a capture of m in form, with the switches on turned on, as the family m is of; an error for a
// switch the machine lacks.
func ImportedMachine(t *testing.T, m *machines.M, form fixtures.Form, on []string, table profile.Table) (*importer.Store, error) {
	t.Helper()
	if _, err := m.Machine.Expand(on); err != nil {
		return nil, err
	}
	return ImportedFrom(t, m.Crawl(t, form, on...), m.Machine.Family, table)
}

// ImportedForm is the capture of m in form, with the switches on turned on, imported on table. A capture directory is
// sanitized first, as the importer takes none else.
func ImportedForm(t *testing.T, m *machines.M, form fixtures.Form, table profile.Table, on ...string) *importer.Store {
	t.Helper()
	dir := ""
	if form == fixtures.CaptureDir || form == fixtures.CaptureDirPasses {
		dir = m.Sanitized(t, form, on...)
	} else {
		dir = m.Crawl(t, form, on...)
	}
	return ImportedAs(t, dir, m.Machine.Family, table)
}

// CapturedRig serves m's capture with the switches on turned on, and no model.
func CapturedRig(t *testing.T, m *machines.M, on ...string) Rig {
	t.Helper()
	table := m.Families(t)
	s, err := ImportedMachine(t, m, fixtures.CrawlDir, on, table)
	if err != nil {
		t.Fatalf("machine %s: %v", m.Name, err)
	}
	c := RigOf(s, table)
	c.Seed, c.Roost = []byte("modelled"), m.Roost
	return c
}

// ModelledRig is CapturedRig modelled on m's platform tree at bundle; with no switches named, those of m's start there.
func ModelledRig(t *testing.T, m *machines.M, bundle string, on ...string) Rig {
	t.Helper()
	if len(on) == 0 {
		on = m.On(t, bundle)
	}
	c := CapturedRig(t, m, on...)
	c.Platform, c.Bundle = m.Machine.Platform, bundle
	return c
}

// EditedRig is CapturedRig modelled on a copy of m's platform tree that edit has changed, at bundle.
func EditedRig(t *testing.T, m *machines.M, bundle string, edit func(tree string)) Rig {
	t.Helper()
	c := CapturedRig(t, m)
	c.Roost, c.Platform, c.Bundle = m.EditedRoost(t, edit), m.Machine.Platform, bundle
	return c
}

// LevelRig is the machine named modelled on b1, its roost's bundles one act away; of a copy of the test roost with
// changes made, where any are given.
func LevelRig(t *testing.T, name string, changes ...machines.Change) Rig {
	t.Helper()
	m := machines.CraftedNamed(t, name, changes...)
	c := ModelledRig(t, m, "b1")
	c.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: m.Machine.Platform})
	c.Seed = []byte("level")
	return c
}

// Surfacing is an edit giving the levels BMC's set at file the life of its Redfish surface, as a flow mapping.
func Surfacing(file, life string) machines.Change {
	return machines.Replace(file, LevelsReset, LevelsReset+"  surface-life: {redfish: "+life+"}\n")
}

// SurfaceRig is the levels machine, its BMC given the surface life at both its levels.
func SurfaceRig(t *testing.T, life string) Rig {
	t.Helper()
	return LevelRig(t, "levels", Surfacing(LevelsL1, life), Surfacing(LevelsL2, life))
}

// SurfaceRigs gives SurfaceRig, built once for each life t asks for: building it costs far more than serving a node of
// it, and a node leaves it as it was.
func SurfaceRigs(t *testing.T) func(life string) Rig {
	t.Helper()
	built := map[string]Rig{}
	return func(life string) Rig {
		if _, ok := built[life]; !ok {
			built[life] = SurfaceRig(t, life)
		}
		return built[life]
	}
}

// StartedRig is m at bundle as a scenario starts it, its bundles one act away: its capture with the switches on turned
// on, or the capture directory taken where it names one. An error for a start that cannot be imported.
func StartedRig(t *testing.T, m *machines.M, taken, bundle string, on []string) (Rig, error) {
	t.Helper()
	table := m.Families(t)
	var s *importer.Store
	var err error
	if taken != "" {
		s, err = ImportedFrom(t, taken, m.Machine.Family, table)
	} else {
		s, err = ImportedMachine(t, m, fixtures.CrawlDir, on, table)
	}
	if err != nil {
		return Rig{}, err
	}
	c := RigOf(s, table)
	c.Seed, c.Bundle, c.Roost = []byte("scenario"), bundle, m.Roost
	if m.Has(machines.Platform) {
		c.Platform = m.Machine.Platform
		c.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: c.Platform})
	}
	return c, nil
}

// RootRig serves the service root alone, as the plain family of the test roost, to no account.
func RootRig(t *testing.T, admin string) Rig {
	t.Helper()
	table := local.TestRoost(t)
	return Rig{RedfishAddr: testkit.Loopback(), AdminAddr: admin, AdminToken: AdminSecret,
		Capture: ImportedAs(t, admitted.RootDump(t), "plain", table), Profiles: table}
}

// SupervisedRig is a node numbered index that serves sessions under NodeRules.
func SupervisedRig(t *testing.T, index int) Rig {
	t.Helper()
	c := RootRig(t, testkit.Loopback())
	c.Capture, c.Profiles, c.Index = SessionStore(t, SessionCapture(300)), WithRules(t, nil), index
	c.Accounts = []controller.Account{NodeAdmin}
	return c
}

// Planted is m's capture, imported on table, with its body at each path given the value at each pointer of its plants, as
// the machine's own capture has it otherwise: members the machine files carry none of, or a block a case needs.
func Planted(t *testing.T, m *machines.M, table profile.Table, plants map[string]map[string]any) *importer.Store {
	t.Helper()
	dump := Redumped(t, m.Crawl(t, fixtures.CrawlDir), func(recs []answerer.Record) []answerer.Record {
		for path, members := range plants {
			i := RecordAt(t, recs, path)
			var body map[string]any
			testkit.Must(t, json.Unmarshal(recs[i].Body, &body))
			for pointer, v := range members {
				at := body
				segs := strings.Split(pointer, "/")[1:]
				for _, seg := range segs[:len(segs)-1] {
					if _, ok := at[seg].(map[string]any); !ok {
						at[seg] = map[string]any{}
					}
					at = at[seg].(map[string]any)
				}
				at[segs[len(segs)-1]] = v
			}
			out, err := json.Marshal(body)
			testkit.Must(t, err)
			recs[i].Body = out
		}
		return recs
	})
	return ImportedAs(t, dump, m.Machine.Family, table)
}

// PairOf is the machine of two relayed controllers behind one BMC.
func PairOf(t *testing.T) *machines.M {
	t.Helper()
	return machines.Named(t, "pair")
}
