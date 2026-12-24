// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// A part's serial number that no area can hold does not stop a node that restarts after a crash, which keeps the machine.
func TestIPMIDeviceUnfitAfterCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	partReplaced(t, r, "card1", "7")
	lives := r.n.Lives()
	nodeCrashed(t, r)
	if r.n.Lives() == lives {
		t.Fatal("the node did not restart")
	}
	l := lanOf(t, r)
	if card := l.Areas(l.In(replayAccount), 1).Board; card.SerialNumber != "" || card.ProductName != "Counted Card" {
		t.Errorf("after the crash the card is %+v, want it whole but for an empty serial number", card)
	}
}

// A text may be of what the machine has only at times, and the node comes back from a crash while it does not.
func TestIPMIDeviceUnsetAfterCrash(t *testing.T) {
	r := updating(t, "", machines.Replace(updateSet, "ipmi: {}\n",
		"ipmi: {fru: [{id: 0, product: {name: {value: Node}, version: {source: bmc.image.pending}}}]}\n"))
	l := lanOf(t, r)
	has := func(what, version string) {
		t.Helper()
		if got := l.Areas(l.In(replayAccount), 0).Product; got.Name != "Node" || got.Version != version {
			t.Errorf("%s: the product is %+v, want the version %q", what, got, version)
		}
	}
	has("with nothing staged", "")
	operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"pending","version":"2.0"}`)
	has("with an image staged", "2.0")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r)
	nodeCrashed(t, r)
	has("realised, and after a crash", "")
}
