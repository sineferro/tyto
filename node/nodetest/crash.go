// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Stops holds node 1 the first time it enters each unit named, until the test lets it go: At is closed once it is held
// there. Whatever is still held is let go when the test ends.
type Stops struct {
	At  map[string]chan struct{}
	Let map[string]func()
}

// Stopping holds node 1 at units, by a hook on the nodes' units that faulting sets until the test ends.
func Stopping(t *testing.T, faulting func(*testing.T, func(node int, unit string)), units ...string) Stops {
	t.Helper()
	s := Stops{At: map[string]chan struct{}{}, Let: map[string]func(){}}
	gates, taken := map[string]chan struct{}{}, map[string]*atomic.Bool{}
	for _, u := range units {
		gate := make(chan struct{})
		s.At[u], gates[u], taken[u], s.Let[u] = make(chan struct{}), gate, &atomic.Bool{}, sync.OnceFunc(func() { close(gate) })
	}
	faulting(t, func(node int, u string) {
		if gate, ok := gates[u]; ok && node == 1 && taken[u].CompareAndSwap(false, true) {
			close(s.At[u])
			<-gate
		}
	})
	t.Cleanup(s.LetAll)
	return s
}

// LetAll lets go of every unit s holds.
func (s Stops) LetAll() {
	for _, let := range s.Let {
		let()
	}
}

// Draining waits for the level s holds to wait for the requests under way, and fails the test where it moved the node
// first.
func (s Stops) Draining(t *testing.T) {
	t.Helper()
	select {
	case <-s.At["drain"]:
	case <-s.At["left"]:
		t.Error("the act moved the node with a request under way")
	case <-time.After(Failsafe):
		t.Fatal("the act neither waited for the requests under way nor moved the node")
	}
}

// MovedBut lets every unit s holds go but last, and waits for the level to hold there: the old life still serves,
// its door decided.
func (s Stops) MovedBut(t *testing.T, last string) {
	t.Helper()
	for u, let := range s.Let {
		if u != last {
			let()
		}
	}
	Within(t, s.At[last])
}

// PanicsAfter is a hook on the nodes' units that lets node index enter unit pass times, then panics the next time it does.
func PanicsAfter(index int, unit string, pass int) func(node int, unit string) {
	var left atomic.Int64
	left.Store(int64(pass) + 1)
	return func(node int, u string) {
		if node == index && u == unit && left.Add(-1) == 0 {
			panic("a bug in the " + u)
		}
	}
}
