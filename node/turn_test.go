// SPDX-License-Identifier: BSD-3-Clause

package node

import "testing"

func TestTurnEndedWhileDraining(t *testing.T) {
	turn := newTurn()
	func() {
		defer func() { _ = recover() }()
		turn.take()
		defer turn.end()
		turn.draining(func() {})
		panic("a wait for requests that crashes")
	}()
	turn.take()
	defer turn.end()
	if turn.drains {
		t.Error("the next holder is taken for one that waits for requests, so nothing settles before it answers")
	}
}
