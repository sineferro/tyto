// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sineferro/roost/platform/profile"
)

// comparisons counts sameSecret calls, and lastAgainst holds the digest the last one compared against, so a test
// can see that a check ran and what it was held to.
var (
	comparisons atomic.Int64
	lastAgainst atomic.Value // []byte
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
var waiting, looking, writeWaiting hook

func waits()      { waiting.call() }
func looked()     { looking.call() }
func writeWaits() { writeWaiting.call() }

// onLook has f called for each report entry a refresh looks at, until the returned func is called.
func onLook(f func()) func() { return looking.on(f) }

func compared(held secret) {
	comparisons.Add(1)
	lastAgainst.Store(slices.Clone(held.d))
}

// OnWait has f called each time an operator's call waits for a write under way, until the returned func is called.
func OnWait(f func()) func() { return waiting.on(f) }

// OnWriteWait has f called each time a write waits for its turn, until the returned func is called.
func OnWriteWait(f func()) func() { return writeWaiting.on(f) }

// posts are the functions posted calls, by destination.
var posts sync.Map

func posted(ctx context.Context, destination string, took bool) {
	if f, ok := posts.Load(destination); ok {
		(*f.(*func(context.Context, bool)))(ctx, took)
	}
}

// OnPosted has f called each time destination answers a push, with the push's context and whether the answer was a 2xx,
// until the returned func is called. f runs on the push's worker once it has read the answer, before it judges it.
func OnPosted(destination string, f func(ctx context.Context, took bool)) func() {
	posts.Store(destination, &f)
	return func() { posts.Delete(destination) }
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
