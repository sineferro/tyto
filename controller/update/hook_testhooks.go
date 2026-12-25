// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package update

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
)

// hook is a func that a test may have called at one step.
type hook struct{ atomic.Pointer[func()] }

func (h *hook) call() {
	if f := h.Load(); f != nil {
		(*f)()
	}
}

func (h *hook) on(f func()) func() {
	h.Store(&f)
	return func() { h.Store(nil) }
}

// The hooks, each with the step that calls it below.
var moving, ending, taking hook

func moved()     { moving.call() }
func runEnded()  { ending.call() }
func unlanding() { taking.call() }

// watchers are the update watchers running.
var watchers sync.WaitGroup

func watching() func() {
	watchers.Add(1)
	return watchers.Done
}

// Unwatched waits until no update watcher runs, as one whose machine has stopped ends: so the watchers of a rig that
// is done call no hook of the next.
func Unwatched() { watchers.Wait() }

// OnMove has f called each time an update moves on in its phases or ends, and a Task that waits for a choice ends, until the
// returned func is called.
func OnMove(f func()) func() { return moving.on(f) }

// OnEnd has f called each time the ledger shows a run ended, until the returned func is called. An update that ends in
// its phases calls f with the controller's update state locked, so f must not wait there on anything that needs it.
func OnEnd(f func()) func() { return ending.on(f) }

// OnUnland has f called, with the controller's update state locked, each time a reset or a move is about to take from
// the controller an update nothing of which has reached the machine, until the returned func is called.
func OnUnland(f func()) func() { return taking.on(f) }

// SetDial has f open its connections by dial.
func (f *Fetch) SetDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	f.dial = dial
}
