// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
)

// A protocol fault is decided by the view; what it does to the session table and the request log is the controller's.
func TestFaultReach(t *testing.T) {
	t.Run("a request a fault took is logged with its mark and status, and nothing else of it is kept", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed")
		r.sim.Taken(&controller.Request{Method: "POST", Path: sessionsPath, Fault: "hang",
			Body: []byte(loginBody(admin))}, 0)
		r.do("GET", "/redfish/v1", "")
		got := r.sim.Log()
		if len(got) != 2 || got[0].Method != "POST" || got[0].Fault != "hang" || got[0].Status != 0 ||
			got[0].Auth != "none" || got[1].Fault != "" || got[1].Status != 200 {
			t.Errorf("log %+v, want the taken request marked hang with no status, then the read unmarked", got)
		}
		if n := r.sim.Sessions(); n != 0 {
			t.Errorf("%d sessions, want none: a taken create creates nothing", n)
		}
	})
	t.Run("a request the controller answers keeps its fault's mark in the log", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed")
		r.sim.Do(t.Context(), &controller.Request{Method: "GET", Path: "/redfish/v1", Fault: "latency"})
		if got := r.sim.Log(); len(got) != 1 || got[0].Fault != "latency" || got[0].Status != 200 {
			t.Errorf("log %+v, want the read marked latency", got)
		}
	})
	t.Run("a forced expiry ends the session the request's token names, and only that one", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed")
		gone, _ := r.login(admin)
		kept, _ := r.login(admin2)
		r.sim.Expire(&controller.Request{Method: "GET", Path: systemsPath, Header: []wire.Header{bearing(gone)}})
		r.wantForm("the expired token", r.do("GET", systemsPath, "", bearing(gone)), rulesA.Unauthorized)
		r.wantReads("the other session", kept)
		r.sim.Expire(&controller.Request{Method: "GET", Path: systemsPath, Header: []wire.Header{basicFor(admin)}})
		r.sim.Expire(&controller.Request{Method: "GET", Path: systemsPath,
			Header: []wire.Header{bearing(kept), bearing(kept)}})
		r.sim.Expire(&controller.Request{Method: "GET", Path: systemsPath,
			Header: []wire.Header{bearing(kept), basicFor(admin)}})
		r.wantReads("the other session, after expiries naming no token alone", kept)
	})
	t.Run("a failure is in this controller's error form, or the relayed one's on a relayed path", func(t *testing.T) {
		r, _ := spied(t, rulesA, "seed", "/redfish/v1/Chassis/RELAY_1")
		own := r.sim.Failure(systemsPath, 503)
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if own.Status != 503 || json.Unmarshal(own.Body, &body) != nil || body.Error.Code != direct.Code.V+"GeneralError" ||
			valueOf(own, "Date") == "" {
			t.Errorf("own failure %d %v %q, want 503 dated in the direct envelope's GeneralError", own.Status, own.Header,
				own.Body)
		}
		relayed := r.sim.Failure("/redfish/v1/Chassis/RELAY_1", 429)
		if relayed.Status != 429 || string(relayed.Body) != "relayed failure at /redfish/v1/Chassis/RELAY_1" {
			t.Errorf("relayed failure %d %q, want the relay's", relayed.Status, relayed.Body)
		}
	})
}
