// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/ingest/recorded"
)

// A choice is the controller's that answers for its place, and what is staged, which may be shown elsewhere than the active
// value, stands for that while nothing is.
func TestChosenAt(t *testing.T) {
	t.Parallel()
	res := startOf(t, "relay")
	active := controller.Place{Path: "/redfish/v1/UpdateService/FirmwareInventory/Board_0", Pointer: "/Mode"}
	staged := controller.Place{Path: "/redfish/v1/Systems/1", Pointer: "/Mode"}
	got := chosenAt(recorded.New(res.Store()), []capability.ChoicePlace{
		{Component: "card", Choice: "mode", Active: active, Staged: staged}, {Component: "card", Choice: "link", Active: active}})
	mode, link := statekey.Slot("card", "mode", statekey.Active), statekey.Slot("card", "link", statekey.Active)
	want := []Place{{active, "satellite", mode}, {staged, "bmc", mode},
		{staged, "bmc", statekey.Slot("card", "mode", statekey.Pending)}, {active, "satellite", link}}
	if !slices.Equal(got, want) {
		t.Errorf("the choices are at %v, want %v", got, want)
	}
}
