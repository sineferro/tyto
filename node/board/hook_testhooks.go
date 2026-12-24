// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package board

import (
	"sync"
	"sync/atomic"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// hook is what a test has set for one of the package's hooks to call or give, the zero T for none.
type hook[T any] struct{ p atomic.Pointer[T] }

func (h *hook[T]) set(v T) { h.p.Store(&v) }

func (h *hook[T]) get() (v T) {
	if p := h.p.Load(); p != nil {
		v = *p
	}
	return v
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

// PartsFedNow is the seq the parts were last set to, and a channel closed when they are set again.
func PartsFedNow() (uint64, <-chan struct{}) {
	fed.Lock()
	defer fed.Unlock()
	if fed.next == nil {
		fed.next = make(chan struct{})
	}
	return fed.seq, fed.next
}

// takingLines is what lineTaken calls: a test's hook on the node having taken a word of a line, and the act it ordered. A test
// sets it with OnLineTaken, and nil undoes it.
var takingLines hook[func(emulated.Word, machine.Act)]

func lineTaken(w emulated.Word, a machine.Act) {
	if f := takingLines.get(); f != nil {
		f(w, a)
	}
}

// OnLineTaken has f called with each word of a line taken, and the act it ordered.
func OnLineTaken(f func(emulated.Word, machine.Act)) { takingLines.set(f) }

// readingPower is what powerRead calls. A test sets it with OnPowerRead, and nil undoes it.
var readingPower hook[func()]

func powerRead() {
	if f := readingPower.get(); f != nil {
		f()
	}
}

// OnPowerRead has f called after each read of the computer's power for an order.
func OnPowerRead(f func()) { readingPower.set(f) }

// splicing is what spliced calls. A test sets it with OnSpliced, and nil undoes it.
var splicing hook[func(int)]

func spliced(port int) {
	if f := splicing.get(); f != nil {
		f(port)
	}
}

// OnSpliced has f called with the port that each stream of another controller reached.
func OnSpliced(f func(port int)) { splicing.set(f) }

// takenRestarts is what restartTaken calls. A test sets it with OnRestartTaken, and nil undoes it.
var takenRestarts hook[func()]

func restartTaken() {
	if f := takenRestarts.get(); f != nil {
		f()
	}
}

// OnRestartTaken has f called once the machine was told of each reset of the firmware's own.
func OnRestartTaken(f func()) { takenRestarts.set(f) }

// relaying is what relayAt calls. A test sets it with OnRelay, and nil undoes it.
var relaying hook[func(string)]

func relayAt(unit string) {
	if f := relaying.get(); f != nil {
		f(unit)
	}
}

// OnRelay has f called as a fault holds a connection (relay-held), as it lets go of it (relay-released), and as it sends a
// datagram that it held back (relay-sent).
func OnRelay(f func(unit string)) { relaying.set(f) }
