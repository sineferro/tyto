// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/operator"
)

const (
	trayAt  = "/redfish/v1/Chassis/Self"
	slotPtr = "/Location/PartLocation/LocationOrdinalValue"
	rackPtr = "/Location/Placement/Rack"
	// trayPlaces is the placement of the levels machine as trayRig has it.
	trayPlaces = "apiVersion: roost/v1\nkind: Placement\nentries:\n" +
		"  rack: {type: string, min: 1, max: 16, at: [" + trayAt + "#" + rackPtr + "]}\n" +
		"  slot: {type: integer, min: 1, max: 27, at: [" + trayAt + "#" + slotPtr + "]}\n"
)

// trayRig is the levels machine standing in slot 8 of rack R1, which its platform places, the rack in its first FRU
// device too at both its levels, given the places of place.
func trayRig(t *testing.T, place map[string]string) rig {
	t.Helper()
	changes := append(levelsServing(), machines.Write("platforms/levels/placement.yaml", trayPlaces),
		machines.Replace("machines/levels.yaml", "Model: LEVELS-BOARD}", "Model: LEVELS-BOARD, "+
			"Location: {PartLocation: {LocationOrdinalValue: 8}, Placement: {Rack: R1}}}"))
	for _, level := range []string{"L1", "L2"} {
		changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:",
			"ipmi: {fru: [{id: 0, product: {custom: [{source: \""+trayAt+"#"+rackPtr+"\"}]}}]}\nstated:"))
	}
	cfg := levelRig(t, "levels", changes...)
	cfg.Place = place
	return cfg
}

// wantTray checks that Redfish, IPMI and status all have the machine in slot of rack.
func wantTray(t *testing.T, r *replay, when, slot, rack string) {
	t.Helper()
	l := lanOf(t, r)
	fru := l.Areas(l.In(replayAccount), 0).Product.Custom
	if s, k := servedLiteral(t, r, trayAt, slotPtr), shownText(t, r, trayAt, rackPtr); s != slot || k != rack ||
		!slices.Equal(fru, []string{rack}) {
		t.Errorf("%s: Redfish shows slot %s of rack %s and the device %q; want slot %s of rack %s", when, s, k, fru, slot,
			rack)
	}
}

func TestPlacement(t *testing.T) {
	r := modelServed(t, trayRig(t, map[string]string{"slot": "12", "rack": "R12"}))
	wantTray(t, r, "as it starts", "12", "R12")
	want := []operator.Placed{{Name: "rack", Value: json.RawMessage(`"R12"`), From: "start"},
		{Name: "slot", Value: json.RawMessage("12"), From: "start"}}
	if got := r.n.Validity().Placement; !slices.EqualFunc(got, want, func(a, b operator.Placed) bool {
		return a.Name == b.Name && string(a.Value) == string(b.Value) && a.From == b.From
	}) {
		t.Errorf("status lists %s, want %s", got, want)
	}

	elsewhere := modelServed(t, trayRig(t, map[string]string{"slot": "3"}))
	if got := elsewhere.n.Validity().Placement; len(got) != 2 || string(got[0].Value) != `"R1"` || got[0].From != "capture" {
		t.Errorf("a node given no rack lists %s, want the captured R1", got)
	}
	wantTray(t, elsewhere, "the other node", "3", "R1")
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, elsewhere.n))
	wantTray(t, r, "after a restore of a snapshot taken in slot 3 of rack R1", "12", "R12")

	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	wantTray(t, r, "after a move to another level", "12", "R12")
	wantTray(t, crashOnce(t, r), "after a crash", "12", "R12")
}

// A node of a deployment stands where it is put, with an identity of its own.
func TestPlacedReplicas(t *testing.T) {
	t.Parallel()
	cfg := trayRig(t, map[string]string{"slot": "12"})
	for _, r := range replicasOf(t, cfg, "lab") {
		if got := servedLiteral(t, r, trayAt, slotPtr); got != "12" {
			t.Errorf("node %d shows slot %s, want 12", r.n.index, got)
		}
	}
}

func TestPlacementRefused(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]map[string]string{
		"a place the platform lacks": {"row": "1"},
		"a slot out of range":        {"slot": "28"},
	} {
		if _, err := trayRig(t, place).New(t, clock.NewDriven(epoch)); !isValueError(err) {
			t.Errorf("%s: New = %v, want the value refused", name, err)
		}
	}
	replays := trayRig(t, map[string]string{"slot": "12"})
	replays.Platform, replays.Bundle = "", ""
	if _, err := replays.New(t, clock.NewDriven(epoch)); !isValueError(err) {
		t.Errorf("a node that replays: New = %v, want the value refused", err)
	}
	emulates := trayRig(t, map[string]string{"slot": "12"})
	emulates.Emulate = &EmulatedBMC{}
	if _, err := emulates.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrPlaced) {
		t.Errorf("a BMC that runs its own firmware: New = %v, want ErrPlaced", err)
	}
}

func isValueError(err error) bool {
	_, ok := errors.AsType[*placement.ValueError](err)
	return ok
}
