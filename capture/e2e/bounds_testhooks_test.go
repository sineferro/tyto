// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/capture"
)

// lowerBodies lowers the most bytes a capture's bodies total to n until t ends.
func lowerBodies(t *testing.T, n int64) { t.Cleanup(capture.LowerBodies(n)) }
