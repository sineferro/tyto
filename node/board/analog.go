// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"math"
	"strconv"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// pushVolts sets the converter's inputs to what view holds of their signals. One that cannot be read is at 0 V, as a rail
// whose supply is off.
func (e *Controller) pushVolts(view machine.Instant) {
	if len(e.recipe.ADC) == 0 {
		return
	}
	volts := map[string]float64{}
	for _, x := range e.recipe.ADC {
		for _, in := range x.Channels {
			v, ok := view.Value(statekey.Quantity(in.Signal))
			n, err := strconv.ParseFloat(v.Text, 64)
			if !ok || v.Validity != machine.Valid || err != nil || math.IsNaN(n) {
				n = 0
			}
			volts[in.Signal] = n
		}
	}
	e.c.SetVolts(volts)
}
