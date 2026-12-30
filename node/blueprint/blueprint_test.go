// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/node/nodetest"
)

// startOf is the start at its first bundle of the machine of the test roost that name names, with changes made to its files.
func startOf(t *testing.T, name string, changes ...machines.Change) *admission.Resolved {
	t.Helper()
	m := machines.CraftedNamed(t, name, changes...)
	starts, err := machines.Starts(m.Roost)
	testkit.Must(t, err)
	for _, s := range starts {
		if s.Machine == name {
			res, err := admitted.Resolved(m.Roost, admission.For(s))
			testkit.Must(t, err)
			return res
		}
	}
	t.Fatalf("the roost starts no %s", name)
	return nil
}

// settings are a lone node's, whose clock stands at an instant.
func settings() Settings {
	return Settings{Clock: clock.NewDriven(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), Index: 1, Seed: []byte("blueprint"),
		Ledger: update.NewLedger(), NextID: func() int { return 1 }}
}

// modelOf is the model of a lone node of res, which the caller stops.
func modelOf(res *admission.Resolved) (*Model, error) {
	tree := recorded.New(res.Store())
	bp, err := Of(res, tree, nil)
	if err != nil {
		return nil, err
	}
	return bp.Model(res, tree, settings())
}

// refusal is why no life can be made of the start that startOf gives, nil where one can.
func refusal(t *testing.T, name string, changes ...machines.Change) error {
	t.Helper()
	res := startOf(t, name, changes...)
	mo, err := modelOf(res)
	if err != nil {
		return err
	}
	defer mo.Machine.Stop()
	clk := settings().Clock
	c, err := Compose(res, recorded.New(res.Store()), mo, Life{Clock: clk, Seed: []byte("life")})
	if err != nil {
		return err
	}
	_, err = c.BMC.New(clk)
	return err
}

func TestShownKeys(t *testing.T) {
	t.Parallel()
	t.Run("each controller compares the keys its own bodies show, and the absent and dark faults of each part shown",
		func(t *testing.T) {
			power, temp := statekey.Region("host", statekey.PowerRegion), statekey.Quantity("temp")
			bp := &Blueprint{derived: generate.Derived{Binding: generate.Binding{Rows: []quantity.Row{
				{Controller: "bmc", Source: quantity.Source(power.String())},
				{Controller: "bmc", Source: "c:fan1"},
				{Controller: "sat", Source: quantity.Source(temp.String())},
			}}}}
			want := []statekey.Key{statekey.Faulted("fan1", statekey.FaultAbsent),
				statekey.Faulted("fan1", statekey.FaultDark), power}
			slices.SortFunc(want, cmp.Compare[statekey.Key])
			if got := bp.ShownKeys("bmc"); !slices.Equal(got, want) {
				t.Errorf("the BMC compares %v, want %v", got, want)
			}
			if got := bp.ShownKeys("sat"); !slices.Equal(got, []statekey.Key{temp}) {
				t.Errorf("the relay compares %v, want only %v", got, temp)
			}
			if got := bp.ShownKeys("none"); len(got) != 0 {
				t.Errorf("a controller with no bodies compares %v", got)
			}
		})
}

// A place that shows a choice, active or staged, is no row's, whichever controller's set states it; another place is.
func TestChoiceRowRefused(t *testing.T) {
	t.Parallel()
	const set = "platforms/card/controllers/bmc/L1.yaml"
	row := func(at, source string) machines.Change {
		return machines.Replace(set, "stated:\n", "stated:\n  - {at: \""+at+"\", source: "+source+"}\n")
	}
	const settings, mode = "/redfish/v1/Systems/1/Settings#", "/Oem/Synthetic/Mode"
	const at = `at: "{system}/Settings#` + mode + `"`
	const both = at + `, pending: "{system}/Settings#` + mode + `"`
	unshared, waits := machines.Replace(set, both, at), machines.Replace(set, both, at+`, pending: "{system}/Settings#/Name"`)
	type changes = []machines.Change
	for name, c := range map[string]struct {
		changes changes
		ok      bool
	}{
		"of what is staged there":    {changes{row(settings+mode, "card.mode.pending")}, false},
		"of another thing there":     {changes{row(settings+mode, "host.setting.label")}, false},
		"where the active one is":    {changes{unshared, row(settings+mode, "card.mode.active")}, false},
		"where the staged one is":    {changes{waits, row(settings+"/Name", "host.setting.label")}, false},
		"beside it, at the resource": {changes{row(settings+"/Id", "host.setting.label")}, true},
	} {
		err := refusal(t, "card", c.changes...)
		m, refused := errors.AsType[*ModelError](err)
		if c.ok && err != nil || !c.ok && (!refused || m.Step != stepChosen) {
			t.Errorf("a row %s = %v, want taken %v", name, err, c.ok)
		}
	}
}

