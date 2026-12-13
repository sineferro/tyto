// SPDX-License-Identifier: BSD-3-Clause

package d

import "testing"

// The panic cuts T-GCX-041 off after it started; T-GCX-040 finished first.
func TestInterrupted(t *testing.T) {
	t.Run("T-GCX-040", func(t *testing.T) {})
	t.Run("T-GCX-041", func(t *testing.T) { panic("cut off") })
	t.Run("T-GCX-042", func(t *testing.T) {})
}
