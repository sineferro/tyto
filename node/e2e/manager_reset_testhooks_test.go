// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// A shelf has no computer and no ComputerSystem: a client resets its controller all the same, by the first of its managers
// that takes a reset, and a manager that takes none, or is not the first to, resets nothing.
func TestManagerResetWithoutSystem(t *testing.T) {
	t.Parallel()
	const (
		media, tree = "machines/media.yaml", "platforms/media/"
		action      = "/Actions/Manager.Reset"
		plain       = "/redfish/v1/Managers/0"
		other       = "/redfish/v1/Managers/2"
	)
	manager := func(path, more string) string {
		return "  - path: " + path + "\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n" +
			"    body: {Name: Manager" + more + "}\n"
	}
	resets := func(path string) string {
		return ", Actions: {\"#Manager.Reset\": {target: " + path + action +
			", \"ResetType@Redfish.AllowableValues\": [GracefulRestart]}}"
	}
	r := modelServed(t, levelRig(t, "media",
		machines.Replace(media, "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n", ""),
		machines.Cut(media, "  - path: /redfish/v1/Systems\n", "  - path: /redfish/v1/Managers\n"),
		machines.Replace(media, "members: [/redfish/v1/Managers/1]}\n", "members: ["+plain+", "+theManager+", "+other+"]}\n"+
			manager(plain, "")+manager(other, resets(other))),
		machines.Replace(media, "body: {Name: Manager, VirtualMedia", "body: {Name: Manager"+resets(theManager)+", VirtualMedia"),
		machines.Remove(tree+"hardware.yaml"), machines.Remove(tree+"controllers/bmc/L1.yaml"),
		machines.Remove(tree+"controllers/bmc/L2.yaml"), machines.Remove(tree+"bundles/b2.yaml"),
		machines.Replace(tree+"topology.yaml", "levels: [L1, L2]", "levels: [L1]"),
		machines.Write(tree+"hardware.yaml", "apiVersion: roost/v1\nkind: Hardware\nsku: synth\npower:\n"+
			"  sources: {feed-a: {external: true}}\n  graph: {feed-a: []}\nwiring:\n  bmc: {}\n"),
		machines.Write(tree+"controllers/bmc/L1.yaml",
			"apiVersion: roost/v1\nkind: ControllerSet\ncaptures: [{machine: media}]\n")))
	const graceful = `{"ResetType":"GracefulRestart"}`
	for _, path := range []string{plain, other} {
		if got := r.Fetch(t, "POST", path+action, graceful); got.Status/100 == 2 || r.n.Sim().Down() {
			t.Errorf("a reset of %s = %d %s, want a refusal", path, got.Status, got.Body)
		}
	}
	if got := r.Fetch(t, "POST", theManager+action, `{"ResetType":"On"}`); got.Status != 400 || r.n.Sim().Down() {
		t.Errorf("a type the manager does not list = %d %s, want 400", got.Status, got.Body)
	}
	if got := r.Fetch(t, "POST", theManager+action, graceful); got.Status/100 != 2 || !r.n.Sim().Down() {
		t.Fatalf("a reset of the manager = %d %s, want it taken and the controller down", got.Status, got.Body)
	}
	bmcBooted(t, r)
	if got := r.Fetch(t, "GET", theManager); got.Status != 200 {
		t.Errorf("booted, the manager = %d", got.Status)
	}
}

// A system that names no manager is no node without a system: which manager is its controller's stays unsaid.
func TestManagerResetUnnamed(t *testing.T) {
	t.Parallel()
	const action = theManager + "/Actions/Manager.Reset"
	r := modelServed(t, levelRig(t, "media", machines.Replace("machines/media.yaml", "body: {Name: Manager, VirtualMedia",
		"body: {Name: Manager, Actions: {\"#Manager.Reset\": {target: "+action+"}}, VirtualMedia")))
	if got := r.Fetch(t, "POST", action, `{"ResetType":"GracefulRestart"}`); got.Status != 400 || r.n.Sim().Down() {
		t.Errorf("a reset of the manager = %d %s, want 400", got.Status, got.Body)
	}
}
