// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// What the machine and the clients have done since is no fault of the family, so that a node comes back from a crash over it.
func TestIPMIOEMCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.As(replayAccount, rmcp.PrivilegeOperator)
	l.Answers("set", s, 0, countedOEM, rackCommand, racked("row 9")...)
	signalHeld(t, r, "card1.temp0", "70000")
	operated(t, r.n, "remove", `{"component":"card1"}`)
	nodeCrashed(t, r)
	s = l.In(replayAccount)
	l.wantCard("after a crash", s, 0, 0, "SYN-CRD-0001")
	l.WantRack("after a crash", s, "row 9")
}

// A write leaves the controller as the PATCH that says the same does, and passes what that does.
func TestIPMIOEMWrites(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.As(replayAccount, rmcp.PrivilegeOperator)
	shows := func(what, want string) {
		t.Helper()
		l.WantRack(what, s, want)
		if got := shownText(t, r, theManager, "/ServiceIdentification"); got != want {
			t.Errorf("%s: Redfish shows %q, want %q", what, got, want)
		}
	}
	shows("as captured", "rack 7 unit 3")
	l.Answers("set", s, 0, countedOEM, rackCommand, racked("<made-up> & 12")...)
	shows("set", "<made-up> & 12")
	byRedfish := modelServed(t, levelRig(t, "counted"))
	wantPatched(t, byRedfish, theManager, `{"ServiceIdentification":"<made-up> & 12"}`)
	a, b := r.Fetch(t, "GET", theManager), byRedfish.Fetch(t, "GET", theManager)
	aTag, _ := wire.Get(a.Headers, "ETag")
	if bTag, ok := wire.Get(b.Headers, "ETag"); !ok || aTag != bTag || !bytes.Equal(a.Body, b.Body) {
		t.Errorf("it leaves %s of\n%s, want %s of\n%s as a PATCH does", aTag, a.Body, bTag, b.Body)
	}
	if a, b := r.n.Sim().Save().Store, byRedfish.n.Sim().Save().Store; len(a) != 1 ||
		!slices.EqualFunc(a, b, func(x, y controller.StoredValue) bool {
			return x.Place == y.Place && bytes.Equal(x.Value, y.Value)
		}) {
		t.Errorf("it leaves %s, want %s as a PATCH does", a, b)
	}
	l.Answers("no text", s, countedField, countedOEM, rackCommand, racked("a\xff")...)
	l.Answers("as a user", l.In(replayAccount), countedLevel, countedOEM, rackCommand, racked("user")...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	l.Answers("in lockdown", s, countedState, countedOEM, rackCommand, racked("locked")...)
	shows("after the refusals", "<made-up> & 12")
	adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set", `{"controller":"bmc","path":"`+theManager+
		`","pointer":"/ServiceIdentification","value":"pinned"}`)
	l.WantRack("under a pin, which is of Redfish's view alone", s, "<made-up> & 12")
	for _, path := range []string{"/admin/v1/ipmi-requests", "/admin/v1/status"} {
		served := nodetest.AdminRead(t, r.n, path)
		if strings.Contains(served, "made-up") || strings.Contains(served, "6d6164652d7570") {
			t.Errorf("%s tells what was written", path)
		}
	}
}
