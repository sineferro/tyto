// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

func TestIPMIEventLogCrash(t *testing.T) {
	wantKept(t, modelServed(t, levelRig(t, "counted", overflows)), func(t *testing.T, r *replay, _ string) { nodeCrashed(t, r) })
}

// A restart and a crash of one surface end its own sessions, and one of the controller or the node ends both's. None changes the
// machine, nor what the clients set: the accounts, a LAN parameter and the event log.
func TestIPMISurfaceLifecycle(t *testing.T) {
	t.Run("T-IPMI-007", surfacesEnd)
}

func surfacesEnd(t *testing.T) {
	cfg := levelRig(t, "counted",
		machines.Replace(countedSet, "\nipmi:\n", "\n  surface-life: {redfish: {restart: 30s}, ipmi: {restart: 30s}}\nipmi:\n"),
		machines.Replace(countedSet, "number: 8, limit: operator", "number: 1, limit: administrator"),
		machines.Replace(countedSet, "lan: {", "lan: {vlan: {at: \""+theOnlyLAN+"#/VLAN/VLANId\", enabledAt: \""+theOnlyLAN+
			"#/VLAN/VLANEnable\", settable: true}, "),
		machines.Replace(countedSet, "resources: ["+theManager+"]}", "resources: ["+theManager+", "+theOnlyLAN+
			"], pointers: [{pointer: /VLAN/VLANId, kind: number}, {pointer: /VLAN/VLANEnable, kind: boolean}]}"),
		machines.Replace(countedMachine, "  - path: "+theOnlyLAN+"\n    style: bmc\n    allow: GET\n",
			"  - path: "+theOnlyLAN+"\n    style: bmc\n    allow: GET, PATCH\n"))
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	r := modelServed(t, cfg)
	l := lanOf(t, r)
	made := controller.Account{UserName: "made", Password: "made-pw-0123", RoleID: "Operator"}
	admin := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.enrols(admin, 4, made)
	l.sets("a VLAN", admin, 0, 20, 43, 0x80)
	l.adds("a record", admin, 0, "eeee02aaaaaaaa20000412406f01ffff")
	cardPulled(t, r)
	log := l.records(admin)
	if len(log) != 3 {
		t.Fatalf("the log is %q, want three records", log)
	}

	// What moves by itself as time goes by is left out.
	machineState := func() map[machine.Key]machine.Value {
		out := hostState(r)
		maps.DeleteFunc(out, func(k machine.Key, _ machine.Value) bool {
			return k == machine.Quantity("chassis.energy0") || k == machine.Quantity("chassis.inlet0")
		})
		return out
	}
	before := machineState()
	var s *ipmiclient.Session
	var token string
	opens := func() { s, token = l.operates(), loginToken(t, r.n) }
	redfish := func(what string, want int) {
		t.Helper()
		if got := tokenStatus(t, r.n, token); got != want {
			t.Errorf("%s: a read in the Redfish session = %d, want %d", what, got, want)
		}
	}
	stays := func(what string) {
		t.Helper()
		admin := l.as(replayAccount, proto.PrivilegeAdministrator)
		if got := l.runs(what, admin, 0, getUserName, 4); !bytes.Equal(got, nameRequest(4, made.UserName)[1:]) {
			t.Errorf("%s: the user made over IPMI is %q", what, got)
		}
		l.wantLAN(what, admin, map[uint8][]byte{20: {43, 0x80}})
		l.wantRecords(what, admin, log...)
		if got := machineState(); !maps.Equal(got, before) {
			t.Errorf("%s: the machine is %v, want %v", what, got, before)
		}
	}

	opens()
	l.works("as opened", s)
	ipmiSet(t, r.n, "restarting", 204)
	redfish("as IPMI restarts", 200)
	clockAdvanced(t, r.n, "30s")
	l.ended("IPMI restarted", s)
	redfish("IPMI restarted", 200)
	stays("IPMI restarted")

	s = l.operates()
	wantSet(t, r.n, "crashed", "")
	l.works("as Redfish is crashed", s)
	wantSet(t, r.n, "up", "")
	l.works("Redfish crashed", s)
	redfish("Redfish crashed", 401)
	stays("Redfish crashed")

	opens()
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r.n)
	l.ended("the controller reset", s)
	redfish("the controller reset", 401)
	stays("the controller reset")
	l.in(made)

	opens()
	nodeCrashed(t, r)
	l = lanOf(t, r)
	l.ended("the node crashed", s)
	redfish("the node crashed", 401)
	stays("the node crashed")
	l.in(made)

	opens()
	snap := snapshotOf(t, r.n)
	l.works("a snapshot taken", s)
	redfish("a snapshot taken", 200)
	if strings.Contains(strings.ToLower(snap), "session") {
		t.Error("the snapshot tells of sessions")
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r.n)
	admin = l.as(replayAccount, proto.PrivilegeAdministrator)
	l.clears("a clear", admin, 0, l.reserves(admin))
	l.sets("another VLAN", admin, 0, 20, 44, 0x80)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	l.ended("restored, a session of the snapshot's time", s)
	l.ended("restored, one of since", admin)
	redfish("restored, a session of the snapshot's time", 401)
	stays("restored")
}
