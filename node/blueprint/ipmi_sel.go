// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import "github.com/sineferro/tyto/controller"

// ipmiSEL is the system event log of the BMC's IPMI at the model's level, zero for none.
func (mo *Model) ipmiSEL() controller.SEL {
	set := mo.ipmi()
	if set == nil || set.SEL == nil {
		return controller.SEL{}
	}
	return controller.SEL{Log: set.SEL.Log, ClockAt: placeOf(set.SEL.ClockAt), NTPAt: placeOf(set.SEL.NTPAt)}
}
