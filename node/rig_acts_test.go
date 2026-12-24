// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"

	jsonv2 "encoding/json/v2"

	surf "github.com/sineferro/tyto/view/life"
)

// awaitSurface waits for the node's surface to be in want, and gives its status.
func awaitSurface(t *testing.T, n *Node, want surf.State) surf.Status {
	t.Helper()
	s := n.surfaceNow()
	for {
		changed := s.Changed()
		if st := s.Status(); st.State == want {
			return st
		}
		select {
		case <-changed:
		case <-time.After(surfaceWait):
			t.Fatalf("the surface is %s, never %s", s.Status().State, want)
		}
	}
}

// bmcBooted has the controller of n boot to its end.
func bmcBooted(t *testing.T, n *Node) {
	t.Helper()
	testkit.Must(t, n.clk.Advance(n.model.bootTime("bmc")))
}

// bmcBricked pulls the BMC of r as its image is written.
func bmcBricked(t *testing.T, r *replay) {
	t.Helper()
	images := []machine.FlashImage{{Component: "bmc", Firmware: "image", Version: "2.0", For: time.Minute}}
	if got := r.n.model.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Flash{Images: images}}); got.Outcome != machine.Applied {
		t.Fatalf("the flash is %+v", got)
	}
	operated(t, r.n, "reseat", `{"component":"bmc"}`)
	if !r.n.current().Down() {
		t.Fatal("a BMC pulled as its image was written still answers")
	}
}

func cardPulled(t *testing.T, r *replay) { operated(t, r.n, "remove", `{"component":"card1"}`) }

func cardReseated(t *testing.T, r *replay) { operated(t, r.n, "reseat", `{"component":"card1"}`) }

// clockAdvanced has the operator advance the node's clock.
func clockAdvanced(t *testing.T, n *Node, by string) {
	t.Helper()
	adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"`+by+`"}`)
}

// faultArmed arms a protocol fault, and gives its id.
func faultArmed(t *testing.T, n *Node, fault string) int {
	t.Helper()
	var f operator.Fault
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "POST", "/admin/v1/protocol/faults/add", fault)), &f))
	return f.ID
}

func faultsCleared(t *testing.T, n *Node) {
	t.Helper()
	adminWant(t, n, 204, "POST", "/admin/v1/protocol/faults/clear", `{"all":true}`)
}

// ipmiSet sets the IPMI surface of the node's BMC to state and checks what the act answers.
func ipmiSet(t *testing.T, n *Node, state string, want int, because ...string) {
	t.Helper()
	body := `{"controller":"bmc","surface":"ipmi","state":"` + state + `"}`
	adminWant(t, n, want, "POST", "/admin/v1/surface/set", body, because...)
}

// managerTime is the manager's DateTime.
func managerTime(t *testing.T, r *replay) string {
	t.Helper()
	return strings.Trim(servedLiteral(t, r, theManager, "/DateTime"), `"`)
}

// partReplaced puts another part in the place of one.
func partReplaced(t *testing.T, r *replay, part, serial string) {
	t.Helper()
	operated(t, r.n, "replace", `{"component":"`+part+`","serial":"`+serial+`"}`)
}

func powerState(t *testing.T, r *replay) string {
	t.Helper()
	return strings.Trim(servedLiteral(t, r, theSystem, "/PowerState"), `"`)
}

// resetAs has a client reset the system, by a reset of kind.
func resetAs(t *testing.T, r *replay, kind string) {
	t.Helper()
	if got := r.Fetch(t, "POST", systemReset, `{"ResetType":"`+kind+`"}`); got.Status/100 != 2 {
		t.Fatalf("%s = %d %s", kind, got.Status, got.Body)
	}
}

// shownText is the text that Redfish shows at a property.
func shownText(t *testing.T, r *replay, path, pointer string) string {
	t.Helper()
	text, err := strconv.Unquote(servedLiteral(t, r, path, pointer))
	if err != nil {
		t.Fatalf("%s#%s: %v", path, pointer, err)
	}
	return text
}

// signalHeld has the operator hold a signal at value.
func signalHeld(t *testing.T, r *replay, signal, value string) {
	t.Helper()
	operated(t, r.n, "hold", `{"signal":"`+signal+`","value":"`+value+`"}`)
}

// snapshotAgain is a snapshot of the machine's part m and the controllers' states ds, in the node's form.
func snapshotAgain(t *testing.T, m []byte, ds map[string]controller.Durable) []byte {
	t.Helper()
	again := snapshotForm{Format: 1, Machine: jsontext.Value(m), Controllers: map[string]jsontext.Value{}}
	for id, d := range ds {
		enc, err := d.Encode()
		if err != nil {
			t.Fatalf("an accepted controller does not write again: %v", err)
		}
		again.Controllers[id] = enc
	}
	out, err := jsonv2.Marshal(again, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatalf("an accepted snapshot does not write again: %v", err)
	}
	return out
}

func sourcedRow(n *Node, row operator.Sourced) bool { return slices.Contains(n.Validity().Source, row) }

// tokenStatus is the status of a read in the Redfish session of the token.
func tokenStatus(t *testing.T, n *Node, token string) int {
	t.Helper()
	code, _ := nodetest.GetWith(t, n.RedfishAddr().String(), "/redfish/v1/Systems", token)
	return code
}

// wantFaultsApplied checks how often each fault listed applied.
func wantFaultsApplied(t *testing.T, n *Node, what string, want ...int) {
	t.Helper()
	rows := n.faults.List()
	if len(rows) != len(want) {
		t.Fatalf("%s: %d faults are listed, want %d", what, len(rows), len(want))
	}
	for i, r := range rows {
		if r.Applied != want[i] {
			t.Errorf("%s: fault %d applied %d times, want %d", what, r.ID, r.Applied, want[i])
		}
	}
}

func wantPatched(t *testing.T, r *replay, path, body string) {
	t.Helper()
	if got := r.Fetch(t, "PATCH", path, body); got.Status/100 != 2 {
		t.Fatalf("PATCH of %s = %d %s", path, got.Status, got.Body)
	}
}
