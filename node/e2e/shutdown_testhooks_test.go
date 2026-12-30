// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// A reset of a controller that the node's end overtakes ends before the machine stops, and so before Serve returns.
func TestResetPastShutdown(t *testing.T) {
	n, err := levelRig(t, "update").New(t, clock.NewDriven(epoch))
	testkit.Must(t, err)
	stop := nodetest.Serving(t, n)
	adminWant(t, n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	s := stopping(t, "admin")
	go func() { // whose connection the node's end may close, unanswered
		_, _, _ = nodetest.AdminSent(n, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
	}()
	nodetest.Within(t, s.At["admin"])
	go func() { // once the end has begun, which closes the listener
		defer s.LetAll()
		for t.Context().Err() == nil {
			c, err := net.Dial(n.AdminAddr().Network(), n.AdminAddr().String())
			if err != nil {
				return
			}
			c.Close()
			time.Sleep(time.Millisecond)
		}
	}()
	stop()
	if n.Sim().Save().Lockdown { // which the reset lifts last
		t.Error("Serve returned before the reset ended")
	}
	if f := n.Validity().Failures; len(f) != 0 {
		t.Errorf("the node lists %+v, want the reset taken", f)
	}
}
