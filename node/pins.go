// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"

	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/operator"
)

var errPinTarget = operator.Invalid("no-pin-target", errors.New("node: a pin names no resource that controller answers"))

// pin and unpin wait for the operator's other acts: a level drops the pins of the level it leaves, and no others.
func (n *Node) pin(p pins.Pin) error {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	k, owner, body, ok := n.treeNow().Pinnable(p.Path)
	if !ok || owner != p.Controller {
		return errPinTarget
	}
	p.Path = k
	return fullIsConflict(n.pins.Set(body, p))
}

func (n *Node) unpin(t pins.Target) error {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	t.Path = n.treeNow().Kept(t.Path)
	return notHeld(n.pins.Clear(t))
}

// fullIsConflict is err, as the operator answers it: a pin table with no room is a conflict with its state.
func fullIsConflict(err error) error {
	if errors.Is(err, pins.ErrFull) {
		return operator.Conflict("pins-full", err)
	}
	return err
}
