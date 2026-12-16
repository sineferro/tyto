// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/hooks"
	surf "github.com/sineferro/tyto/view/life"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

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
func watched(t *testing.T, at string, units ...string) (watch, stops, func()) {
	t.Helper()
	decided, held, let := make(chan struct{}, 64), make(chan struct{}), make(chan struct{})
	s := stops{at: map[string]chan struct{}{}, let: map[string]func(){}}
	gates, taken := map[string]chan struct{}{}, map[string]*atomic.Bool{}
	for _, u := range units {
		gate := make(chan struct{})
		s.at[u], gates[u], taken[u], s.let[u] = make(chan struct{}), gate, &atomic.Bool{}, sync.OnceFunc(func() { close(gate) })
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
			close(s.at[unit])
			<-gates[unit]
		}
	})
	t.Cleanup(s.letAll)
	return watch{decided: decided, held: held}, s, sync.OnceFunc(func() { close(let) })
}

// written makes version the active image of the node's machine as its own command, which no operator's act settles.
func written(t *testing.T, n *node.Node, version string) {
	t.Helper()
	res := n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.WriteSlot{Component: "bmc", Firmware: "image", Slot: machine.Active, Version: version}})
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

// panicsOnce panics the first time node index enters unit.
func panicsOnce(t *testing.T, index int, unit string) {
	t.Helper()
	panicsAfter(t, index, unit, 0)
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

func stopping(t *testing.T, units ...string) stops {
	t.Helper()
	s := stops{at: map[string]chan struct{}{}, let: map[string]func(){}}
	gates, taken := map[string]chan struct{}{}, map[string]*atomic.Bool{}
	for _, u := range units {
		gate := make(chan struct{})
		s.at[u], gates[u], taken[u], s.let[u] = make(chan struct{}), gate, &atomic.Bool{}, sync.OnceFunc(func() { close(gate) })
	}
	faulting(t, func(node int, u string) {
		if gate, ok := gates[u]; ok && node == 1 && taken[u].CompareAndSwap(false, true) {
			close(s.at[u])
			<-gate
		}
	})
	t.Cleanup(s.letAll)
	return s
}

// stops holds node 1 the first time it enters each unit named, until the test lets it go: at is closed once it is held
// there. Whatever is still held is let go when the test ends.
type stops struct {
	at  map[string]chan struct{}
	let map[string]func()
}

func (s stops) letAll() {
	for _, let := range s.let {
		let()
	}
}

// draining waits for the level s holds to wait for the requests under way, and fails the test where it moved the node
// first.
func (s stops) draining(t *testing.T) {
	t.Helper()
	select {
	case <-s.at["drain"]:
	case <-s.at["left"]:
		t.Error("the act moved the node with a request under way")
	case <-time.After(failsafe):
		t.Fatal("the act neither waited for the requests under way nor moved the node")
	}
}

// movedBut lets every unit s holds go but last, and waits for the level to hold there: the old life still serves,
// its door decided.
func (s stops) movedBut(t *testing.T, last string) {
	t.Helper()
	for u, let := range s.let {
		if u != last {
			let()
		}
	}
	nodetest.Within(t, s.at[last])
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

// supervisedConfig is the settings of the node supervised serves.
func supervisedConfig(t *testing.T, index int) rig {
	t.Helper()
	cfg := rootCfg(t, testkit.Loopback())
	cfg.Capture, cfg.Profiles, cfg.Index = sessionStore(t, sessionCapture(300)), withRules(t, nil), index
	cfg.Accounts = []controller.Account{nodeAdmin}
	return cfg
}

// withClasses lands the BMC's writes where classes say, in every node the test starts.
func withClasses(t testing.TB, classes map[controller.Place]controller.WriteRule) {
	t.Helper()
	hooks.OnNodeWriteClasses(classes)
	t.Cleanup(func() { hooks.OnNodeWriteClasses(nil) })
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
