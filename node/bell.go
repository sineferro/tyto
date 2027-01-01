// SPDX-License-Identifier: BSD-3-Clause

package node

import "sync"

// bell wakes all that wait for it. Its lock is a leaf, and who waits holds none.
type bell struct {
	mu   sync.Mutex
	next chan struct{} // nil while nobody waits
}

// heard gives what is closed at the next ring.
func (b *bell) heard() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next == nil {
		b.next = make(chan struct{})
	}
	return b.next
}

func (b *bell) ring() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next != nil {
		close(b.next)
		b.next = nil
	}
}
