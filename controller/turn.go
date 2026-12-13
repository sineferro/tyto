// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"slices"
	"sync"
)

// turn is the writer turn: held by one at a time, and handed on in the order the waiters arrived, which a channel
// does not promise.
type turn struct {
	mu      sync.Mutex
	held    bool
	waiters []chan struct{}
}

// take waits for the turn and reports whether it holds it; it does not when ctx ends first. queued is called once
// the caller is in line, before it waits, and not at all when the turn was free.
func (t *turn) take(ctx context.Context, queued func()) bool {
	t.mu.Lock()
	if !t.held {
		t.held = true
		t.mu.Unlock()
		return true
	}
	me := make(chan struct{})
	t.waiters = append(t.waiters, me)
	t.mu.Unlock()
	queued()
	select {
	case <-me:
		return true
	case <-ctx.Done():
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := slices.Index(t.waiters, me); i >= 0 {
		t.waiters = slices.Delete(t.waiters, i, i+1)
		return false
	}
	// The turn was handed over as the context ended: pass it on rather than keep it.
	t.handOn()
	return false
}

// give hands the turn to the longest waiting caller, or leaves it free.
func (t *turn) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.handOn()
}

func (t *turn) handOn() {
	if len(t.waiters) == 0 {
		t.held = false
		return
	}
	close(t.waiters[0])
	t.waiters = t.waiters[1:]
}
