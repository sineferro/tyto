// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package admission_test

import (
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/admission"
)

func TestAssembled(t *testing.T) {
	t.Parallel()
	r := ownRoost(t)
	resolved, err := admission.Resolve(r, admission.Request{Platform: "relay", Capture: &admission.Capture{Machine: "relay"}})
	if err != nil {
		t.Fatal(err)
	}
	given := admission.Given{Store: resolved.Store(), Table: resolved.Table(), Platform: resolved.Platform()}
	t.Run("the parts of a resolution resolve as the request does", func(t *testing.T) {
		got, err := admission.Assembled(given)
		if err != nil || len(got.Relays()) != 1 || got.Relays()[0].ID != "satellite" {
			t.Errorf("Assembled = %v, %v; want the relay's start", got, err)
		}
	})
	t.Run("a platform that joins none of the family's relays is refused for its relays", func(t *testing.T) {
		bare := *given.Platform
		bare.Topology.Joins = nil
		given.Platform = &bare
		_, err := admission.Assembled(given)
		wantKind(t, "a relay no join reaches", err, admission.KindRelays, "")
	})
	t.Run("a relay whose join leaves a controller that is not exposed is refused for its relays", func(t *testing.T) {
		hidden := *resolved.Platform()
		hidden.Topology.Controllers = map[string]platform.Controller{"bmc": {}, "satellite": {}}
		given.Platform = &hidden
		_, err := admission.Assembled(given)
		wantKind(t, "a join from a controller exposed nowhere", err, admission.KindRelays, "")
	})
	t.Run("a pin with a platform is refused", func(t *testing.T) {
		given.Platform, given.Table, given.Pin = resolved.Platform(), resolved.Table(), true
		_, err := admission.Assembled(given)
		wantKind(t, "a modelled pin", err, admission.KindPin, "")
	})
}
