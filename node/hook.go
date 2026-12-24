// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"net"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/view/ipmi"
)

// crashPoint is the test's hook on node index entering unit, or reaching "listed" once a panic is listed, which may
// block or panic there.
func crashPoint(int, string) {}

// acceptedAt is the test's hook on a Redfish listener at local accepting a connection, before the node takes it: it waits
// there while the surface is stuck.
func acceptedAt(net.Addr) {}

// started is the test's hook on a node's start, which may refuse it.
func started() error { return nil }

// writeClasses are where the BMC lands a write to each property the family's data classifies, which only a test sets:
// none, so that every write to a property is refused as one with a machine effect.
func writeClasses() map[controller.Place]controller.WriteRule { return nil }

// keptFault is the test's hook on a restart giving a controller the state it kept, which may refuse it.
func keptFault() error { return nil }

// snapshotFault is the test's hook on a snapshot being taken, which may fail it.
func snapshotFault() error { return nil }

// ipmiHandlers are the commands a test adds to the IPMI the nodes serve: none.
func ipmiHandlers() map[ipmi.Command]ipmi.Handler { return nil }

// livesClock is what a node's lives are timed and paused on: the wall clock.
func livesClock() clock.Clock { return clock.Real() }

// openVM opens the virtual machine of a node's host: package vm's.
func openVM(s vm.Settings, c vm.Config) (vm.Host, error) {
	v, err := vm.Open(s, c)
	if err != nil {
		return nil, err
	}
	return v, nil
}

// hostConfig is the configuration of node index's VM: the node's own, which only a test adds to.
func hostConfig(c vm.Config, _ int) vm.Config { return c }

// partsFed is the test's hook on the emulated controller's parts having been set to the machine as it was at seq.
func partsFed(uint64) {}

// lineTaken is the test's hook on the node having taken the emulated controller's word of a line, and the act it ordered of
// the machine for it, nil for none.
func lineTaken(emulated.Word, machine.Act) {}

// powerRead is the test's hook on the node having read the computer's power for an order of a line, before it orders.
func powerRead() {}

// linkAsked is the test's hook on a simulated controller having been asked for path over a link.
func linkAsked(string) {}

// linkSpliced is the test's hook on a link's stream having reached port of the emulated controller at its other end.
func linkSpliced(int) {}

// restartTaken is the test's hook on the machine having been told of a reset the emulated firmware made of its own.
func restartTaken() {}
