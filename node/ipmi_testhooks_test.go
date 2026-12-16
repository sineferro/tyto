// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"strings"
	"testing"
)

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
