// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	proto "github.com/sineferro/tyto/internal/ipmi"
)

// A crash keeps what clients set in either table, and IPMI's key of it.
func TestIPMISplitCrash(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", splitUsers("plain")))
	l := lanOf(t, r)
	made := controller.Account{UserName: "made", Password: "made-pw-0123"}
	l.enrols(l.as(replayAccount, proto.PrivilegeAdministrator), 5, made)
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
	l = lanOf(t, r)
	if got := l.userID(l.in(made)); got != 5 {
		t.Errorf("after the crash the user has the id %d, want 5", got)
	}
	if got := r.redfish(t, made); got != 401 {
		t.Errorf("after the crash Redfish answers a user of IPMI's own %d, want 401", got)
	}
	if got := lostKeys(r.n); len(got) != 0 {
		t.Errorf("the status lists %q without a key", got)
	}
}

func TestIPMIAccountsCrash(t *testing.T) {
	log := &guardedBuffer{}
	r, made, changed, _ := ipmiWritten(t, log, "L1", "L2")
	was := r.n.current()
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	if status := tried(t, addr, "/redfish/v1"); status != 0 {
		t.Fatalf("the panicking request was answered %d", status)
	}
	servingAgain(t, addr)
	if r.n.current() == was {
		t.Fatal("the controller outlived the crash")
	}
	wantCarried(t, "after a crash", r, made, changed)
	for _, secret := range []string{made.Password, changed.Password} {
		if strings.Contains(log.String(), secret) {
			t.Error("the log of the crash holds a password")
		}
	}
}
