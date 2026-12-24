// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"testing"

	proto "github.com/sineferro/roost/ipmi"
)

// What the machine and the clients have done since is no fault of the family, so that a node comes back from a crash over it.
func TestIPMIOEMCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	l.answers("set", s, 0, countedOEM, rackCommand, racked("row 9")...)
	signalHeld(t, r, "card1.temp0", "70000")
	operated(t, r.n, "remove", `{"component":"card1"}`)
	nodeCrashed(t, r)
	s = l.in(replayAccount)
	l.wantCard("after a crash", s, 0, 0, "SYN-CRD-0001")
	l.wantRack("after a crash", s, "row 9")
}
