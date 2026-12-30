// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/rmcp/rmcptest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
)

// wantSilent is nodetest's of a node whose hook tells that each datagram was dropped.
func (l *lan) wantSilent(what string, s *rmcptest.Session) {
	l.T.Helper()
	dropped := make(chan struct{}, 8)
	faulting(l.T, func(_ int, unit string) {
		if unit == "ipmi-dropped" {
			dropped <- struct{}{}
		}
	})
	defer node.OnCrashPoint(nil)
	l.WantSilent(what, s, dropped)
}

// bmcBricked pulls the BMC of r as its image is written.
func bmcBricked(t *testing.T, r *replay) {
	t.Helper()
	images := []machine.FlashImage{{Component: "bmc", Firmware: "image", Version: "2.0", For: time.Minute}}
	if got := r.n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Flash{Images: images}}); got.Outcome != machine.Applied {
		t.Fatalf("the flash is %+v", got)
	}
	operated(t, r.n, "reseat", `{"component":"bmc"}`)
	if !r.n.Sim().Down() {
		t.Fatal("a BMC pulled as its image was written still answers")
	}
}

// nodeCrashed crashes the node of r once, and returns when it serves again.
func nodeCrashed(t *testing.T, r *replay) {
	t.Helper()
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
}
