// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/testkit"
)

// assembled is the start of a rig whose families a test has edited, from the parts it holds.
func assembled(t testing.TB, c rig, from origin) (*admission.Resolved, error) {
	t.Helper()
	var pl *platform.Platform
	if c.Platform != "" {
		var err error
		if pl, err = admitted.PlatformIn(c.roost, c.Platform, c.Bundle); err != nil {
			t.Fatal(err)
		}
	}
	return admission.Assembled(admission.Given{Store: c.Capture, Report: from.report, Table: c.Profiles, Platform: pl,
		Pin: c.PinWrites})
}

// withClasses lands the BMC's writes where classes say, in every node the test starts.
func withClasses(t testing.TB, classes map[controller.Place]controller.WriteRule) {
	t.Helper()
	hooks.OnNodeWriteClasses(classes)
	t.Cleanup(func() { hooks.OnNodeWriteClasses(nil) })
}

// stoppable serves cfg on clk until stop is called or the test ends.
func stoppable(t *testing.T, cfg rig, clk clock.Clock) (*replay, func()) {
	t.Helper()
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			if err := nodetest.Within(t, done); err != nil {
				t.Errorf("Serve = %v", err)
			}
		}
	}
	t.Cleanup(stop)
	return &replay{n: n, client: wireClient(t, n.RedfishAddr().String()), account: replayAccount}, stop
}

// faulting sets f as the node fault hook until the test ends.
func faulting(t *testing.T, f func(node int, unit string)) {
	t.Helper()
	onCrashPoint(f)
	t.Cleanup(func() { onCrashPoint(nil) })
}

// supervised serves a node numbered index until the test ends.
func supervised(t *testing.T, index int) *Node {
	t.Helper()
	return servingOn(t, supervisedConfig(t, index), clock.NewDriven(epoch))
}

// panicsOnce panics the first time node index enters unit.
func panicsOnce(t *testing.T, index int, unit string) {
	t.Helper()
	panicsAfter(t, index, unit, 0)
}

// panicsAfter lets node index enter unit pass times, then panics the next time it does.
func panicsAfter(t *testing.T, index int, unit string, pass int) {
	t.Helper()
	var left atomic.Int32
	left.Store(int32(pass) + 1)
	faulting(t, func(node int, u string) {
		if node == index && u == unit && left.Add(-1) == 0 {
			panic("a bug in the " + u)
		}
	})
}

// supervisedConfig is the settings of the node supervised serves.
func supervisedConfig(t *testing.T, index int) rig {
	t.Helper()
	cfg := rootCfg(t, testkit.Loopback())
	cfg.Capture, cfg.Profiles, cfg.Index = sessionStore(t, sessionCapture(300)), withRules(t, nil), index
	cfg.Accounts = []controller.Account{nodeAdmin}
	return cfg
}
