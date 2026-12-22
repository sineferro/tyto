// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"bytes"
	"context"
	"errors"
	"hash"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated/mctp"
)

// maxImage is the largest image the device takes.
const maxImage = 64 << 20

// queued is how many frames of the controller's wait for the device.
const queued = 8

var (
	errElsewhere = errors.New("a message for another endpoint ID")
	errType      = errors.New("a message of a type the device has not")
	errUnasked   = errors.New("a response to no request of the device")
	errQueue     = errors.New("a frame while the queue was full")
)

// State is what the machine holds of the part that the device stands for. Methods is the activation methods of the
// firmware's rule, and Gone a part that is absent or dark, which answers nothing.
type State struct {
	Active, Pending    string
	Applying, FellBack bool
	Gone               bool
	Methods            uint16
}

// Part is the machine's side of the device. Its methods are called from the goroutine of Run, and State from that of Changed.
type Part interface {
	State() State
	// Allowed reports whether the machine takes an update to the version.
	Allowed(version string) bool
	// Flash has the machine write the version into the part, and reports whether it took it. It writes nothing where wanted,
	// asked once no restore can come between, says the update was given up.
	Flash(version string, wanted func() bool) bool
}

// Config is what the device is: its addresses on the bus and what it tells of itself.
type Config struct {
	Address, Controller uint8
	IANA                uint32
	UUID                [16]byte
	Component           uint16
	Log                 func(string)
}

// Endpoint is the device. It is an i2c part, as the target of the controller's writes: those methods answer at once and hand
// each frame on to Run, which does everything else.
type Endpoint struct {
	cfg  Config
	part Part

	queue  chan []byte
	kick   chan struct{}
	silent atomic.Bool // only Changed writes it
	cut    atomic.Bool // the power has gone, and Run has not begun since
	// discards counts the updates the node had given up.
	discards atomic.Uint32

	// The target's, which one connection at a time drives.
	in       []byte
	open     bool
	full     bool
	overlong bool

	dmu      sync.Mutex
	drops    map[error]int
	unlogged []error

	memory // Run's alone
}

// memory is what the device holds only while it has power.
type memory struct {
	re   mctp.Reassembler
	out  [][]byte
	eid  uint8
	tid  uint8
	done []answered

	state, previous uint8
	reason, auxFail uint8
	idleAt          time.Time // FD_T1; zero outside update mode

	agent     uint8 // the agent's EID
	transfer  uint32
	version   string
	applied   bool // the component has been applied in this update
	activated bool
	waiting   bool // for the machine's apply

	offset, size uint32
	digest       hash.Hash
	bad          int
	delayUntil   time.Time

	discarded uint32 // of discards, those done

	asked    *asking
	instance uint8
	tag      uint8
}

// New is a device in the state IDLE with no endpoint ID.
func New(cfg Config) *Endpoint {
	return &Endpoint{cfg: cfg, queue: make(chan []byte, queued), kick: make(chan struct{}, 1), drops: map[error]int{}}
}

// Bind gives the device its part; it must be called before Run and before the machine changes are told.
func (e *Endpoint) Bind(p Part) { e.part = p }

func (e *Endpoint) look() State {
	if e.part == nil {
		return State{}
	}
	return e.part.State()
}

