// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/tyto/controller"
)

// The most one expand may inline: bodies looked up, and bytes answered. Past either it is refused, as is any answer
// to a query past expandBytes. Answers to queries are built expandSlots at a time, each held until it is written; a
// query waits at most expandWait for its turn, on wall time as the socket guard runs.
const (
	expandBodies = 4096
	expandBytes  = 8 << 20
	expandSlots  = 4
	expandWait   = 10 * time.Second
)

// expands are the bounds that the controllers of one life hold every expand to.
func (n *Node) expands() controller.Reads {
	return controller.Reads{Bounds: redfish.ExpandLimits{Bodies: expandBodies, Bytes: expandBytes},
		Bounded: func() { n.refusedExpands.Add(1) }, Expanding: controller.NewTokens(expandSlots, clock.Real(), expandWait)}
}
