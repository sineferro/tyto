// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"github.com/sineferro/tyto/machine/backend"
)

// Media attaches an image to a virtual media slot of a computer; an empty Image detaches it.
type Media struct{ Computer, Slot, Image string }

func (a Media) form(m *Core, _ Source) (scope, bool) {
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && a.Slot != "" &&
		savable(Attached(a.Computer, a.Slot).String()) && savable(a.Image)
}

// do attaches an image to a virtual media slot of a computer, or with none detaches it, unless the computer
// would then hold more attachments than it can.
func (a Media) do(m *Core, tx *txn, _ Source) Result {
	key := Attached(a.Computer, a.Slot)
	if _, held := tx.get(key); a.Image != "" && !held && len(tx.keys(MediaKey, a.Computer)) >= maxMedia {
		return invalid
	}
	if a.Image == "" {
		tx.drop(key)
	} else {
		tx.put(key, a.Image)
	}
	m.told(tx, a.Computer, backend.Media)
	return Result{}
}

// Cable pulls the network cable out of a computer's port, or with Out unset puts it back. It is physical: only the operator
// makes it, and it holds through the computer's power, resets and AC. Which ports a computer has the machine does not
// know; whoever carries the act names them.
type Cable struct {
	Computer, Port string
	Out            bool
}

func (a Cable) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.isComputer(a.Computer) && a.Port != "" && savable(Unplugged(a.Computer, a.Port).String())
}

// do takes the cable of a computer's port out, or puts it back, unless the computer would then have more out than it can.
func (a Cable) do(m *Core, tx *txn, _ Source) Result {
	key := Unplugged(a.Computer, a.Port)
	if _, out := tx.get(key); a.Out && !out && len(tx.keys(CableKey, a.Computer)) >= maxCables {
		return invalid
	}
	if a.Out {
		tx.put(key, "")
	} else {
		tx.drop(key)
	}
	m.told(tx, a.Computer, backend.Cable)
	return Result{}
}
