// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

import "github.com/sineferro/tyto/controller"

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
