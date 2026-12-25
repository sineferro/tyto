// SPDX-License-Identifier: BSD-3-Clause

package node

import "testing"

// What a controller does by itself keeps the operator, and so a level move, waiting, as an operator's act does.
func TestItselfHoldsOffTheOperator(t *testing.T) {
	n, held := &Node{}, false
	n.itself(func() {
		if held = !n.opmu.TryLock(); !held {
			n.opmu.Unlock()
		}
	})
	if !held || !n.opmu.TryLock() {
		t.Errorf("the operator's lock was held during it %v, want it held then and free after", held)
	}
}