// Changed tells the device that the machine may hold something new of its part. It never waits.
func (e *Endpoint) Changed() {
	e.silent.Store(e.look().Gone)
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// PowerLost tells the device that its power has gone: it takes nothing until Run begins again, which it does as New left the
// device. It never waits.
func (e *Endpoint) PowerLost() { e.cut.Store(true) }

// Discard gives up an update under way, as a restore of the machine's state has to: what it would yet write belongs to the
// state left behind. It never waits.
func (e *Endpoint) Discard() {
	e.discards.Add(1)
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// discard does what Discard asked for, before anything else is taken.
func (e *Endpoint) discard() {
	n := e.discards.Load()
	if n == e.discarded {
		return
	}
	e.discarded = n
	if e.state != idle {
		e.leave(idle)
		e.applied, e.reason, e.done = false, 0, nil
	}
}

// powerUp forgets what the power's loss took. It is called where no other Run and no connection of one is left.
func (e *Endpoint) powerUp() {
	if !e.cut.Load() {
		return
	}
	for len(e.queue) > 0 {
		<-e.queue
	}
	e.memory = memory{}
	e.cut.Store(false)
}

// Start begins a transfer of the controller's. A read is refused.
func (e *Endpoint) Start(read bool) bool {
	e.in, e.overlong = e.in[:0], false
	e.open = !read && !e.silent.Load() && !e.cut.Load()
	e.full = len(e.queue) == cap(e.queue)
	return e.open
}

// Write takes a byte of the frame, up to the longest a frame has.
func (e *Endpoint) Write(b byte) bool {
	switch {
	case !e.open:
		return false
	case e.full:
		e.drop(errQueue)
	case len(e.in) == mctp.MaxFrame:
		e.drop(mctp.ErrFrameSize)
		e.overlong = true
	default:
		e.in = append(e.in, b)
		return true
	}
	e.open = false
	return false
}

// Read gives what an undriven bus does: the device is never read.
func (e *Endpoint) Read() byte { return 0xff }

// Stop hands the frame on.
func (e *Endpoint) Stop() {
	if e.open && len(e.in) > 0 {
		select {
		case e.queue <- bytes.Clone(e.in):
		default:
			e.drop(errQueue)
		}
	}
	e.open = false
}

func (e *Endpoint) drop(class error) {
	e.dmu.Lock()
	defer e.dmu.Unlock()
	if e.drops[class] == 0 {
		e.unlogged = append(e.unlogged, class)
	}
	e.drops[class]++
}

// dropEach counts every error that err joins.
func (e *Endpoint) dropEach(err error) {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, x := range j.Unwrap() {
			e.dropEach(x)
		}
	} else if err != nil {
		e.drop(err)
	}
}

func (e *Endpoint) dropped(class error) int {
	e.dmu.Lock()
	defer e.dmu.Unlock()
	return e.drops[class]
}

// flush logs each class of drop that has not been logged.
func (e *Endpoint) flush() {
	e.dmu.Lock()
	classes := e.unlogged
	e.unlogged = nil
	e.dmu.Unlock()
	for _, c := range classes {
		e.cfg.Log("the firmware device on the I2C bus dropped input, said once for each cause: " + c.Error())
	}
}

// Run works through the frames the target takes and the device's own timers, and writes what it has to say with send, until
// ctx ends.
func (e *Endpoint) Run(ctx context.Context, clk clock.Clock, send func(context.Context, []byte) error) {
	e.powerUp()
	for ctx.Err() == nil {
		for _, f := range e.take() {
			if e.silent.Load() {
				break
			}
			if err := send(ctx, f); err != nil && ctx.Err() == nil {
				e.drop(err)
			}
		}
		e.flush()
		var t clock.Timer
		var due <-chan time.Time
		if at := e.next(); !at.IsZero() {
			t = clk.NewTimer(at.Sub(clk.Now()))
			due = t.C()
		}
		select {
		case <-ctx.Done():
		case f := <-e.queue:
			e.receive(f, clk.Now())
		case <-e.kick:
			e.changed(clk.Now())
		case <-due:
			e.expire(clk.Now())
		}
		if t != nil {
			t.Stop()
		}
	}
}

// take gives the frames to be written, each as it follows the destination's address.
func (e *Endpoint) take() [][]byte {
	out := e.out
	e.out = nil
	return out
}

// next is when the device next has something to do of its own; zero for never.
func (e *Endpoint) next() time.Time {
	var at time.Time
	sooner := func(t time.Time) {
		if !t.IsZero() && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	sooner(e.idleAt)
	sooner(e.delayUntil)
	if e.asked != nil {
		sooner(e.asked.due)
	}
	return at
}

// receive takes one frame of the controller's.
func (e *Endpoint) receive(b []byte, now time.Time) {
	e.discard()
	f, err := mctp.DecodeFrame(e.cfg.Address, b)
	if err != nil {
		e.drop(err)
		return
	}
	m, done, err := e.re.Add(f, now)
	e.dropEach(err)
	if !done {
		return
	}
	switch {
	case m.DestEID != 0 && m.DestEID != e.eid:
		e.drop(errElsewhere)
	case m.Type == mctp.TypeControl:
		e.control(m)
	case m.Type == mctp.TypePLDM:
		e.message(m, now)
	default:
		e.drop(errType)
	}
}

// post writes a message to the controller.
func (e *Endpoint) post(m mctp.Message) {
	m.SrcEID = e.eid
	packets, err := m.Packets()
	if err != nil {
		e.drop(err)
		return
	}
	for _, p := range packets {
		b, err := mctp.Frame{Dest: e.cfg.Controller, Src: e.cfg.Address, Packet: p}.Append(nil)
		if err != nil {
			e.drop(err)
			return
		}
		e.out = append(e.out, slices.Clip(b))
	}
}

func (e *Endpoint) respond(to mctp.Message, body []byte) {
	e.post(mctp.Message{DestEID: to.SrcEID, Tag: to.Tag, Type: to.Type, Body: body})
}
