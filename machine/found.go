// SPDX-License-Identifier: BSD-3-Clause

package machine

import "github.com/sineferro/roost/platform/statekey"

// Found is what a part's own reader found in its flash, as a controller that holds the chip tells it: the version the
// image there gives, or with Valid unset no image the part would run, and then no version. It lands in the active slot as
// any change of image does; an image that is not valid leaves the slot the version it had, read as failed. Rewritten says
// the flash holds other bytes than when its reader last looked: what it kept of the host's settings is gone, whatever it
// now holds.
type Found struct {
	Component, Firmware, Version string
	Valid, Rewritten             bool
}

func (a Found) form(m *Core, from Source) (scope, bool) {
	return scope{flash: []string{a.Component}}, m.holds(a.Component, a.Firmware) && a.Valid == (a.Version != "") &&
		savable(a.Version) && from.Kind == Controller
}

// do takes what a part's reader found in its flash. An image that is what the slot holds, on a flash not written again,
// changes nothing.
func (a Found) do(m *Core, tx *txn, _ Source) Result {
	k := statekey.Slot(a.Component, a.Firmware, statekey.Active)
	was, ok := tx.get(k)
	if a.Rewritten {
		m.emptySettings(tx, a.Component, a.Firmware)
	}
	switch {
	case a.Valid:
		if !ok || was.Text != a.Version || was.Validity != Valid {
			m.activate(tx, a.Component, a.Firmware, a.Version)
		}
	case !ok || was.Validity != Failed:
		m.emptySettings(tx, a.Component, a.Firmware)
		tx.set(k, cell{v: Value{Text: was.Text, Validity: Failed}})
	}
	return Result{}
}
