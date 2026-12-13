// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package capture

// LowerBodies sets the most bytes a capture's bodies total to n until the func it returns restores it.
func LowerBodies(n int64) (restore func()) {
	saved := maxBodies
	maxBodies = n
	return func() { maxBodies = saved }
}

// ProcessOrder ranks the conditions a run that sanitizes can end with.
var ProcessOrder = processOrder
