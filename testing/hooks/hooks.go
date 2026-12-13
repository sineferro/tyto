// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import "sync"

// slot holds one hook. A fire function reads it under the lock and calls it outside, so a hook may block.
type slot[T any] struct {
	mu sync.Mutex
	v  T
}

func (s *slot[T]) set(v T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.v = v
}

func (s *slot[T]) get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}
