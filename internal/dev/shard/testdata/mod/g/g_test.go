// SPDX-License-Identifier: BSD-3-Clause

package g

import "testing"

func TestLong(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
}

func TestQuick(t *testing.T) {}
