// SPDX-License-Identifier: BSD-3-Clause

package https

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	rf "github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/tlscert"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/view/life"
)

// maxBody is the most request body bytes a request may declare.
const maxBody = 1 << 20

// Controller is what the view renders: the controller that answers on this listener.
type Controller interface {
	Do(ctx context.Context, r *controller.Request) controller.Answer
}

// Streamer is a controller that reads the bodies of some requests itself, as they arrive, which the view then does not
// buffer: the controller gets Request.Stream, exactly Request.Length bytes. A body declared longer than limit is not
// read: it is handed over unread, as one past the buffering cap is.
type Streamer interface {
	Controller
	// Streams says whether the body of a request of method to path is streamed, and the most bytes it may hold.
	Streams(method, path string) (limit int64, ok bool)
}

// Delayer is a controller that delays some requests before it is asked, beyond the delay of a slow surface: those it
// relays to a controller that is slow itself. Delay is how long r waits, on the clock given.
type Delayer interface {
	Delay(r *controller.Request) (time.Duration, clock.Clock)
}

// Certified is a controller that may present a certificate of its own in place of the one the listener serves with.
type Certified interface {
	// Certificate is the certificate a new connection is presented; nil for the listener's.
	Certificate() *tls.Certificate
}

// Faultable is a controller that protocol faults can reach: they are decided here, and what they do to a session or
// the request log is done by the controller.
type Faultable interface {
	Controller
	// Taken logs r, marked with its fault, as answered with status in the controller's place; 0 for no answer.
	Taken(r *controller.Request, status int)
	// Failure is the error the controller that answers path gives at status, in its own form.
	Failure(path string, status int) controller.Answer
	// Expire ends the session r presents, as its idle timeout would.
	Expire(r *controller.Request)
	// Down says whether the controller is down, answering nothing.
	Down() bool
}

// Option is a setting of Serve.
type Option func(*options)

type options struct {
	faults  *Faults
	surface Surface
}

// WithFaults has the listener apply the faults fs holds, changed while it serves; the controller must be Faultable.
func WithFaults(fs *Faults) Option { return func(o *options) { o.faults = fs } }

// Surface is the life of the surface the listener serves, which says what the listener does with the connections and
// requests it meets: a stuck surface reads and answers nothing, a silent one takes connections and requests and answers
// nothing, a crashed or restarting one resets what it meets. A *life.Surface is one.
type Surface interface {
	// Request counts a request read on a connection taken when the surface had counted restarts, unless its process
	// has died since, and gives the status it meets.
	Request(restarts int) life.Status
	// Connected counts a connection accepted, with open the connections its process holds now, itself included, and
	// gives the state it meets.
	Connected(open int) life.State
	// Closed counts a connection ended, with open the connections its process still holds.
	Closed(open int)
	Status() life.Status
	Changed() <-chan struct{}
	// Wait waits out a slow surface's delay d, and reports false where ctx ended first.
	Wait(ctx context.Context, d time.Duration) bool
}

// WithSurface has the listener serve as s says, which may change while it serves. Nothing of the surface's state reaches
// the controller: a request held or reset is never asked of it.
func WithSurface(s Surface) Option { return func(o *options) { o.surface = s } }

