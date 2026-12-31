// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/inventory"
	"github.com/sineferro/tyto/node"
)

const stageSet = "platforms/stage/controllers/bmc/L1.yaml"

func TestServeAbsentSanitized(t *testing.T) {
	t.Run("a held capture that is absent", func(t *testing.T) {
		t.Run("serving its tree with a capture directory in the capture's place is taken", func(t *testing.T) {
			dir := machines.Crafted(t, machines.Captured("stage", "stagecap", "plain"),
				machines.Replace(stageSet, "captures: [{machine: stage}]", "captures: [{sanitized: stagecap}]"),
				machines.Remove("machines/stage.yaml"))
			replay := filepath.Join(t.TempDir(), "stagecap")
			if err := os.Rename(filepath.Join(dir, "captures", "sanitized", "stagecap"), replay); err != nil {
				t.Fatal(err)
			}
			launched(t, replay, "--replay", "x", "--roost", dir, "--platform", "stage", "--family", "plain", "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback())
			if code, _, stderr := ranServe(t, "", "--roost", dir, "--platform", "stage", "--family", "plain", "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback()); code == 0 || !strings.Contains(stderr, "capture") {
				t.Errorf("serving the tree alone exits %d (stderr %q), want it refused", code, stderr)
			}
		})
	})
}

// A system the capture holds as a declared defect is no system of the inventory: its serial is not read out of it.
func TestInventoryDefect(t *testing.T) {
	t.Parallel()
	const defectAt = "/redfish/v1/Systems/9"
	text := `{"@odata.type":"#ComputerSystem.v1_29_0.ComputerSystem","Name":"a","Name":"b","SerialNumber":"DEFECT9"}`
	dir := machines.Crafted(t, machines.Replace("machines/stage.yaml", "  - path: /redfish/v1/Systems\n",
		"  - path: "+defectAt+"\n    style: bmc\n    allow: GET\n    contentType: application/json\n    text: '"+text+"'\n"+
			"  - path: /redfish/v1/Systems\n"),
		machines.Replace(stageSet, "captures: [{machine: stage}]",
			"captures: [{machine: stage, defects: [{path: \""+defectAt+"\", breaks: duplicate-name}]}]"))
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := admission.Resolve(r, admission.Request{Platform: "stage"})
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	a := controller.Account{UserName: "admin", Password: "inventory-test-password", RoleID: "Administrator"}
	nodes, err := node.Bind(res, node.Config{RedfishAddr: testkit.Loopback(),
		Admin:    endpoint.Config{Address: testkit.Loopback(), Token: strings.Repeat("t", 32)},
		IPMIAddr: testkit.Loopback(), Seed: []byte("inventory"),
		Accounts: []controller.Account{a}},
		node.Replicas{Count: 1}, clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	defer closed(nodes)
	got := recordOf(nodes[0], 1, a, false).Systems
	if len(got) == 0 || slices.ContainsFunc(got, func(s inventory.System) bool { return s.Path == defectAt }) {
		t.Errorf("the inventory lists systems %+v, want the strict ones and not %s", got, defectAt)
	}
}