// A controller that shows what is staged of a choice compares what is in effect too, which it shows while nothing is staged.
func TestShownKeysOfChoice(t *testing.T) {
	t.Parallel()
	res := startOf(t, "card", machines.Replace("platforms/card/controllers/bmc/L1.yaml",
		"Mode\", source: card.mode.active}", "Mode\", source: card.mode.pending}"))
	bp, err := Of(res, recorded.New(res.Store()), nil)
	testkit.Must(t, err)
	active, staged := statekey.Slot("card", "mode", statekey.Active), statekey.Slot("card", "mode", statekey.Pending)
	if got := bp.ShownKeys("bmc"); !slices.Contains(got, active) || !slices.Contains(got, staged) {
		t.Errorf("the BMC compares %v, want both %v and %v", got, active, staged)
	}
}

// A model reads the bodies the capture holds, not copies of them, so that a start of a large capture holds it once.
func TestInputsShareTheCapture(t *testing.T) {
	t.Parallel()
	res := startOf(t, "relay")
	held := map[string]*byte{}
	for r := range res.Store().Lent() {
		held[r.Path] = &r.Body[0]
	}
	in := inputsOf(res, recorded.New(res.Store())).Resources
	if len(in) == 0 {
		t.Fatal("the model reads nothing: the case below tests nothing")
	}
	for _, r := range in {
		if &r.Body[0] != held[r.Path] {
			t.Errorf("%s: the model reads a copy of the body", r.Path)
		}
	}
}

// Each replica's machine starts as the bodies it serves say, and not as the capture's do.
func TestReplicaStartsAsItsBodies(t *testing.T) {
	t.Parallel()
	res := startOf(t, "relay")
	captured := recorded.New(res.Store())
	bp, err := Of(res, captured, nil)
	testkit.Must(t, err)
	views, err := replica.Draw(res.Store(), replica.Nodes{Deployment: "lab", Drawn: true, First: 1, Count: 2})
	testkit.Must(t, err)
	for i, view := range views {
		tree := captured.Under(view.Store)
		mo, err := bp.Model(res, tree, settings())
		testkit.Must(t, err)
		mo.Machine.Stop()
		own, err := generate.Derive(inputsOf(res, tree))
		testkit.Must(t, err)
		if !maps.Equal(mo.Binding.State, own.Binding.State) || !slices.Equal(mo.Binding.Entries(), own.Binding.Entries()) {
			t.Errorf("replica %d does not start as its own bodies say", i+1)
		}
		if maps.Equal(mo.Binding.State, bp.derived.Binding.State) {
			t.Errorf("replica %d starts as the capture: the case proves nothing", i+1)
		}
	}
}

