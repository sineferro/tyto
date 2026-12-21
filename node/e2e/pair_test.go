// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// Every resource of the machine answers 200 as the controller that owns it, whichever relay or the BMC that is.
func TestPairAttribution(t *testing.T) {
	t.Parallel()
	m := pairOf(t)
	r := firstModelled(t, m)
	marks := marksOf(m.Families(t), r.store)
	seen := map[answerer.ID]int{}
	for _, res := range r.store.Resources() {
		got := r.fetch(t, "GET", res.Path)
		if got.Status != 200 {
			t.Errorf("GET %s = %d, want 200", res.Path, got.Status)
		}
		answeredBy(t, marks, "GET "+res.Path, got, res.Controller)
		seen[res.Controller]++
	}
	for _, id := range []answerer.ID{answerer.BMC, nearID, farID} {
		if seen[id] == 0 {
			t.Errorf("the capture holds no resource of %q: %v", id, seen)
		}
	}
	if n := r.n.Validity().Unknown; n != 0 {
		t.Errorf("%d answers told to no controller, want every one told", n)
	}
}

// A relayed answer passes the owner's head, ETag and bytes and only its Date is the relay's, behind the clock by that
// relay's skew; a path the relay's owner lacks is that owner's not-found at that relay's Date.
func TestPairDating(t *testing.T) {
	t.Parallel()
	m := pairOf(t)
	r := replayMachine(t, m, fixtures.CrawlDir)
	fam, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	for id, p := range map[string]string{nearID: nearPath, farID: farPath} {
		t.Run(id, func(t *testing.T) {
			skew := m.Skew(t, id, id)
			if skew != fam.Relays[id].Skew.V || skew <= 0 {
				t.Fatalf("the skew of %s is %v, the family's %v", id, skew, fam.Relays[id].Skew.V)
			}
			want, _ := r.store.Resource(p)
			got := r.fetch(t, "GET", p)
			asCaptured(t, "GET "+p, got, want)
			if d := date(t, got); !d.Equal(epoch.Add(-skew)) {
				t.Errorf("GET %s: Date %v, want %v behind the clock", p, d, skew)
			}
			miss := r.fetch(t, "GET", p+"/TytoAbsent")
			code, msgID := errorObject(t, miss.Body)
			errs := fam.Relays[id].Errors
			if miss.Status != 404 || code != errs.Code.V+"ResourceNotFound" || msgID != errs.MessageID.V+"ResourceNotFound" {
				t.Errorf("a miss under %s = %d code %q id %q, want its owner's 404", id, miss.Status, code, msgID)
			}
			if d := date(t, miss); !d.Equal(epoch.Add(-skew)) {
				t.Errorf("a miss under %s: Date %v, want %v behind the clock", id, d, skew)
			}
		})
	}
	if d := date(t, r.fetch(t, "GET", m.System())); !d.Equal(epoch) {
		t.Errorf("the BMC's own Date %v, want the clock's", d)
	}
}

// snapshotIDs are the ids of the controllers a snapshot holds.
func snapshotIDs(t *testing.T, snap string) []string {
	t.Helper()
	var top struct{ Controllers map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(snap), &top); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for id := range top.Controllers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// A snapshot holds every controller the node composes and restores to a node of the same machine; one that lacks a
// controller is refused.
func TestPairSnapshot(t *testing.T) {
	t.Parallel()
	m := pairOf(t)
	r := firstModelled(t, m)
	snap := snapshotOf(t, r.n)
	if got := snapshotIDs(t, snap); !slices.Equal(got, []string{"bmc", farID, nearID}) {
		t.Fatalf("the snapshot holds %v, want bmc, far and near", got)
	}
	fresh := firstModelled(t, m)
	if code, msg := adminSend(t, fresh.n, "POST", "/admin/v1/restore", snap); code != 204 {
		t.Errorf("restore = %d %s, want 204", code, msg)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(snap), &top); err != nil {
		t.Fatal(err)
	}
	var ctls map[string]json.RawMessage
	if err := json.Unmarshal(top["controllers"], &ctls); err != nil {
		t.Fatal(err)
	}
	delete(ctls, farID)
	top["controllers"], _ = json.Marshal(ctls)
	short, _ := json.Marshal(top)
	if code, _ := adminSend(t, fresh.n, "POST", "/admin/v1/restore", string(short)); code != 400 {
		t.Errorf("restore of a snapshot lacking far = %d, want 400", code)
	}
}

// The machine's platform is admitted, and a family's relay that no join of the platform reaches is refused as the relays.
func TestPairCheck(t *testing.T) {
	t.Parallel()
	m := pairOf(t)
	if err := modelledCfg(t, m, m.Bundles(t)[0]).Check(t); err != nil {
		t.Errorf("Check = %v, want the pair admitted", err)
	}
	ms, err := machines.Of(machines.Crafted(t,
		machines.Replace("platforms/pair/topology.yaml", "  - {from: bmc, to: far, mode: redirect, readiness: always}\n", ""),
		machines.Replace("platforms/pair/topology.yaml", "far: {exposed: []", "far: {family: pair, exposed: [oob]"),
		machines.Replace("platforms/pair/controllers/bmc/L1.yaml", "levels: {near: L1, far: L1}", "levels: {near: L1}"),
		machines.Replace("platforms/pair/controllers/far/L1.yaml", "capturedIn: bmc/L1",
			"captures: [{machine: pair}]")))
	if err != nil {
		t.Fatal(err)
	}
	lone := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "pair" })]
	err = modelledCfg(t, lone, lone.Bundles(t)[0]).Check(t)
	var ref *admission.Refusal
	if !errors.As(err, &ref) || ref.Kind != admission.KindRelays || ref.Where != "platforms/pair" {
		t.Errorf("Check of a relay no join reaches = %v, want the relays refused at platforms/pair", err)
	}
}

// With far dark in the capture the node holds no far, so its snapshot has none to hold.
func TestPairDarkFar(t *testing.T) {
	t.Parallel()
	r := modelServed(t, modelledCfg(t, pairOf(t), "b2"))
	if got := snapshotIDs(t, snapshotOf(t, r.n)); !slices.Equal(got, []string{"bmc", nearID}) {
		t.Errorf("the snapshot holds %v, want bmc and near", got)
	}
}
