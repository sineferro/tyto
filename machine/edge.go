// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"

	"github.com/sineferro/roost/platform/statekey"
)

// Dead says of each of the external feeds whether it gives the machine nothing now: it is lost, or the machine has no AC.
func (m *Core) Dead(feeds []string) []bool {
	dead := make([]bool, len(feeds))
	m.submit(func() {
		dark := m.head.text(statekey.UnitPower) == statekey.ACOff
		for i, f := range feeds {
			dead[i] = dark || slices.Contains(m.lostFeeds, f)
		}
	})
	return dead
}
