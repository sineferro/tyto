// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// A reset of a controller that the node's end overtakes, its machine stopped by then, ends as any other.
func TestResetPastShutdown(t *testing.T) {
	n, err := levelRig(t, "update").New(t, clock.NewDriven(epoch))
	testkit.Must(t, err)
	stop := nodetest.Serving(t, n)
	adminWant(t, n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
	s := stopping(t, "admin")
	go func() { // whose connection the node's end closes, unanswered
		_, _, _ = nodetest.AdminSent(n, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
	}()
	nodetest.Within(t, s.At["admin"])
	stop()
	s.LetAll()
	// The reset lifts the lockdown last, once the machine has answered it.
	for end := time.Now().Add(failsafe); n.Sim().Save().Lockdown; time.Sleep(time.Millisecond) {
		if f := n.Validity().Failures; len(f) != 0 {
			t.Fatalf("the node lists %+v, want the reset taken", f)
		}
		if time.Now().After(end) {
			t.Fatal("the reset never ended")
		}
	}
}
