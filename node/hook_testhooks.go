// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/view/ipmi"
)

// hook is what a test has set for one of the node's hooks to call or give, the zero T for none.
type hook[T any] struct{ p atomic.Pointer[T] }

func (h *hook[T]) set(v T) { h.p.Store(&v) }

func (h *hook[T]) get() (v T) {
	if p := h.p.Load(); p != nil {
		v = *p
	}
	return v
}

// OnStart calls f as a node starts, before its model is built; the start is refused with the error it returns. nil
// undoes it.
func OnStart(f func() error) { starting.set(f) }

var starting hook[func() error]

func started() error {
	if f := starting.get(); f != nil {
		return f()
	}
	return nil
}

// OnAccepted calls f each time a node's Redfish listener at local accepts a connection, before the node takes it: while
// the surface is stuck it waits there, held. nil undoes it.
func OnAccepted(f func(local net.Addr)) { accepting.set(f) }

var accepting hook[func(net.Addr)]

func acceptedAt(local net.Addr) {
	if f := accepting.get(); f != nil {
		f(local)
	}
}

// OnWriteClasses sets where the BMC of a modelled node lands a write to each property its family classifies. nil
// undoes it.
func OnWriteClasses(c map[controller.Place]controller.WriteRule) { classed.set(c) }

var classed hook[map[controller.Place]controller.WriteRule]

func writeClasses() map[controller.Place]controller.WriteRule { return classed.get() }

// crashing is what crashPoint calls: a test's hook on node index entering unit, which may block or panic there. A test
// sets it with onCrashPoint, and nil undoes it.
var crashing hook[func(int, string)]

func crashPoint(index int, unit string) {
	if f := crashing.get(); f != nil {
		f(index, unit)
	}
}

func onCrashPoint(f func(int, string)) { crashing.set(f) }

// snapshotFailing is whether snapshotFault fails a snapshot; a test sets it with failSnapshots.
var snapshotFailing atomic.Bool

var errSnapshotFault = errors.New("node: a snapshot failed on the test's hook")

func snapshotFault() error {
	if snapshotFailing.Load() {
		return errSnapshotFault
	}
	return nil
}

func failSnapshots(on bool) { snapshotFailing.Store(on) }

// keptRefused is whether keptFault refuses a restart's kept state; a test sets it with refuseKept.
var keptRefused atomic.Bool

var errKeptFault = errors.New("node: a restart's kept state was refused on the test's hook")

func keptFault() error {
	if keptRefused.Load() {
		return errKeptFault
	}
	return nil
}

func refuseKept(on bool) { keptRefused.Store(on) }

// handling are the commands ipmiHandlers adds to the IPMI of each node made, which a test sets with handleIPMI.
var handling hook[map[ipmi.Command]ipmi.Handler]

func ipmiHandlers() map[ipmi.Command]ipmi.Handler { return handling.get() }

func handleIPMI(hs map[ipmi.Command]ipmi.Handler) { handling.set(hs) }

// ipmiCounts are the numbers of the engine of the IPMI that n serves now.
func ipmiCounts(n *Node) ipmi.Counts { return n.lifeNow().ipmi.engine.Counts() }

// livesOn is the clock a node's lives are timed and paused on, which a test sets with timeLivesOn; the wall clock where
// none is set.
var livesOn hook[clock.Clock]

func livesClock() clock.Clock {
	if c := livesOn.get(); c != nil {
		return c
	}
	return clock.Real()
}

func timeLivesOn(c clock.Clock) { livesOn.set(c) }

// opening is what openVM calls instead of package vm's Open, which a test sets with openVMWith.
var opening hook[func(vm.Settings, vm.Config) (vm.Host, error)]

func openVM(s vm.Settings, c vm.Config) (vm.Host, error) {
	if f := opening.get(); f != nil {
		return f(s, c)
	}
	v, err := vm.Open(s, c)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func openVMWith(f func(vm.Settings, vm.Config) (vm.Host, error)) { opening.set(f) }

// tapping is the tap of each node's VM, which a test sets with TapHosts.
var tapping hook[func(index int) *vm.Tap]

func hostConfig(c vm.Config, index int) vm.Config {
	if f := tapping.get(); f != nil {
		c.Tap = f(index)
	}
	return c
}

// fed is the seq of the machine that partsFed last saw the parts set to, and a channel closed at the next.
var fed struct {
	sync.Mutex
	seq  uint64
	next chan struct{}
}

func partsFed(seq uint64) {
	fed.Lock()
	defer fed.Unlock()
	fed.seq = seq
	if fed.next != nil {
		close(fed.next)
	}
	fed.next = make(chan struct{})
}

// partsFedNow is the seq the parts were last set to, and a channel closed when they are set again.
func partsFedNow() (uint64, <-chan struct{}) {
	fed.Lock()
	defer fed.Unlock()
	if fed.next == nil {
		fed.next = make(chan struct{})
	}
	return fed.seq, fed.next
}

// takingLines is what lineTaken calls: a test's hook on the node having taken a word of a line, and the act it ordered. A test
// sets it with onLineTaken, and nil undoes it.
var takingLines hook[func(emulated.Word, machine.Act)]

func lineTaken(w emulated.Word, a machine.Act) {
	if f := takingLines.get(); f != nil {
		f(w, a)
	}
}

func onLineTaken(f func(emulated.Word, machine.Act)) { takingLines.set(f) }

// readingPower is what powerRead calls. A test sets it with onPowerRead, and nil undoes it.
var readingPower hook[func()]

func powerRead() {
	if f := readingPower.get(); f != nil {
		f()
	}
}

func onPowerRead(f func()) { readingPower.set(f) }

// askingLinks is what linkAsked calls. A test sets it, and nil undoes it.
var askingLinks hook[func(string)]

func linkAsked(path string) {
	if f := askingLinks.get(); f != nil {
		f(path)
	}
}

// splicingLinks is what linkSpliced calls. A test sets it, and nil undoes it.
var splicingLinks hook[func(int)]

func linkSpliced(port int) {
	if f := splicingLinks.get(); f != nil {
		f(port)
	}
}

// takenRestarts is what restartTaken calls. A test sets it with onRestartTaken, and nil undoes it.
var takenRestarts hook[func()]

func restartTaken() {
	if f := takenRestarts.get(); f != nil {
		f()
	}
}

func onRestartTaken(f func()) { takenRestarts.set(f) }
