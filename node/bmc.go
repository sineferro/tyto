// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"net"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// bmc is how the node drives the controller that answers as its BMC.
type bmc interface {
	// begin is the node serving: a controller that runs on its own starts where the machine has AC. It requires opmu held.
	begin()
	// around carries out act, a machine act that may take, give back or cycle AC (cuts says it takes it, cycles that it is
	// a cycle of it), the controller down across it where its power goes and back as the act leaves AC.
	around(cuts, cycles bool, act func() machine.Result) machine.Result
	// reset is the operator's reset of the controller; factory clears its state too.
	reset(factory bool) error
	addr() net.Addr // where its Redfish service listens
	close()
}

// simBMC is the simulated controller of the node's life as the BMC.
type simBMC struct{ n *Node }

func (*simBMC) begin() {}

func (s *simBMC) around(cuts, cycles bool, act func() machine.Result) machine.Result {
	n := s.n
	return n.acHeld(true, cycles, func() machine.Result {
		crashPoint(n.index, "hold")
		if cuts {
			n.current().LosePower()
		}
		r := act()
		crashPoint(n.index, "act")
		return r
	})
}

// acHeld carries out act with the simulated controllers of the life held across it, the BMC's among them where bmc is
// set, and reboots them by AC where AC went or came back, or an applied cycle took and returned it.
func (n *Node) acHeld(bmc, cycles bool, act func() machine.Result) machine.Result {
	off := n.acOff()
	release := n.holdControllers(bmc)
	r := act()
	// A cycle of a machine that had AC returns it in the same instant, so AC reads the same after but the controllers
	// lost their power.
	cycledOn := cycles && r.Outcome == machine.Applied && !off
	by := ""
	if n.acOff() != off || cycledOn {
		by = controller.ByAC
	}
	release(by)
	return r
}

func (s *simBMC) reset(factory bool) error {
	sim := s.n.current()
	if factory {
		sim.FactoryDefault()
	} else {
		sim.Reset()
	}
	return nil
}

func (s *simBMC) addr() net.Addr { return s.n.redfish.Addr() }
func (*simBMC) close()           {}
