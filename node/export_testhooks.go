// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"slices"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	surf "github.com/sineferro/tyto/view/life"
)

// OnCrashPoint sets a test's hook on node index entering unit, which may block or panic there; nil undoes it.
func OnCrashPoint(f func(index int, unit string)) { onCrashPoint(f) }

// FailSnapshots has every snapshot the nodes take fail while on is set.
func FailSnapshots(on bool) { failSnapshots(on) }

// Machine is the machine a modelled node runs now, nil for a replay.
func (n *Node) Machine() *machine.Core {
	if mo := n.modelNow(); mo != nil {
		return mo.m
	}
	return nil
}

// Sim is the controller the node serves now.
func (n *Node) Sim() *controller.Sim { return n.current() }

// Surface is the life of the Redfish service the node serves now, nil where its level states none.
func (n *Node) Surface() *surf.Surface { return n.surfaceNow() }

// Bundle is the bundle of the platform tree the node is at.
func (n *Node) Bundle() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.res.Bundle()
}

// Lives is how many lives the node has had after its first.
func (n *Node) Lives() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.life.number
}

// Rows are the rows of the binding the node serves now, none for a replay.
func (n *Node) Rows() []generate.Row {
	if mo := n.modelNow(); mo != nil {
		return slices.Clone(mo.b.Rows)
	}
	return nil
}

// TapHosts has the VM of node i of every node opened afterwards record by the tap f gives it, nil for none; a nil f
// undoes it.
func TapHosts(f func(index int) *vm.Tap) {
	if f == nil {
		tapping.Store(nil)
		return
	}
	tapping.Store(&f)
}

// Host is the virtual machine that runs the node's host, nil where none does.
func (n *Node) Host() *vm.VM {
	v, _ := n.vm.(*vm.VM)
	return v
}
