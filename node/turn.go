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
	hurry  func()     // ends those of them that wait for node time, while drains
	hasty  int        // the acts under way that cannot wait for node time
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
	t.drains, t.hurry = false, nil
	t.held.Unlock()
	t.stirs.Broadcast()
	t.mu.Unlock()
}

// draining marks the beginning of the holder's wait for the requests under way. hurry ends those of them that wait for node
// time, and is called where an act is under way, or comes, that cannot wait for it.
func (t *turn) draining(hurry func()) {
	t.mu.Lock()
	t.drains, t.hurry = true, hurry
	hasty := t.hasty > 0
	t.stirs.Broadcast()
	t.mu.Unlock()
	if hasty {
		hurry()
	}
}

// drained marks its end.
func (t *turn) drained() {
	t.mu.Lock()
	t.drains, t.hurry = false, nil
	t.stirs.Broadcast()
	t.mu.Unlock()
}

// hastes says that an act is under way that takes the turn and cannot wait for node time, until what it returns is called. Such
// an act waits for the holder before it too, so that one is not to wait for node time either.
func (t *turn) hastes() (done func()) {
	t.mu.Lock()
	t.hasty++
	hurry := t.hurry
	t.mu.Unlock()
	if hurry != nil {
		hurry()
	}
	return func() {
		t.mu.Lock()
		t.hasty--
		t.mu.Unlock()
	}
}
