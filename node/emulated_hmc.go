// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"

	"github.com/sineferro/roost/platform/answerer"
)

// hmcID is the id of the controller behind the BMC that a node can emulate.
const hmcID answerer.ID = "hmc"

// ErrNoController is a node told to emulate a controller that its platform's topology does not list.
var ErrNoController = errors.New("node: the platform's topology lists no such controller")

// EmulationError is a controller that cannot be emulated, by its id, and why.
type EmulationError struct {
	Controller string
	Err        error
}

func (e *EmulationError) Error() string { return e.Err.Error() + ": " + e.Controller }

// Unwrap is why.
func (e *EmulationError) Unwrap() error { return e.Err }

func (n *Node) closeHMC() {
	if n.behind != nil {
		n.behind.close()
	}
}

// emulatedOf is the emulated controller of id, nil for one that is simulated.
func (n *Node) emulatedOf(id answerer.ID) *emulatedBMC {
	if n.behind != nil && id == n.behind.id {
		return n.behind
	}
	if e, ok := n.bmc.(*emulatedBMC); ok && id == e.id {
		return e
	}
	return nil
}
