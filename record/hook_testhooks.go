// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package record

import (
	"net"
	"sync/atomic"
)

// OnFlush calls f each time record has written and flushed the line of request seq. nil undoes it.
func OnFlush(f func(seq int)) { flushing.Store(&f) }

var flushing atomic.Pointer[func(seq int)]

func flushed(seq int) {
	if f := flushing.Load(); f != nil && *f != nil {
		(*f)(seq)
	}
}

// OnStamp calls f each time record reads the clock for request seq's timing: "sent" once the request is
// upstream whole, "first" once the first byte of its answer is in; and with "answer" as the answer's final head is
// about to reach the client. nil undoes it.
func OnStamp(f func(seq int, stamp string)) { stamping.Store(&f) }

var stamping atomic.Pointer[func(seq int, stamp string)]

func stamped(seq int, stamp string) {
	if f := stamping.Load(); f != nil && *f != nil {
		(*f)(seq, stamp)
	}
}

// OnOverhead calls f once request seq has arrived and before it goes upstream, so time the clock moves in
// f is the proxy's own. nil undoes it.
func OnOverhead(f func(seq int)) { arriving.Store(&f) }

var arriving atomic.Pointer[func(seq int)]

func arrived(seq int) {
	if f := arriving.Load(); f != nil && *f != nil {
		(*f)(seq)
	}
}

// OnWrite calls f each time record's writer takes the line of request seq, before it writes it; f may
// block, as a slow disk does. nil undoes it.
func OnWrite(f func(seq int)) { written.Store(&f) }

var written atomic.Pointer[func(seq int)]

func writing(seq int) {
	if f := written.Load(); f != nil && *f != nil {
		(*f)(seq)
	}
}

// OnListen calls f each time a run is about to bind its listener. nil undoes it.
func OnListen(f func()) { binding.Store(&f) }

var binding atomic.Pointer[func()]

func listening() {
	if f := binding.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// OnRead calls f each time a connection has read a request from its client, before it takes the request
// on; f may block. nil undoes it.
func OnRead(f func()) { reading.Store(&f) }

var reading atomic.Pointer[func()]

func read() {
	if f := reading.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// OnTakeOn calls f in the goroutine that accepts a run's client connections each time it begins reading one;
// f may block. nil undoes it.
func OnTakeOn(f func()) { accepting.Store(&f) }

var accepting atomic.Pointer[func()]

func takingOn() {
	if f := accepting.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// OnRoleRequest calls f each time the role read is about to ask for path, before it looks at its
// connection, with poll, which says whether the connection kept has spoken or ended and gives a channel closed at
// its next change; poll is nil when no connection is kept. f may block. nil undoes it.
func OnRoleRequest(f func(path string, poll func() (bool, <-chan struct{}))) { asking.Store(&f) }

var asking atomic.Pointer[func(path string, poll func() (bool, <-chan struct{}))]

func roleRequest(path string, poll func() (bool, <-chan struct{})) {
	if f := asking.Load(); f != nil && *f != nil {
		(*f)(path, poll)
	}
}

// OnRoleStart calls f in the goroutine of the request whose answer started the role read, once the read has
// started; f may block. nil undoes it.
func OnRoleStart(f func()) { starting.Store(&f) }

var starting atomic.Pointer[func()]

func roleStarted() {
	if f := starting.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// OnAccept has record take each error f returns as the failure of an accept, before it accepts. nil
// undoes it.
func OnAccept(f func() error) { failing.Store(&f) }

var failing atomic.Pointer[func() error]

func accept(ln net.Listener) (net.Conn, error) {
	if f := failing.Load(); f != nil && *f != nil {
		if err := (*f)(); err != nil {
			return nil, err
		}
	}
	return ln.Accept()
}
