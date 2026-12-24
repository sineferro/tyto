// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
)

const dmtfSystem = "/redfish/v1/Systems/1"

// dmtfStore is a capture of a plain Redfish service, given as records on the dmtf family, which records no BMC image.
func dmtfStore(t *testing.T) *importer.Store {
	t.Helper()
	at := func(path, body string) importer.Record {
		return importer.Record{Path: path, Status: 200, Body: []byte(body), Headers: []importer.Header{
			{Name: "Content-Type", Value: "application/json"}, {Name: "OData-Version", Value: "4.0"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))}}}
	}
	table, err := profile.Families()
	testkit.Must(t, err)
	return importedAs(t, dumped(t, []importer.Record{
		at("/redfish/v1", `{"@odata.id":"/redfish/v1","Id":"RootService"}`),
		at("/redfish/v1/Systems", `{"@odata.id":"/redfish/v1/Systems","Members":[{"@odata.id":"`+dmtfSystem+`"}]}`),
		at(dmtfSystem, `{"@odata.id":"`+dmtfSystem+`","Id":"1"}`)}), profile.DMTF, table)
}

// dmtfRuns fails unless block, the status of a node serving a capture on the dmtf family, says it runs as R-replay with
// the one unvalidated row of a family that has no BMC image to key on.
func dmtfRuns(t *testing.T, block map[string]json.RawMessage) {
	t.Helper()
	var rows []struct{ Controller, Key, Why string }
	testkit.Must(t, json.Unmarshal(block["unvalidated"], &rows))
	if string(block["mode"]) != `{"run":"R-replay"}` || len(rows) != 1 || rows[0].Key != profile.DMTF ||
		rows[0].Controller != "bmc" || !strings.Contains(rows[0].Why, "the capture gives no BMC image: family defaults") {
		t.Errorf("block %s, want mode R-replay and one row naming the dmtf family's defaults", block)
	}
}

// dmtfRefuses fails unless each write to system through r is refused in the dmtf baseline's form and leaves the GET bytes
// of the resource as the capture s has them.
func dmtfRefuses(t *testing.T, r *replay, s *importer.Store, system string) {
	t.Helper()
	table, err := profile.Families()
	testkit.Must(t, err)
	errs := table.Defaults[profile.DMTF].Errors
	for _, w := range []struct{ method, path string }{
		{"PATCH", system}, {"PUT", system}, {"POST", system + "/Actions/ComputerSystem.Reset"},
	} {
		got := r.Fetch(t, w.method, w.path, `{"AssetTag":"tyto"}`)
		code, id := errorObject(t, got.Body)
		if got.Status != 405 || code != errs.Code.V+errs.NotAllowed.V || id != errs.MessageID.V+errs.NotAllowed.V {
			t.Errorf("%s %s = %d %q %q, want 405 in the dmtf baseline's form", w.method, w.path, got.Status, code, id)
		}
		want, _ := s.Resource(system)
		if after := r.Fetch(t, "GET", system); after.Status != 200 || !bytes.Equal(after.Body, want.Body) {
			t.Errorf("GET after %s = %d %q, want the capture's bytes", w.method, after.Status, after.Body)
		}
	}
}

func TestDMTFCapture(t *testing.T) {
	t.Parallel()
	t.Run("a capture on the dmtf family runs as R-replay with its one unvalidated row", func(t *testing.T) {
		n := serving(t, rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret,
			Capture: dmtfStore(t)})
		dmtfRuns(t, statusBlock(t, n))
	})
	t.Run("the machine public-rackmount1 runs as R-replay with its one unvalidated row", func(t *testing.T) {
		dmtfRuns(t, statusBlock(t, replayMachine(t, machines.Named(t, "public-rackmount1"), fixtures.CrawlDir).n))
	})
	t.Run("a capture that names a family of its own has no such row", func(t *testing.T) {
		n := replayMachine(t, machines.Named(t, "plain"), fixtures.CrawlDir).n
		var rows []struct{ Key string }
		testkit.Must(t, json.Unmarshal(statusBlock(t, n)["unvalidated"], &rows))
		if slices.ContainsFunc(rows, func(r struct{ Key string }) bool { return r.Key == profile.DMTF }) {
			t.Errorf("rows %v, want none for the dmtf family on a plain capture", rows)
		}
	})
	t.Run("T-REPLAY-207", func(t *testing.T) {
		t.Run("inline records", func(t *testing.T) {
			s := dmtfStore(t)
			cfg := rig{Capture: s, Accounts: []controller.Account{replayAccount}}
			rf, _, _ := launchedNodes(t, cfg, node.Replicas{Count: 1})
			r := &replay{Replay: nodetest.ReplayAt(t, rf[0]), store: s}
			dmtfRefuses(t, r, s, dmtfSystem)
			sessionsWork(t, r)
		})
		t.Run("the machine public-rackmount1", func(t *testing.T) {
			m := machines.Named(t, "public-rackmount1")
			r := replayMachine(t, m, fixtures.CrawlDir)
			dmtfRefuses(t, r, r.store, m.System())
			sessionsWork(t, r)
		})
	})
}
