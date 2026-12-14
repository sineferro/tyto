// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import (
	"net"

	"github.com/sineferro/tyto/controller"
)

var nodeStart slot[func() error]

// OnNodeStart calls f as a node starts, before its model is built; the start is refused with the error it returns. nil
// undoes it.
func OnNodeStart(f func() error) { nodeStart.set(f) }

// NodeStart is what a node calls as it starts.
func NodeStart() error {
	if f := nodeStart.get(); f != nil {
		return f()
	}
	return nil
}

var nodeClasses slot[map[controller.Place]controller.WriteRule]

// OnNodeWriteClasses sets where the BMC of a modelled node lands a write to each property its family classifies. nil
// undoes it.
func OnNodeWriteClasses(c map[controller.Place]controller.WriteRule) { nodeClasses.set(c) }

// NodeWriteClasses is what a node reads when it builds its model.
func NodeWriteClasses() map[controller.Place]controller.WriteRule { return nodeClasses.get() }

var nodeAccepted slot[func(local net.Addr)]

// OnNodeAccepted calls f each time a node's Redfish listener at local accepts a connection, before the node takes it:
// while the surface is stuck it waits there, held. nil undoes it.
func OnNodeAccepted(f func(local net.Addr)) { nodeAccepted.set(f) }

// NodeAccepted is what a node calls as its Redfish listener accepts a connection.
func NodeAccepted(local net.Addr) {
	if f := nodeAccepted.get(); f != nil {
		f(local)
	}
}
