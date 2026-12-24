// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"time"

	"github.com/sineferro/tyto/controller"
)

// The firmware's clock is the BMC's, told by the one clock every time it shows is told by. Neither call takes the operator's
// lock, which whoever closes the controller, and so waits for the caller, may hold.

// date is the time the firmware's clock is to read now.
func (e *Controller) date() time.Time {
	return e.node.Sim().Time(controller.Live(e.node.Machine().View()))
}

// dateSet takes a time the firmware set its clock to as the controller's.
func (e *Controller) dateSet(at time.Time) { e.node.Sim().SetTime(at) }