// What the model derives from reads members leniently, so a declared defect is kept from it, not only refused by it.
func TestInputsLeaveOutDefects(t *testing.T) {
	t.Parallel()
	const inlet = "/redfish/v1/Chassis/1/Sensors/Inlet"
	reads := func(name string, changes ...machines.Change) bool {
		res := startOf(t, "relay", append(changes,
			machines.Replace("machines/relay.yaml", "    build: Sensor\n    version: v1_14_0\n"+
				"    body: {Name: Inlet Temp, ReadingType: Temperature, Reading: 24.5, ReadingUnits: Cel,\n"+
				"      Chassis: {\"@odata.id\": /redfish/v1/Chassis/1}}\n",
				"    contentType: application/json\n"+
					"    text: '{\"@odata.id\":\""+inlet+"\",\"Name\":\"a\",\""+name+"\":\"b\"}'\n"),
			machines.Replace("platforms/relay/controllers/bmc/L1.yaml",
				"  - {at: \""+inlet+"#/Reading\", source: \"q:chassis.inlet0\"}\n", ""))...)
		return slices.ContainsFunc(inputsOf(res, recorded.New(res.Store())).Resources,
			func(r quantity.Resource) bool { return r.Path == inlet })
	}
	if !reads("Id") {
		t.Error("the model does not derive from a strict body")
	}
	if reads("Name", machines.Replace(machines.RelaySet, "captures: [{machine: relay,",
		"captures: [{machine: relay, defects: ["+nodetest.Defect(inlet, "duplicate-name")+"],")) {
		t.Error("the model derives from the defect's body")
	}
}

var deriveUpdate = flag.Bool("derive.update", false, "rewrite testdata/derive.golden")

const deriveGoldenPath = "testdata/derive.golden"

// TestDeriveGolden pins what a modelled start derives from its capture before the machine is built: the binding's rows,
// the machine values they start at, the systems and hosts, and the rows the defaults it ran on show.
func TestDeriveGolden(t *testing.T) {
	t.Parallel()
	starts, err := machines.Starts("")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, s := range starts {
		fmt.Fprintf(&out, "== %s %s on %v\n", s.Machine, s.Bundle, s.On)
		out.WriteString(derivedOn(t, admission.For(s)))
	}
	if *deriveUpdate {
		if err := os.WriteFile(deriveGoldenPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(deriveGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Errorf("what the starts derive differs from %s: run with -derive.update to see how with git diff", deriveGoldenPath)
	}
}

// derivedOn is what the start req derives, as text; a start that is not modelled or is refused derives nothing.
func derivedOn(t *testing.T, req admission.Request) string {
	t.Helper()
	res, err := admitted.Resolved("", req)
	if err != nil {
		return "refused\n"
	}
	if res.Platform() == nil {
		return "none\n"
	}
	if mo, err := modelOf(res); err != nil {
		return "none\n"
	} else {
		mo.Machine.Stop()
	}
	d, err := generate.Derive(inputsOf(res, recorded.New(res.Store())))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, r := range d.Binding.Rows {
		fmt.Fprintf(&out, "row %+v\n", r)
	}
	for _, k := range slices.Sorted(maps.Keys(d.Values)) {
		fmt.Fprintf(&out, "value %s = %q\n", k, d.Values[k].Text)
	}
	for _, p := range slices.Sorted(maps.Keys(d.Systems)) {
		fmt.Fprintf(&out, "system %s = %s\n", p, d.Systems[p])
	}
	for _, c := range slices.Sorted(maps.Keys(d.Hosts)) {
		fmt.Fprintf(&out, "host %s = %+v\n", c, d.Hosts[c])
	}
	for _, r := range append(d.Rows, d.Boot) {
		fmt.Fprintf(&out, "default %q = %q from %s\n", r.Name, r.Value, r.From)
	}
	return out.String()
}

// The numbers of one node are not those of another that is made of the same blueprint.
func TestModelNumbers(t *testing.T) {
	t.Parallel()
	res := startOf(t, "integrity")
	captured := recorded.New(res.Store())
	bp, err := Of(res, captured, nil)
	testkit.Must(t, err)
	at := statekey.PartNumber("nic1")
	first := bp.derived.Values[at].Text
	for text, numbers := range map[string]map[statekey.Key]string{"NIC-200": {at: "NIC-200"}, first: nil} {
		s := settings()
		s.Numbers = numbers
		mo, err := bp.Model(res, captured, s)
		testkit.Must(t, err)
		v, _ := mo.Machine.View().Value(at)
		mo.Machine.Stop()
		if v.Text != text || bp.derived.Values[at].Text != first {
			t.Errorf("the node has %s, want %s, and the capture %s", v.Text, text, bp.derived.Values[at].Text)
		}
	}
}
