// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	surf "github.com/sineferro/tyto/view/life"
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

const imageL2 = "IMG-ALPHA-STD-L2.bin"

// watch is what a test sees of node 1's self-levelling: decided receives once for each decision it takes, after it is
// made, and held is closed once the watcher waits where the test holds it.
type watch struct {
	decided <-chan struct{}
	held    <-chan struct{}
}

// watched follows node 1's self-levelling. Where at names a point of the watcher ("watch" as it begins, "watching" as
// it waits for the machine), the watcher is held there the first time it comes to it, until the release given is
// called, which the test defers so that it runs before the node is shut down. Each of units holds the node there
// the first time it comes to it, as stopping does.
func watched(t *testing.T, at string, units ...string) (watch, nodetest.Stops, func()) {
	t.Helper()
	decided, held, let := make(chan struct{}, 64), make(chan struct{}), make(chan struct{})
	s := nodetest.Stops{At: map[string]chan struct{}{}, Let: map[string]func(){}}
	gates, taken := map[string]chan struct{}{}, map[string]*atomic.Bool{}
	for _, u := range units {
		gate := make(chan struct{})
		s.At[u], gates[u], taken[u], s.Let[u] = make(chan struct{}), gate, &atomic.Bool{}, sync.OnceFunc(func() { close(gate) })
	}
	var once sync.Once
	faulting(t, func(node int, unit string) {
		switch {
		case node != 1:
		case unit == "self-levelled":
			decided <- struct{}{}
		case unit == at:
			once.Do(func() {
				close(held)
				<-let
			})
		case gates[unit] != nil && taken[unit].CompareAndSwap(false, true):
			close(s.At[unit])
			<-gates[unit]
		}
	})
	t.Cleanup(s.LetAll)
	return watch{decided: decided, held: held}, s, sync.OnceFunc(func() { close(let) })
}

// written makes version the active image of the node's machine as its own command, which no operator's act settles.
func written(t *testing.T, n *node.Node, version string) {
	t.Helper()
	res := n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.WriteSlot{Component: "bmc", Firmware: "image", Slot: statekey.Active, Version: version}})
	if res.Outcome != machine.Applied {
		t.Fatalf("the write of %s was %+v, want applied", version, res)
	}
}

// awaitSurface waits for the node's surface to be in want, and gives its status.
func awaitSurface(t *testing.T, n *node.Node, want surf.State) surf.Status {
	t.Helper()
	s := n.Surface()
	for {
		changed := s.Changed()
		if st := s.Status(); st.State == want {
			return st
		}
		select {
		case <-changed:
		case <-time.After(surfaceWait):
			t.Fatalf("the surface is %s, never %s", s.Status().State, want)
		}
	}
}

// faulting sets f as the node fault hook until the test ends.
func faulting(t *testing.T, f func(node int, unit string)) {
	t.Helper()
	node.OnCrashPoint(f)
	t.Cleanup(func() { node.OnCrashPoint(nil) })
}

// storedAt is the node's settings that classify the system's asset tag as a stored value, the one place a write of the
// machine's own is kept.
func storedAt(t *testing.T, m *machines.M) rig {
	t.Helper()
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	withClasses(t, map[controller.Place]controller.WriteRule{{Path: m.System(), Pointer: "/AssetTag"}: {
		Class: controller.WriteStored}})
	return cfg
}

// supervised serves a node numbered index until the test ends.
func supervised(t *testing.T, index int) *node.Node {
	t.Helper()
	return servingOn(t, supervisedConfig(t, index), clock.NewDriven(epoch))
}

// withClasses lands the BMC's writes where classes say, in every node the test starts.
func withClasses(t testing.TB, classes map[controller.Place]controller.WriteRule) {
	t.Helper()
	node.OnWriteClasses(classes)
	t.Cleanup(func() { node.OnWriteClasses(nil) })
}

// operatedBatches is operated, returning the batches the act published.
func operatedBatches(t *testing.T, n *node.Node, act, body string) []machine.Batch {
	t.Helper()
	seq := n.Machine().View().Seq()
	operated(t, n, act, body)
	b, _, _ := n.Machine().Events(seq)
	return b
}

// takes tells on the channel it gives each push d answers with a 2xx, once the node has read the answer: an event in flight
// when the node moves is sent again, so a test that moves once a destination has an event waits for this first.
func takes(t *testing.T, d *sink) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 64)
	t.Cleanup(controller.OnPosted(d.URL, func(_ context.Context, took bool) {
		if took {
			ch <- struct{}{}
		}
	}))
	return ch
}
