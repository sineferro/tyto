// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package roost

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/internal/yamlread"
)

// HoldParses makes each parse of a machine wait for the function it returns, until the test ends, and counts them in
// parses. waiting is the readings waiting on parses under way.
func HoldParses(t testing.TB) (parses *atomic.Int32, waiting func() int, release func()) {
	parses, hold := new(atomic.Int32), make(chan struct{})
	was := parse
	parse = func(key string, data []byte, shared *yamlread.Reader) (*Oracle, bool, error) {
		parses.Add(1)
		<-hold
		return was(key, data, shared)
	}
	t.Cleanup(func() { parse = was })
	return parses, func() int {
		flights.Lock()
		defer flights.Unlock()
		n := 0
		for _, f := range flights.at {
			n += f.waiting
		}
		return n
	}, sync.OnceFunc(func() { close(hold) })
}
