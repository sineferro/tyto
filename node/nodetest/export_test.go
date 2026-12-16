// SPDX-License-Identifier: BSD-3-Clause

package nodetest

import "time"

// SetJoinFailsafe has Joined wait d before it reports, until the returned func is called.
func SetJoinFailsafe(d time.Duration) func() {
	old := joinFailsafe
	joinFailsafe = d
	return func() { joinFailsafe = old }
}
