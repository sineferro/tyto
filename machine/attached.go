// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// Media attaches an image to a virtual media slot of a computer; an empty Image detaches it.
type Media struct{ Computer, Slot, Image string }

func (a Media) form(m *Core, _ Source) (scope, bool) {
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && a.Slot != "" &&
		savable(statekey.Attached(a.Computer, a.Slot).String()) && savable(a.Image)
}

// do attaches an image to a virtual media slot of a computer, or with none detaches it, unless the computer
// would then hold more attachments than it can.
func (a Media) do(m *Core, tx *txn, _ Source) Result {
	key := statekey.Attached(a.Computer, a.Slot)
	if _, held := tx.get(key); a.Image != "" && !held && len(tx.keys(statekey.MediaKey, a.Computer)) >= maxMedia {
		return invalid
	}
	tx.putOrDrop(key, a.Image)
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
	return scope{}, m.isComputer(a.Computer) && a.Port != "" && savable(statekey.Unplugged(a.Computer, a.Port).String())
}

// do takes the cable of a computer's port out, or puts it back, unless the computer would then have more out than it can.
func (a Cable) do(m *Core, tx *txn, _ Source) Result {
	return m.hinder(tx, statekey.Unplugged(a.Computer, a.Port), a.Out, maxCables)
}

// PortLink sets the link of a computer's network port as the port's other end has it: down where that has no power, or is
// down itself, and up again. It is no cable: neither undoes the other, and it holds as long as one does. The operator makes
// it, and names the port as for a Cable.
type PortLink struct {
	Computer, Port string
	Down           bool
}

func (a PortLink) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.isComputer(a.Computer) && a.Port != "" && savable(statekey.LinkDown(a.Computer, a.Port).String())
}

// do sets the link of a computer's port, unless the computer would then have more down than it can.
func (a PortLink) do(m *Core, tx *txn, _ Source) Result {
	return m.hinder(tx, statekey.LinkDown(a.Computer, a.Port), a.Down, maxLinksDown)
}

// hinder holds or drops key, which keeps the port it names from being up, unless the computer would then hold more than most
// of its class.
func (m *Core) hinder(tx *txn, key statekey.Key, held bool, most int) Result {
	computer := key.Owner()
	if _, was := tx.get(key); held && !was && len(tx.keys(key.Class(), computer)) >= most {
		return invalid
	}
	if held {
		tx.put(key, "")
	} else {
		tx.drop(key)
	}
	m.told(tx, computer, backend.Cable)
	return Result{}
}

// PortUp says whether the link of a computer's network port is up, as far as the machine knows: its cable is in, and its other
// end does not keep it down. Whatever shows a port asks it, and a computer's backend is told of the same ports.
func PortUp(in Instant, computer, port string) bool {
	_, out := in.Value(statekey.Unplugged(computer, port))
	_, down := in.Value(statekey.LinkDown(computer, port))
	return !out && !down
}
