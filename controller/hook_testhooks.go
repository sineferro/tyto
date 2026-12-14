// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sineferro/tyto/platform/profile"
)

// comparisons counts sameSecret calls, and lastAgainst holds the digest the last one compared against, so a test
// can see that a check ran and what it was held to.
var (
	comparisons atomic.Int64
	lastAgainst atomic.Value // []byte
)

// waiting is what waits calls.
var waiting atomic.Pointer[func()]

func waits() {
	if f := waiting.Load(); f != nil {
		(*f)()
	}
}

// moving is what moved calls.
var moving atomic.Pointer[func()]

// watchers are the update watchers running.
var watchers sync.WaitGroup

func watching() func() {
	watchers.Add(1)
	return watchers.Done
}

// Unwatched waits until no update watcher runs, as one whose machine has stopped ends: so the watchers of a rig that
// is done call no hook of the next.
func Unwatched() { watchers.Wait() }

func moved() {
	if f := moving.Load(); f != nil {
		(*f)()
	}
}

// OnMove has f called each time an update moves on in its phases or ends, until the returned func is called.
func OnMove(f func()) func() {
	moving.Store(&f)
	return func() { moving.Store(nil) }
}

// ending is what runEnded calls.
var ending atomic.Pointer[func()]

func runEnded() {
	if f := ending.Load(); f != nil {
		(*f)()
	}
}

// OnEnd has f called each time the ledger shows a run ended, until the returned func is called. An update that ends in
// its phases calls f with the controller's update state locked, so f must not wait there on anything that needs it.
func OnEnd(f func()) func() {
	ending.Store(&f)
	return func() { ending.Store(nil) }
}

// writeWaiting is what writeWaits calls.
var writeWaiting atomic.Pointer[func()]

func writeWaits() {
	if f := writeWaiting.Load(); f != nil {
		(*f)()
	}
}

func compared(held secret) {
	comparisons.Add(1)
	lastAgainst.Store(slices.Clone(held.d))
}

// OnWait has f called each time an operator's call waits for a write under way, until the returned func is called.
func OnWait(f func()) func() {
	waiting.Store(&f)
	return func() { waiting.Store(nil) }
}

// OnWriteWait has f called each time a write waits for its turn, until the returned func is called.
func OnWriteWait(f func()) func() {
	writeWaiting.Store(&f)
	return func() { writeWaiting.Store(nil) }
}

// Comparisons is how many credential comparisons the package has made.
func Comparisons() int64 { return comparisons.Load() }

// WithManager names the manager resource whose reset action restarts the controller, on writes set before it.
func WithManager(path string) Option {
	return func(s *settings) {
		if s.writes != nil {
			w := *s.writes
			w.Manager = path
			s.writes = &w
		}
	}
}

// WithPrecondition sets the family's answer to a PATCH under a stale If-Match, on writes set before it.
func WithPrecondition(f profile.Value[profile.Refusal]) Option {
	return func(s *settings) {
		if s.writes != nil {
			w := *s.writes
			w.Forms.Precondition = f
			s.writes = &w
		}
	}
}

// SetDial has f open its connections by dial.
func (f *Fetch) SetDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	f.dial = dial
}
