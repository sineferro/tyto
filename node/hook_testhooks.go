// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/view/ipmi"
)

// OnStart calls f as a node starts, before its model is built; the start is refused with the error it returns. nil
// undoes it.
func OnStart(f func() error) { starting.Store(&f) }

var starting atomic.Pointer[func() error]

func started() error {
	if f := starting.Load(); f != nil && *f != nil {
		return (*f)()
	}
	return nil
}

// OnAccepted calls f each time a node's Redfish listener at local accepts a connection, before the node takes it: while
// the surface is stuck it waits there, held. nil undoes it.
func OnAccepted(f func(local net.Addr)) { accepting.Store(&f) }

var accepting atomic.Pointer[func(net.Addr)]

func acceptedAt(local net.Addr) {
	if f := accepting.Load(); f != nil && *f != nil {
		(*f)(local)
	}
}

// OnWriteClasses sets where the BMC of a modelled node lands a write to each property its family classifies. nil
// undoes it.
func OnWriteClasses(c map[controller.Place]controller.WriteRule) { classed.Store(&c) }

var classed atomic.Pointer[map[controller.Place]controller.WriteRule]

func writeClasses() map[controller.Place]controller.WriteRule {
	if c := classed.Load(); c != nil {
		return *c
	}
	return nil
}

// crashing is what crashPoint calls: a test's hook on node index entering unit, which may block or panic there. A test
// sets it with onCrashPoint, and nil undoes it.
var crashing atomic.Pointer[func(int, string)]

func crashPoint(index int, unit string) {
	if f := crashing.Load(); f != nil {
		(*f)(index, unit)
	}
}

func onCrashPoint(f func(int, string)) {
	if f == nil {
		crashing.Store(nil)
		return
	}
	crashing.Store(&f)
}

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
var handling atomic.Pointer[map[ipmi.Command]ipmi.Handler]

func ipmiHandlers() map[ipmi.Command]ipmi.Handler {
	if hs := handling.Load(); hs != nil {
		return *hs
	}
	return nil
}

func handleIPMI(hs map[ipmi.Command]ipmi.Handler) {
	if hs == nil {
		handling.Store(nil)
		return
	}
	handling.Store(&hs)
}

// ipmiCounts are the numbers of the engine of the IPMI that n serves now.
func ipmiCounts(n *Node) ipmi.Counts {
	n.mu.Lock()
	v := n.life.ipmi
	n.mu.Unlock()
	return v.engine.Counts()
}

// livesOn is the clock a node's lives are timed and paused on, which a test sets with timeLivesOn; the wall clock where
// none is set.
var livesOn atomic.Pointer[clock.Clock]

func livesClock() clock.Clock {
	if c := livesOn.Load(); c != nil {
		return *c
	}
	return clock.Real()
}

func timeLivesOn(c clock.Clock) {
	if c == nil {
		livesOn.Store(nil)
		return
	}
	livesOn.Store(&c)
}

// opening is what openVM calls instead of package vm's Open, which a test sets with openVMWith.
var opening atomic.Pointer[func(vm.Settings, vm.Config) (vm.Host, error)]

func openVM(s vm.Settings, c vm.Config) (vm.Host, error) {
	if f := opening.Load(); f != nil {
		return (*f)(s, c)
	}
	v, err := vm.Open(s, c)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func openVMWith(f func(vm.Settings, vm.Config) (vm.Host, error)) {
	if f == nil {
		opening.Store(nil)
		return
	}
	opening.Store(&f)
}

// tapping is the tap of each node's VM, which a test sets with TapHosts.
var tapping atomic.Pointer[func(index int) *vm.Tap]

func hostConfig(c vm.Config, index int) vm.Config {
	if f := tapping.Load(); f != nil {
		c.Tap = (*f)(index)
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
var takingLines atomic.Pointer[func(emulated.Word, machine.Act)]

func lineTaken(w emulated.Word, a machine.Act) {
	if f := takingLines.Load(); f != nil {
		(*f)(w, a)
	}
}

func onLineTaken(f func(emulated.Word, machine.Act)) {
	if f == nil {
		takingLines.Store(nil)
		return
	}
	takingLines.Store(&f)
}

// readingPower is what powerRead calls. A test sets it with onPowerRead, and nil undoes it.
var readingPower atomic.Pointer[func()]

func powerRead() {
	if f := readingPower.Load(); f != nil {
		(*f)()
	}
}

func onPowerRead(f func()) {
	if f == nil {
		readingPower.Store(nil)
		return
	}
	readingPower.Store(&f)
}

// askingLinks is what linkAsked calls. A test sets it, and nil undoes it.
var askingLinks atomic.Pointer[func(string)]

func linkAsked(path string) {
	if f := askingLinks.Load(); f != nil {
		(*f)(path)
	}
}

// splicingLinks is what linkSpliced calls. A test sets it, and nil undoes it.
var splicingLinks atomic.Pointer[func(int)]

func linkSpliced(port int) {
	if f := splicingLinks.Load(); f != nil {
		(*f)(port)
	}
}

// takenRestarts is what restartTaken calls. A test sets it with onRestartTaken, and nil undoes it.
var takenRestarts atomic.Pointer[func()]

func restartTaken() {
	if f := takenRestarts.Load(); f != nil {
		(*f)()
	}
}

func onRestartTaken(f func()) {
	if f == nil {
		takenRestarts.Store(nil)
		return
	}
	takenRestarts.Store(&f)
}
