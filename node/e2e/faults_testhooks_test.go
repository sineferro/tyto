// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import "testing"

// A crash restarts the node through its supervisor, as a panic in a request does; the faults the operator armed are
// still listed and still applied by the life that follows.
func TestFaultsAcrossRestart(t *testing.T) {
	n := supervised(t, 3)
	token := loginToken(t, n)
	f := armed(t, n, `{"kind":"status","method":"GET","path":"`+chassisAt+`","status":500,"body":"empty"}`)
	panicsOnce(t, 3, "redfish")
	c, br := sent(t, n.RedfishAddr().String(), systemsAt, token)
	if status, closed := answerOrClose(t, c, br); status != 0 || !closed {
		t.Errorf("the request whose view panicked was answered %d", status)
	}
	restarted(t, n, "redfish", token)
	if l := faultList(t, n); len(l) != 1 || l[0].ID != f.ID {
		t.Errorf("after a restart listed %+v, want the fault", l)
	}
	if got := redfishDo(t, n, "GET", chassisAt, "", "Authorization", basicOf(nodeAdmin)); got.Status != 500 {
		t.Errorf("GET %s after the restart = %d, want the fault's 500", chassisAt, got.Status)
	}
	if got := redfishDo(t, n, "GET", systemsAt, "", "Authorization", basicOf(nodeAdmin)); got.Status != 200 {
		t.Errorf("GET %s after the restart = %d, want 200: the fault names another path", systemsAt, got.Status)
	}
}
