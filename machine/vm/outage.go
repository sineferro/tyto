// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sineferro/tyto/machine/backend"
)

var _ backend.Mains = (*VM)(nil)

const outagePath = "/v0/card/power-cycle"

// FollowsAC implements [backend.Mains].
func (v *VM) FollowsAC() bool { return v.cfg.Orders != "" }

// darken tells the program that the machine lost its AC, and begins an era. The caller has the turn of the orders.
func (v *VM) darken() {
	ctx, done := v.answering(v.base, nil)
	defer done()
	switch status, _ := post(ctx, v.cfg.Orders, outagePath, nil); status {
	case http.StatusNoContent:
		v.logOrder("the program was told that the machine lost its AC, which ends a hold")
		v.beginEra(false)
	case 0:
		v.logOrder("the program did not answer as it was told that the machine lost its AC, and its hold ends here")
		v.beginEra(true)
	default:
		v.logOrder(fmt.Sprintf("the program knows of no loss of the AC, and its orders stand: it answered %d", status))
		v.mu.Lock()
		v.untold = false
		v.mu.Unlock()
	}
}

// lighten begins an era as the machine has its AC again. A hold of now is for what the program was asked for while there was
// none, as before it was told of the loss, and ends as that did. Else the program is not told again: what it serves may be in
// use elsewhere, and would lose its power once more. The caller has the turn of the orders.
func (v *VM) lighten() {
	ctx, done := v.answering(v.base, nil)
	defer done()
	switch o, err := v.askOrder(ctx, nil); {
	case err != nil:
		v.beginEra(true)
	case o.Held:
		v.darken()
	default:
		v.beginEra(false)
	}
}

// beginEra ends the era, and with it what the program ordered and any hold. The next begins with a question for its last order,
// of which only a hold is carried out.
func (v *VM) beginEra(untold bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.endEra()
	v.era, v.endEra = context.WithCancel(v.base)
	v.holds, v.untold = false, untold
}

// tellLate is darken for a program that answers now, in the era, that it holds the computer, where it did not answer as it was to
// be told. It says whether that was so.
func (v *VM) tellLate(era context.Context) bool {
	if !v.ordered() {
		return false
	}
	defer func() { <-v.ord }()
	v.mu.Lock()
	late := v.untold && era.Err() == nil
	v.mu.Unlock()
	if late {
		v.darken()
	}
	return late
}
