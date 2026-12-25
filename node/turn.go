// SPDX-License-Identifier: BSD-3-Clause

package node

import "sync"

// turn is the turn to change what the node runs as, which a level move, a restore or a settling holds, one at a time. Its
// holder may wait for the requests under way, and one of those for node time that only the operator moves: so the holder says
// while it waits, and what settles an operator's act then gives up its own wait for the turn. The lock of its state is a leaf:
// no other lock of the node's is taken with it held.
type turn struct {
	held sync.Mutex

	mu     sync.Mutex
	stirs  *sync.Cond // signalled as the holder begins to wait for requests, and as the turn ends
	drains bool       // the holder waits for the requests under way
}

func newTurn() *turn {
	t := &turn{}
	t.stirs = sync.NewCond(&t.mu)
	return t
}

// take waits for the turn, whatever its holder waits for.
func (t *turn) take() { t.held.Lock() }

// takeUndrained waits for the turn too, but gives up where its holder waits for the requests under way, and says whether it
// took it.
func (t *turn) takeUndrained() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for !t.held.TryLock() {
		if t.drains {
			return false
		}
		t.stirs.Wait()
	}
	return true
}

// end lets go of the turn, and of a wait for requests that a panic cut short.
func (t *turn) end() {
	t.mu.Lock()
	t.drains = false
	t.held.Unlock()
	t.stirs.Broadcast()
	t.mu.Unlock()
}

// draining marks the holder's wait for the requests under way, from its beginning (on) to its end.
func (t *turn) draining(on bool) {
	t.mu.Lock()
	t.drains = on
	t.stirs.Broadcast()
	t.mu.Unlock()
}
