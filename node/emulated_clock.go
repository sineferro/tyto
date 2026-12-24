// SPDX-License-Identifier: BSD-3-Clause

package node

import "time"

// The firmware's clock is the BMC's, told by the one clock every time it shows is told by. Neither call takes the operator's
// lock, which whoever closes the controller, and so waits for the caller, may hold.

// date is the time the firmware's clock is to read now.
func (e *emulatedBMC) date() time.Time {
	mo := e.n.modelNow()
	if mo == nil {
		return e.n.clk.Now()
	}
	return e.n.current().Time(mo.m.View())
}

// dateSet takes a time the firmware set its clock to as the controller's.
func (e *emulatedBMC) dateSet(at time.Time) { e.n.current().SetTime(at) }
