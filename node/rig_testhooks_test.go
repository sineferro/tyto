// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// supervisedConfig is the settings of the node supervised serves.
func supervisedConfig(t *testing.T, index int) rig {
	t.Helper()
	return rig{Rig: nodetest.SupervisedRig(t, index)}
}

// panicsOnce panics the first time node index enters unit.
func panicsOnce(t *testing.T, index int, unit string) {
	t.Helper()
	faulting(t, nodetest.PanicsAfter(index, unit, 0))
}

// panicsAfter lets node index enter unit pass times, then panics the next time it does.
func panicsAfter(t *testing.T, index int, unit string, pass int) {
	t.Helper()
	faulting(t, nodetest.PanicsAfter(index, unit, pass))
}

// stopping holds node 1 at units, until the test lets it go.
func stopping(t *testing.T, units ...string) nodetest.Stops {
	t.Helper()
	return nodetest.Stopping(t, faulting, units...)
}

// stoppable serves cfg on clk until stop is called or the test ends.
func stoppable(t *testing.T, cfg rig, clk clock.Clock) (*replay, func()) {
	t.Helper()
	n, err := cfg.New(t, clk)
	if err != nil {
		t.Fatal(err)
	}
	stop := nodetest.Serving(t, n)
	return &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n}, stop
}

// withClasses lands the BMC's writes where classes say, in every node the test starts.
func withClasses(t testing.TB, classes map[controller.Place]controller.WriteRule) {
	t.Helper()
	OnWriteClasses(classes)
	t.Cleanup(func() { OnWriteClasses(nil) })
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
