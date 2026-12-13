// SPDX-License-Identifier: BSD-3-Clause

package f

import (
	"os"
	"testing"
)

// The package fails after T-GCX-070 passed, with no failing test to blame.
func TestMain(m *testing.M) {
	m.Run()
	os.Exit(1)
}

func TestAfter(t *testing.T) {
	t.Run("T-GCX-070", func(t *testing.T) {})
}
