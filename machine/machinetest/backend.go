// SPDX-License-Identifier: BSD-3-Clause

package machinetest

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/backend"
)

var _ backend.Backend = (*Backend)(nil)

// Backend is a host backend that records its orders and runs nothing. Safe for concurrent use.
type Backend struct {
	mu     sync.Mutex
	orders []backend.Order
	more   chan struct{}
	stall  chan struct{} // closed as the stall ends; nil with none
}

// NewBackend returns a backend that was given no order.
func NewBackend() *Backend { return &Backend{more: make(chan struct{})} }

// Do records o, and returns once no stall that stood as it did so stands.
func (b *Backend) Do(o backend.Order) {
	b.mu.Lock()
	b.orders = append(b.orders, o)
	close(b.more)
	b.more = make(chan struct{})
	stall := b.stall
	b.mu.Unlock()
	if stall != nil {
		<-stall
	}
}

// Stall keeps every later Do from returning until the function it returns is first called.
func (b *Backend) Stall() func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	stall := make(chan struct{})
	b.stall = stall
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.stall = nil
		close(stall)
	})
}

// Orders waits until Do was given n orders, one it has not returned from included, and returns all it was given.
func (b *Backend) Orders(t testing.TB, n int) []backend.Order {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		b.mu.Lock()
		got, more := slices.Clone(b.orders), b.more
		b.mu.Unlock()
		if len(got) >= n {
			return got
		}
		select {
		case <-more:
		case <-deadline:
			t.Fatalf("the backend got %+v, want %d orders", got, n)
		}
	}
}

// Carried is a backend that tells of each order, by its Op, once B has carried it out.
type Carried struct {
	B   backend.Backend
	Out chan string
}

// Do has B carry out o, and tells of it.
func (c *Carried) Do(o backend.Order) {
	c.B.Do(o)
	c.Out <- string(o.Op)
}
