// SPDX-License-Identifier: BSD-3-Clause

package e

import "testing"

var runs int

// Run with -count=2 (run-count2.json): T-GCX-060 passes the first time and fails the second.
func TestRepeated(t *testing.T) {
	runs++
	t.Run("T-GCX-060", func(t *testing.T) {
		if runs > 1 {
			t.Error("second run fails")
		}
	})
	t.Run("T-GCX-061", func(t *testing.T) {})
}
