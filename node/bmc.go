// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"sync"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// bmc is how the node drives the controller that answers as its BMC. The exported methods of an emulated one are its board's.
type bmc interface {
	// Begin is the node serving: a controller that runs on its own starts where the machine has AC. It requires opmu held.
	Begin()
	// Around carries out act, a machine act that may take, give back or cycle AC (cuts says it takes it, cycles that it is
	// a cycle of it), the controller down across it where its power goes and back as the act leaves AC.
	Around(cuts, cycles bool, act func() machine.Result) machine.Result
	// reset is the operator's reset of the controller; factory clears its state too.
	reset(factory bool) error
	Close()
	// serve takes what comes on gates, the Redfish one first, until ctx ends or a socket is lost, for the life l, whose
	// Redfish service is bounded by lim.
	serve(ctx context.Context, l *life, gates []*gate, lim https.Limits) error
	// surfaces give what the Redfish socket suits and what the IPMI one does, each as it is now.
	surfaces() (redfish, ipmi func() *surf.Surface)
	// Pressed shows the controller the operator's act a, which the machine carries out: a press on its button lines. It
	// requires opmu held.
	Pressed(a machine.Act)
	// Rehome tells the controller that the node's machine was replaced.
	Rehome()
	// USBSockets are the sockets of the USB ports the controller exports to the host.
	USBSockets() []string
	// HostIPMI is the controller's IPMI interface to the host's VM, nil for none.
	HostIPMI() *vm.IPMI
	// HoldsPower says whether the controller holds its power line.
	HoldsPower() bool
	// refuse has b refuse by name the operator's calls that the controller cannot take.
	refuse(b *operator.Backend)
}

// simBMC is the simulated controller of the node's life as the BMC.
type simBMC struct{ n *Node }

func (*simBMC) Begin() {}

func (s *simBMC) Around(cuts, cycles bool, act func() machine.Result) machine.Result {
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
	release, by := n.lifeNow().hold(bmc), ""
	// Deferred, as a panic in act must not leave the turn of the controllers taken: the next act would wait for it for ever.
	defer func() { release(by) }()
	r := act()
	// A cycle of a machine that had AC returns it in the same instant, so AC reads the same after but the controllers
	// lost their power.
	cycledOn := cycles && r.Outcome == machine.Applied && !off
	if n.acOff() != off || cycledOn {
		by = controller.ByAC
	}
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

func (s *simBMC) serve(ctx context.Context, l *life, gates []*gate, lim https.Limits) (err error) {
	n := s.n
	var surface https.Surface // nil, and no nil *surf.Surface, for none
	if l.surface != nil {
		surface = l.surface
	}
	ctx, cancel := context.WithCancel(ctx)
	var (
		wg      sync.WaitGroup
		ipmiErr error
	)
	defer func() {
		cancel()
		wg.Wait()
		err = errors.Join(err, ipmiErr)
	}()
	if l.ipmi != nil {
		wg.Go(func() {
			if ipmiErr = n.answerIPMI(ctx, gates[1], l); ipmiErr != nil {
				cancel()
			}
		})
	}
	return https.Serve(ctx, gates[0].door(n.index), n.cert, hooked{l.ctl, n.index, l.door, n.current, l.surface, l.loads, n.clk},
		n.faults, surface, lim, func() { n.crash(l, "redfish") })
}

func (s *simBMC) surfaces() (redfish, ipmi func() *surf.Surface) {
	return s.n.surfaceNow, s.n.ipmiSurfaceNow
}

func (*simBMC) Close()                   {}
func (*simBMC) Pressed(machine.Act)      {}
func (*simBMC) Rehome()                  {}
func (*simBMC) USBSockets() []string     { return nil }
func (*simBMC) HostIPMI() *vm.IPMI       { return nil }
func (*simBMC) HoldsPower() bool         { return false }
func (*simBMC) refuse(*operator.Backend) {}

// around carries out act with each emulated controller of the node, and the BMC, down across it where its power goes.
func (n *Node) around(cuts, cycles bool, act func() machine.Result) machine.Result {
	if n.behind == nil {
		return n.bmc.Around(cuts, cycles, act)
	}
	return n.behind.Around(cuts, cycles, func() machine.Result { return n.bmc.Around(cuts, cycles, act) })
}