// Certificate makes the listener's self-signed certificate, valid from now. Clients of a BMC do not verify it.
func Certificate(now time.Time) (tls.Certificate, error) {
	return tlscert.SelfSigned(x509.Certificate{
		Subject:     pkix.Name{CommonName: "tyto"},
		NotBefore:   now,
		NotAfter:    now.AddDate(10, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
}

// Limits are the family's bounds on what clients can hold: open connections, and how long a socket may wait on a
// client. A zero field takes the default.
type Limits struct {
	Conns int
	Guard time.Duration
}

type limits struct {
	conns int
	guard time.Duration
}

var defaults = limits{conns: DefaultConns, guard: 10 * time.Second}

// DefaultConns is the connection cap where none is given, and MaxConns the most a profile may raise it to.
const (
	DefaultConns = 256
	MaxConns     = 1 << 16
)

// The most a profile may raise the guard to.
const maxGuard = 10 * time.Minute

// resolved is l with each field that is not positive at its default, and each held to its ceiling.
func (l Limits) resolved() limits {
	out := defaults
	if l.Conns > 0 {
		out.conns = min(l.Conns, MaxConns)
	}
	if l.Guard > 0 {
		out.guard = min(l.Guard, maxGuard)
	}
	return out
}

// Serve answers HTTPS on ln until ctx ends, then closes ln and every connection. Running out of descriptors is
// waited out on wall time, as the socket guard runs: a node clock that stands still must not stop the listener. A
// panic while a connection is answered is recovered there: that connection closes unanswered and crashed is called,
// for whoever supervises the listener to decide what else ends.
func Serve(ctx context.Context, ln net.Listener, cert tls.Certificate, c Controller, lim Limits, crashed func(),
	opts ...Option) error {
	return serve(ctx, ln, cert, c, clock.Real(), lim.resolved(), crashed, opts...)
}

// serve is Serve with the clock its backoff waits on.
func serve(ctx context.Context, ln net.Listener, cert tls.Certificate, c Controller, clk clock.Clock, lim limits,
	crashed func(), opts ...Option) (err error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	var fl *faulting
	if o.faults != nil {
		fc, ok := c.(Faultable)
		if !ok {
			ln.Close()
			return errFaultable
		}
		fl = &faulting{fs: o.faults, c: fc}
	}
	conf := presenting(c, cert)
	var (
		mu     sync.Mutex
		open   = map[net.Conn]int{} // each with the restarts its surface had counted when it was taken
		closed bool
		wg     sync.WaitGroup
	)
	// A blocked read sees no context, so shutdown closes every connection under it. It reports whether the
	// context had already ended, the one way Serve ends cleanly.
	closeAll := func() (already bool) {
		mu.Lock()
		defer mu.Unlock()
		already, closed = closed, true
		ln.Close()
		for raw := range open {
			raw.Close()
		}
		return already
	}
	stop := context.AfterFunc(ctx, func() { closeAll() })
	// Deferred, so a panic in the accept loop still closes every connection and waits for them.
	defer func() {
		stop()
		ended := closeAll()
		wg.Wait()
		if ended {
			err = nil
		}
	}()
	if o.surface != nil {
		// Stopped before the wait for the connections, whatever ends the accept loop.
		watching, unwatch := context.WithCancel(ctx)
		defer unwatch()
		wg.Go(func() { sweep(watching, o.surface, &mu, open) })
	}
	wait := time.Duration(0)
	for {
		var raw net.Conn
		if raw, err = ln.Accept(); transient(err) {
			wait = min(max(2*wait, minBackoff), maxBackoff)
			if !pause(ctx, clk, wait) {
				break
			}
			continue
		} else if err != nil {
			break
		}
		wait = 0
		mu.Lock()
		if closed || ctx.Err() != nil {
			mu.Unlock()
			unserved(ln, raw)
			break
		}
		if len(open) >= lim.conns {
			mu.Unlock()
			raw.Close()
			continue
		}
		lv := lived{sf: o.surface}
		if lv.sf != nil {
			// Read under the lock the sweep reads under, so that a restart is either the sweep's or this connection's.
			lv.gen = lv.sf.Status().Restarts
			if s, ok := ln.(Shared); ok {
				if of, restarts := s.Took(); of == lv.sf && restarts != lv.gen {
					mu.Unlock()
					_ = reset(raw)
					continue
				}
			}
		}
		open[raw] = lv.gen
		wg.Add(1)
		if lv.sf != nil {
			// Counted under the lock, so that the counts reach the surface in the order they were taken.
			lv.sf.Connected(ofProcess(open, lv.gen))
		}
		mu.Unlock()
		go func() {
			defer wg.Done()
			answer(ctx, raw, tls.Server(raw, conf), c, fl, lv, lim.guard, crashed)
			mu.Lock()
			defer mu.Unlock()
			delete(open, raw)
			if lv.sf != nil {
				lv.sf.Closed(ofProcess(open, lv.sf.Status().Restarts))
			}
		}()
	}
	return err
}

// ofProcess is how many of the open connections the process that had counted restarts took: those of a process that died
// are its, gone with it, however soon the sweep resets them.
func ofProcess(open map[net.Conn]int, restarts int) int {
	n := 0
	for _, gen := range open {
		if gen == restarts {
			n++
		}
	}
	return n
}

// Shared is a listener whose socket outlives one Serve: a connection it handed to a Serve that was ending goes back to
// it, for whoever serves next, instead of being dropped.
type Shared interface {
	net.Listener
	Return(net.Conn)
	// Took is the surface that the connection Accept gave last was taken from the socket for, and the restarts it had
	// counted: one that has restarted since has lost the connection. It is called by the goroutine that calls Accept.
	Took() (of Surface, restarts int)
}

// unserved disposes of a connection taken once Serve was ending.
func unserved(ln net.Listener, raw net.Conn) {
	if s, ok := ln.(Shared); ok {
		s.Return(raw)
		return
	}
	raw.Close()
}

const (
	minBackoff = 5 * time.Millisecond
	maxBackoff = time.Second
)

// transient is an Accept error that passes once descriptors are freed.
func transient(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

// pause waits d on clk, and reports false if ctx ended first.
func pause(ctx context.Context, clk clock.Clock, d time.Duration) bool {
	t := clk.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return true
	case <-ctx.Done():
		return false
	}
}

// answer serves one connection's requests in turn. Anything it cannot frame closes the connection unanswered,
// including a client speaking plain HTTP, whose bytes fail the handshake; but a body a controller would stream that
// declares no length is answered 411 first. Reads from the client run under a
// wall-time socket guard, so a client that stalls cannot hold its connection; the guard is lifted while the
// controller answers, which may take as long as the node clock says. One guard covers the handshake and the first
// request, head and body; the one armed for the next head is set once the controller has answered. Writes run under
// the same guard, renewed for each part of an answer, so a client that stops reading cannot hold an answer, or what
// it holds, for long. A panic is recovered here, and crashed called, before the connection closes, so whoever
// supervises the listener hears of it before the client does.
func answer(ctx context.Context, raw net.Conn, conn *tls.Conn, c Controller, fl *faulting, lv lived,
	guard time.Duration, crashed func()) {
	defer conn.Close()
	defer func() {
		if recover() != nil {
			crashed()
		}
	}()
	if lv.sf != nil && lv.waiting(ctx, raw) != nil {
		return
	}
	guarded := func() error { return conn.SetReadDeadline(time.Now().Add(guard)) }
	if guarded() != nil || conn.HandshakeContext(ctx) != nil {
		return
	}
	br := bufio.NewReader(conn)
	for {
		req, err := wire.ReadRequest(br)
		limit, streamed := int64(0), false
		if req != nil {
			limit, streamed = streams(c, req)
		}
		if streamed && unframed(req, err) {
			cutOff(raw, lengthRequired(conn, guard))
			return
		}
		if err != nil {
			return
		}
		if !streamed && req.Length > maxBody || streamed && req.Length > limit {
			if conn.SetReadDeadline(time.Time{}) == nil {
				cutOff(raw, respond(ctx, raw, conn, br, c, fl, lv, req, nil, nil, true, guard))
			}
			return
		}
		var (
			body []byte
			st   *stream
		)
		if streamed {
			st = newStream(req.Body, conn, req.Length, guard, bodyTime(req.Length, guard), continuer(conn, req, guard))
			if conn.SetReadDeadline(time.Time{}) != nil {
				return
			}
		} else {
			if body, err = io.ReadAll(io.LimitReader(req.Body, maxBody+1)); err != nil || len(body) > maxBody ||
				conn.SetReadDeadline(time.Time{}) != nil {
				return
			}
		}
		err = respond(ctx, raw, conn, br, c, fl, lv, req, body, st, false, guard)
		// A body left unread is never drained: it may be as long as the limit allows, and the connection is framed by it.
		if err != nil || req.Proto != "HTTP/1.1" || wire.Closes(req.Proto, req.Headers) || st != nil && st.left > 0 {
			cutOff(raw, err)
			return
		}
	}
}

// lived is what a connection knows of the surface that took it: the surface, nil for none, and the restarts it had
// counted then. A connection is the process's: one restart after it was taken, and it is gone.
type lived struct {
	sf  Surface
	gen int
}

// gone says whether the process that took the connection has died by st: it is crashed or restarting, or has restarted
// since.
func (lv lived) gone(st life.Status) bool {
	return st.Restarts != lv.gen || st.State == life.Crashed || st.State == life.Restarting
}

// sweep resets every open connection whose process has died, each time the surface changes, the idle ones too.
func sweep(ctx context.Context, sf Surface, mu *sync.Mutex, open map[net.Conn]int) {
	for {
		changed := sf.Changed()
		mu.Lock()
		st := sf.Status()
		for raw, gen := range open {
			if (lived{sf, gen}).gone(st) {
				_ = reset(raw)
			}
		}
		mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// withholds says whether st holds what meets it: a stuck surface holds everything, a silent one only what has yet to be
// answered, which resumes.
func withholds(st life.Status, resumes bool) bool {
	return st.State == life.Stuck || resumes && st.State == life.Silent
}

// meet is what a request or connection does with the surface as st reads it: nil where it goes on, once held while the
// surface holds it, else the error that ends its connection, the socket reset where its process has died, before or
// under the hold. It ends too where ctx does, and where it may not go on after the hold: what it holds is answered
// already.
func (lv lived) meet(ctx context.Context, raw net.Conn, st life.Status, resumes bool) error {
	held := false
	for withholds(st, resumes) && !lv.gone(st) {
		if !held {
			connHeld(raw.LocalAddr())
		}
		held = true
		changed := lv.sf.Changed()
		if st = lv.sf.Status(); !withholds(st, resumes) || lv.gone(st) {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if lv.gone(st) || held && !resumes {
		return reset(raw)
	}
	return nil
}

// heldAt is meet for a request read from conn, watching for the client to go while the request is held, except for a
// request whose body is streamed, which the stream's own reads see to.
func (lv lived) heldAt(ctx context.Context, raw net.Conn, conn *tls.Conn, br *bufio.Reader, st life.Status, streamed,
	resumes bool) error {
	if !withholds(st, resumes) || streamed {
		return lv.meet(ctx, raw, st, resumes)
	}
	watched, stop := watch(ctx, conn, br)
	err := lv.meet(watched, raw, st, resumes)
	if !stop() && err == nil {
		err = errFaulted
	}
	return err
}

// waiting is meet for a connection before its handshake, which ends where its client hangs up while it is held: a
// connection held long after its client has gone would count as load, and hold a slot of the cap.
func (lv lived) waiting(ctx context.Context, raw net.Conn) error {
	st := lv.sf.Status()
	if !withholds(st, true) {
		return lv.meet(ctx, raw, st, true)
	}
	ctx, gone := context.WithCancel(ctx)
	defer gone()
	stop := hangups(raw, gone)
	err := lv.meet(ctx, raw, st, true)
	stop()
	return err
}

// wait waits out a delay of a request, false where ctx ended first.
type wait func(ctx context.Context) bool

// waitedOn waits d out on clk, false where ctx ended first.
func waitedOn(ctx context.Context, clk clock.Clock, d time.Duration) bool {
	t := clk.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return true
	case <-ctx.Done():
		return false
	}
}

// slowed waits out each of the delays of a request before it is asked of the controller, and then meets the surface as
// it is: a state that began meanwhile holds or ends the request as it would one just read. A client that goes while it
// waits ends its connection, as does the death of the process that took it; one whose body is streamed is watched for
// its hang-up, since its body waits unread.
func (lv lived) slowed(ctx context.Context, raw net.Conn, conn *tls.Conn, br *bufio.Reader, waits []wait,
	streamed bool) error {
	if len(waits) == 0 {
		return nil
	}
	ctx, gone := context.WithCancel(ctx)
	defer gone()
	if lv.sf != nil {
		dead := lv.died(ctx, gone)
		defer dead()
	}
	all := func(ctx context.Context) bool {
		for _, w := range waits {
			if !w(ctx) {
				return false
			}
		}
		return true
	}
	var ok bool
	if streamed {
		stop := hangups(raw, gone)
		ok = all(ctx)
		stop()
		if err := raw.SetReadDeadline(time.Time{}); err != nil {
			return err
		}
	} else {
		watched, stop := watch(ctx, conn, br)
		ok = all(watched)
		if !stop() {
			ok = false
		}
	}
	if !ok {
		return errFaulted
	}
	if lv.sf == nil {
		return nil
	}
	return lv.heldAt(ctx, raw, conn, br, lv.sf.Status(), streamed, true)
}

// died calls gone once the process that took the connection has died, until the stop it returns is called; stop waits
// for the watch to end.
func (lv lived) died(ctx context.Context, gone func()) (stop func()) {
	ctx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			changed := lv.sf.Changed()
			if lv.gone(lv.sf.Status()) {
				gone()
				return
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() {
		end()
		<-done
	}
}

// cutOff ends a connection whose answer failed, err being what respond returned. It closes under the TLS first: a
// close_notify to a peer that is not reading waits out crypto/tls's own write deadline, holding the connection's slot.
// A truncated answer is the one failure that ends with a close_notify, so a client sees the answer cut short.
func cutOff(raw net.Conn, err error) {
	if err != nil && !errors.Is(err, errTruncated) {
		raw.Close()
	}
}

// respond has c answer req, whose body was read whole, and writes the answer, head and then each part of its body,
// copying a body whole only to code it; a HEAD answer is its head alone, a coded one's stating the coded length. The
// answer is done, and nothing holds it, once respond returns. A request read once ctx has ended is not answered: the
// listener is closing.
//
// A protocol fault that matches req is applied here, where the request is read whole, the controller not yet asked
// and the socket under the TLS in reach: a fault that answers in the controller's place never reaches it, and one
// that breaks the connection does so beneath the protocol. A fault that ends the connection returns an error.
func respond(ctx context.Context, raw net.Conn, conn *tls.Conn, br *bufio.Reader, c Controller, fl *faulting, lv lived,
	req *wire.Request, body []byte, st *stream, unread bool, guard time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, query, _ := strings.Cut(req.Target, "?")
	r := &controller.Request{Method: req.Method, Path: path, RawQuery: query, Header: req.Headers, Body: body,
		Unread: unread}
	if st != nil {
		r.Stream, r.Length, r.Abort = st, req.Length, st.abort
	}
	// Before any fault is matched, so that a surface that answers nothing uses none of a fault's count.
	if lv.sf != nil {
		// Counted and judged in one step: the sweep may not yet have reset the connection of a process that died, and
		// the process up now, which never read its request, must not count it.
		met := lv.sf.Request(lv.gen)
		r.Lost = met.Lost // before any hold, under which a reset of the controller may kill the process that read it
		if err := lv.heldAt(ctx, raw, conn, br, met, st != nil, true); err != nil {
			return err
		}
	}
	var waits []wait
	if lv.sf != nil {
		if now := lv.sf.Status(); now.State == life.Slow {
			waits = append(waits, func(ctx context.Context) bool { return lv.sf.Wait(ctx, now.Step.Delay) })
		}
	}
	if dl, ok := c.(Delayer); ok {
		if d, on := dl.Delay(r); d > 0 {
			waits = append(waits, func(ctx context.Context) bool { return waitedOn(ctx, on, d) })
		}
	}
	if err := lv.slowed(ctx, raw, conn, br, waits, st != nil); err != nil {
		return err
	}
	if lv.sf != nil && lv.gone(lv.sf.Status()) {
		return reset(raw)
	}
	switch req.Method {
	case http.MethodPatch, http.MethodPut, http.MethodPost, http.MethodDelete:
		if sets, ok := rf.Sets(body); ok && !unread && st == nil {
			r.Write = &controller.Write{Props: sets}
		}
	}
	var f applied
	faulted := false
	// A controller that is down answers nothing, so no fault answers or breaks in its place.
	if fl != nil && !fl.c.Down() {
		f, faulted = fl.fs.match(r.Method, path)
	}
	var a controller.Answer
	switch {
	case !faulted:
		a = asked(ctx, conn, br, c, r)
	default:
		r.Fault = string(f.Kind)
		switch {
		case f.Kind == Status:
			a = override(fl.c, f.Fault, path)
			switch {
			case a.Unanswered: // a request the door refuses is no more logged than one it refuses through Do
			case a.Standin:
				// The fault sits on a relayed controller that cannot answer, so the request goes on as one no fault met.
				// Its count is lent while the answer is made, since only asking shows a stand-in, a panic's included.
				// A later fault matching the path stays unmet, as under first-match a request meets one fault at most.
				if a.Done != nil {
					a.Done()
				}
				fl.fs.Unapply(f.id)
				r.Fault = ""
				a = asked(ctx, conn, br, c, r)
			default:
				fl.c.Taken(r, a.Status)
			}
		case f.Kind == Reset:
			fl.c.Taken(r, 0)
			return reset(raw)
		case f.Kind == TLS:
			fl.c.Taken(r, 0)
			return broken(raw, guard)
		case f.Kind == Hang && f.Bytes < 0:
			fl.c.Taken(r, 0)
			return fl.hold(conn, f.id)
		case f.Kind == Latency:
			// Waited before the controller is asked, so the wait holds nothing of the controller's and the answer is
			// made, and dated, when it is sent.
			if !fl.delayed(ctx, conn, br, f.Delay) {
				fl.c.Taken(r, 0)
				return errFaulted
			}
			a = asked(ctx, conn, br, c, r)
		case f.Kind == Expire:
			fl.c.Expire(r)
			a = asked(ctx, conn, br, c, r)
		default:
			a = asked(ctx, conn, br, c, r)
		}
	}
	done := sync.OnceFunc(func() {
		if a.Done != nil {
			a.Done()
		}
	})
	defer done()
	if a.Unanswered {
		return reset(raw)
	}
	a = coded(a)
	// What the controller took is done, whatever the surface does with the answer; what it lent the answer goes back
	// before the answer is held, so that the door is let go once and a hold never keeps a move waiting.
	if lv.sf != nil {
		now := lv.sf.Status()
		if now.State == life.Stuck {
			done()
		}
		if err := lv.heldAt(ctx, raw, conn, br, now, st != nil, false); err != nil {
			return err
		}
	}
	if faulted && f.Kind == StaleETag {
		a.Header = fl.fs.staled(a.Header)
	}
	if err := conn.SetReadDeadline(time.Now().Add(guard)); err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(guard)); err != nil {
		return err
	}
	w := bufio.NewWriterSize(conn, 16<<10)
	parts := append([][]byte{a.Body}, a.Parts...)
	if req.Method == http.MethodHead {
		parts = nil
	}
	if faulted && (f.Kind == Truncate || f.Kind == Hang) {
		if err := cut(w, framed(a), parts, f.Bytes); err != nil {
			return err
		}
		if f.Kind == Hang {
			// What the controller lent the answer goes back now: a hang holds the connection, never the controller.
			done()
			return fl.hold(conn, f.id)
		}
		return errTruncated
	}
	if a.Feed != nil && req.Method == http.MethodGet {
		return fed(ctx, conn, br, w, a, guard)
	}
	if err := wire.WriteHead(w, framed(a)); err != nil {
		return err
	}
	for _, p := range parts {
		if err := conn.SetWriteDeadline(time.Now().Add(guard)); err != nil {
			return err
		}
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	if err := conn.SetWriteDeadline(time.Now().Add(guard)); err != nil {
		return err
	}
	return w.Flush()
}

// asked is c's answer to r, asked with a context that also ends when the client goes: what the controller waits on,
// node time or a fetch, never outlives the client, so a request whose client has left holds nothing waiting for it.
func asked(ctx context.Context, conn *tls.Conn, br *bufio.Reader, c Controller, r *controller.Request) controller.Answer {
	st, streamed := r.Stream.(*stream)
	if !streamed {
		ctx, stop := watch(ctx, conn, br)
		defer stop()
		return c.Do(ctx, r)
	}
	// The controller reads the body from br itself, so nothing else may until it has read the last byte: a client that
	// goes before then fails its reads.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := func() bool { return true }
	st.drained = func() {
		var watched context.Context
		watched, stop = watch(ctx, conn, br)
		context.AfterFunc(watched, cancel)
	}
	defer func() { stop() }()
	return c.Do(ctx, r)
}

// watch is ctx, ended too when the client goes; a client that sends its next request meanwhile is still there, and
// its request waits in br. What it returns ends the watch, leaving nothing reading, and reports whether the connection
// reads on.
func watch(ctx context.Context, conn *tls.Conn, br *bufio.Reader) (context.Context, func() bool) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := br.Peek(1); err != nil && !isTimeout(err) {
			cancel()
		}
	}()
	return ctx, func() bool {
		// A deadline already past wakes the watcher, which takes it for no news.
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		<-done
		cancel()
		return conn.SetReadDeadline(time.Time{}) == nil
	}
}

// coded is a sent in its content coding: its body, parts and all, coded again into one buffer at the coder's default
// level with no name or time in a gzip header, so the same answer is the same bytes within a build, and its head naming
// that coding alone. An answer in none is as it is.
func coded(a controller.Answer) controller.Answer {
	var b bytes.Buffer
	var w io.WriteCloser
	switch a.Coding {
	case "gzip":
		w = gzip.NewWriter(&b)
	case "deflate":
		w = zlib.NewWriter(&b)
	default:
		return a
	}
	for _, p := range append([][]byte{a.Body}, a.Parts...) {
		_, _ = w.Write(p) // a buffer takes every write
	}
	_ = w.Close()
	a.Body, a.Parts = b.Bytes(), nil
	a.Header = append(slices.DeleteFunc(slices.Clone(a.Header), func(h wire.Header) bool {
		return strings.EqualFold(h.Name, "Content-Encoding")
	}), wire.Header{Name: "Content-Encoding", Value: a.Coding})
	return a
}

// framed is the answer framed by its body's own length: the Content-Length the head holds, in its place, or one at
// the end of a head that holds none. A head's other framing is dropped, and a second Content-Length with it.
func framed(a controller.Answer) *wire.Response {
	n := len(a.Body)
	for _, p := range a.Parts {
		n += len(p)
	}
	length := wire.Header{Name: "Content-Length", Value: strconv.Itoa(n)}
	headers := make([]wire.Header, 0, len(a.Header)+1)
	set := false
	for _, h := range a.Header {
		switch {
		case strings.EqualFold(h.Name, "Transfer-Encoding"):
		case strings.EqualFold(h.Name, "Content-Length"):
			if !set {
				headers = append(headers, wire.Header{Name: h.Name, Value: length.Value})
				set = true
			}
		default:
			headers = append(headers, h)
		}
	}
	if !set {
		headers = append(headers, length)
	}
	return &wire.Response{Status: a.Status, Reason: http.StatusText(a.Status), Headers: headers}
}

// presenting is the TLS configuration that presents cert, or the certificate c presents in its place. Each change of
// the certificate presented takes a configuration of its own, whose session tickets are its own, so a session resumed
// from before the change is refused rather than shown the certificate it was made with.
func presenting(c Controller, cert tls.Certificate) *tls.Config {
	// A configuration a client hello picks takes the listener's ticket keys unless it sets its own.
	withCert := func(at *tls.Certificate) *tls.Config {
		conf := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*at}}
		var key [32]byte
		rand.Read(key[:])
		conf.SetSessionTicketKeys([][32]byte{key})
		return conf
	}
	cc, ok := c.(Certified)
	if !ok {
		return withCert(&cert)
	}
	var (
		mu      sync.Mutex
		shown   *tls.Certificate
		current = withCert(&cert)
	)
	return &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		if own := cc.Certificate(); own != shown {
			shown, current = own, withCert(cmp.Or(own, &cert))
		}
		return current, nil
	}}
}
