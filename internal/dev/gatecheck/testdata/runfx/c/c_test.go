// SPDX-License-Identifier: BSD-3-Clause

package c

import "testing"

func TestBroken(t *testing.T) {
	t.Run("T-GCX-030", func(t *testing.T) {})
	undefined()
}
