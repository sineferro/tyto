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
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/bounded"
	"github.com/sineferro/libhootl/net/listen"
	"github.com/sineferro/libhootl/net/tlscert"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/view/fault"
	"github.com/sineferro/tyto/view/life"
)

// maxBody is the most request body bytes a request may declare.
const maxBody = 1 << 20

// Controller is what the view renders: the controller that answers on this listener.
type Controller interface {
	Do(ctx context.Context, r *controller.Request) controller.Answer
	// Streams says whether the controller reads the body of a request of method to path itself, as it arrives, and the most
	// bytes it may hold. The view does not buffer such a body: Do gets Request.Stream, exactly Request.Length bytes, reads it
	// on its own goroutine and never after it returns. A body declared longer than limit is handed over unread, as one
	// past the buffering cap is.
	Streams(method, path string) (limit int64, ok bool)
	// Delay is how long r waits before the controller is asked, on the clock given, beyond the delay of a slow surface: that of
	// a request it relays to a controller that is slow itself.
	Delay(r *controller.Request) (time.Duration, clock.Clock)
	// Certificate is the certificate a new connection is presented; nil for the listener's.
	Certificate() *tls.Certificate
	// Down says whether the controller is down, answering nothing.
	Down() bool

	// What follows does for a protocol fault, which is decided here, what it does to a session or the request log.

	// Taken logs r, marked with its fault, as answered with status in the controller's place; 0 for no answer.
	Taken(r *controller.Request, status int)
	// Failure is the error the controller that answers path gives at status, in its own form.
	Failure(path string, status int) controller.Answer
	// Expire ends the session r presents, as its idle timeout would.
	Expire(r *controller.Request)
}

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

var defaults = Limits{Conns: DefaultConns, Guard: 10 * time.Second}

// The connection cap where none is given, and the most one may be. They are platform data's own caps, which a view does not
// know: a node's test holds the two pairs equal.
const (
	DefaultConns = 256
	MaxConns     = 1 << 16
)

// The most a profile may raise the guard to.
const maxGuard = 10 * time.Minute

// resolved is l with each field that is not positive at its default, and each held to its ceiling.
func (l Limits) resolved() Limits {
	out := defaults
	if l.Conns > 0 {
		out.Conns = min(l.Conns, MaxConns)
	}
	if l.Guard > 0 {
		out.Guard = min(l.Guard, maxGuard)
	}
	return out
}

// Serve answers HTTPS on ln until ctx ends, then closes ln and every connection. It applies the faults that faults holds and
// serves as surface says, either nil for none and both free to change while it serves. Nothing of the surface's state reaches
// the controller: a request held or reset is never asked of it. Running out of descriptors or memory is
// waited out on wall time, as the socket guard runs: a node clock that stands still must not stop the listener. A panic while a
// connection is answered is recovered there: that connection closes unanswered and crashed is called, for whoever
// supervises the listener to decide what else ends.
func Serve(ctx context.Context, ln net.Listener, cert tls.Certificate, c Controller, faults *fault.Table, surface Surface,
	lim Limits, crashed func()) (err error) {
	lim = lim.resolved()
	var fl *faulting
	if faults != nil {
		fl = &faulting{fs: faults, c: c}
	}
	conf := presenting(c, cert)
	var (
		mu     sync.Mutex
		open   = map[net.Conn]int{} // each with the restarts its surface had counted when it was taken
		closed bool
		wg     sync.WaitGroup
	)
	// A blocked read sees no context, so shutdown closes every connection under it. It reports whether the
	// shutdown had already closed them.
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
		// An ended context is the one way Serve ends cleanly, though the backoff may see it before the shutdown runs.
		ended := closeAll() || ctx.Err() != nil
		wg.Wait()
		if ended {
			err = nil
		}
	}()
	if surface != nil {
		// Stopped before the wait for the connections, whatever ends the accept loop.
		watching, unwatch := context.WithCancel(ctx)
		defer unwatch()
		wg.Go(func() { sweep(watching, surface, &mu, open) })
	}
	for {
		var raw net.Conn
		if raw, err = listen.Accept(ctx, ln.Accept, nil); err != nil {
			break
		}
		mu.Lock()
		if closed || ctx.Err() != nil {
			mu.Unlock()
			unserved(ln, raw)
			break
		}
		if len(open) >= lim.Conns {
			mu.Unlock()
			raw.Close()
			continue
		}
		lv := lived{sf: surface}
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
			cn := &connection{raw: raw, conn: tls.Server(raw, conf), c: c, fl: fl, lv: lv, guard: lim.Guard}
			cn.answer(ctx, crashed)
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

// connection is one connection the listener serves.
type connection struct {
	raw  net.Conn // the socket under conn
	conn *tls.Conn
	br   *bufio.Reader // reads conn, once its handshake is done
	// bw writes conn, from the first answer on. An answer that fails ends the connection, so bw is empty before the next.
	bw    *bufio.Writer
	c     Controller
	fl    *faulting // nil for a listener with no faults
	lv    lived
	guard time.Duration
}

// answer serves the connection's requests in turn. Anything it cannot frame closes the connection unanswered,
// including a client speaking plain HTTP, whose bytes fail the handshake; but a chunked write, and a body a
// controller would stream that declares no length, is answered 411 first. Reads from the client run under a wall-time
// socket guard, so a client that stalls cannot hold its connection; the guard is lifted while the controller answers,
// which may take as long as the node clock says. One guard covers the handshake and the first request, head and body;
// the one armed for the next head is set once the controller has answered. Writes run under the same guard, renewed
// for each part of an answer, so a client that stops reading cannot hold an answer, or what it holds, for long; once
// a move or a restore waits for the answer, the rest of it has one guard in all, so a client that reads slowly cannot
// hold that either. A panic is recovered here, and crashed called, before the connection closes, so whoever
// supervises the listener hears of it before the client does.
func (cn *connection) answer(ctx context.Context, crashed func()) {
	defer cn.conn.Close()
	defer func() {
		if recover() != nil {
			crashed()
		}
	}()
	if cn.lv.sf != nil && cn.waiting(ctx) != nil {
		return
	}
	guarded := func() error { return cn.conn.SetReadDeadline(time.Now().Add(cn.guard)) }
	if guarded() != nil || cn.conn.HandshakeContext(ctx) != nil {
		return
	}
	cn.br = bufio.NewReader(cn.conn)
	for {
		req, err := wire.ReadRequest(cn.br)
		limit, streamed := int64(0), false
		if req != nil {
			limit, streamed = streams(cn.c, req)
		}
		if unsized(req, err) || streamed && err == nil && req.Length < 0 {
			cn.end(lengthRequired(cn.conn, cn.guard), true)
			return
		}
		if err != nil {
			return
		}
		if !streamed && req.Length > maxBody || streamed && req.Length > limit {
			if cn.conn.SetReadDeadline(time.Time{}) == nil {
				r := request(req, nil, false)
				r.Unread = true
				cn.end(cn.respond(ctx, r), true)
			}
			return
		}
		var (
			body []byte
			st   *stream
		)
		if streamed {
			st = newStream(req.Body, cn.conn, req.Length, cn.guard, bodyTime(req.Length, cn.guard),
				continuer(cn.conn, req, cn.guard))
			if cn.conn.SetReadDeadline(time.Time{}) != nil {
				return
			}
		} else {
			if tell := continuer(cn.conn, req, cn.guard); tell != nil {
				tell()
			}
			if body, err = bounded.Read(req.Body, maxBody); err != nil || cn.conn.SetReadDeadline(time.Time{}) != nil {
				return
			}
		}
		r := request(req, body, !streamed)
		if streamed {
			r.Stream, r.Length, r.Abort = st, req.Length, st.abort
		}
		err = cn.respond(ctx, r)
		// No further request is read after a body left unread: it may be as long as the limit allows, and frames the connection.
		unread := leaves(r)
		if err != nil || req.Proto != "HTTP/1.1" || wire.Closes(req.Proto, req.Headers) || unread {
			cn.end(err, unread)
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
func (cn *connection) meet(ctx context.Context, st life.Status, resumes bool) error {
	held := false
	for withholds(st, resumes) && !cn.lv.gone(st) {
		if !held {
			connHeld(cn.raw.LocalAddr())
		}
		held = true
		changed := cn.lv.sf.Changed()
		if st = cn.lv.sf.Status(); !withholds(st, resumes) || cn.lv.gone(st) {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if cn.lv.gone(st) || held && !resumes {
		return reset(cn.raw)
	}
	return nil
}

// heldAt is meet for a request read from the connection, watching for the client to go while the request is held,
// except for a request whose body is streamed, which the stream's own reads see to.
func (cn *connection) heldAt(ctx context.Context, st life.Status, streamed, resumes bool) error {
	if !withholds(st, resumes) || streamed {
		return cn.meet(ctx, st, resumes)
	}
	watched, stop := watch(ctx, cn.conn, cn.br)
	err := cn.meet(watched, st, resumes)
	return cmp.Or(err, stop())
}

// waiting is meet for a connection before its handshake, which ends where its client hangs up while it is held: a
// connection held long after its client has gone would count as load, and hold a slot of the cap.
func (cn *connection) waiting(ctx context.Context) error {
	st := cn.lv.sf.Status()
	if !withholds(st, true) {
		return cn.meet(ctx, st, true)
	}
	ctx, gone := context.WithCancel(ctx)
	defer gone()
	stop := hangups(cn.raw, gone)
	err := cn.meet(ctx, st, true)
	stop()
	return err
}

// wait waits out a delay of a request, false where ctx ended first.
type wait func(ctx context.Context) bool

// slowed waits out each of the delays of a request before it is asked of the controller, and then meets the surface as
// it is: a state that began meanwhile holds or ends the request as it would one just read. A client that goes while it
// waits ends its connection, as does the death of the process that took it; one whose body is streamed is watched for
// its hang-up, since its body waits unread.
func (cn *connection) slowed(ctx context.Context, waits []wait, streamed bool) error {
	if len(waits) == 0 {
		return nil
	}
	ctx, gone := context.WithCancel(ctx)
	defer gone()
	if cn.lv.sf != nil {
		dead := cn.lv.died(ctx, gone)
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
	var (
		ok  bool
		err error
	)
	if streamed {
		stop := hangups(cn.raw, gone)
		ok = all(ctx)
		stop()
		err = cn.raw.SetReadDeadline(time.Time{})
	} else {
		watched, stop := watch(ctx, cn.conn, cn.br)
		ok = all(watched)
		err = stop()
	}
	if err != nil {
		return err
	}
	if !ok {
		return errFaulted
	}
	if cn.lv.sf == nil {
		return nil
	}
	return cn.heldAt(ctx, cn.lv.sf.Status(), streamed, true)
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

// leaves says whether r was answered with some of its body unread, so that its connection ends.
func leaves(r *controller.Request) bool {
	st, streamed := r.Stream.(*stream)
	return r.Unread || streamed && st.left > 0
}

// maxLinger is how long a connection that ends with a body unread goes on taking it.
const maxLinger = time.Second

// end ends a connection after its last answer, err being what respond returned and unread whether some of the request's body
// was left. Where the answer failed it closes under the TLS first: a close_notify to a peer that is not reading waits out
// crypto/tls's own write deadline, holding the connection's slot. A truncated answer is the one failure that ends with a
// close_notify, so a client sees the answer cut short.
//
// To close a socket with bytes unread resets it, and a reset can destroy the answer before the client has read it. So the
// connection only ends its own side then, and drops what comes until the client closes or the time is up, however the client
// sends.
func (cn *connection) end(err error, unread bool) {
	if err != nil && !errors.Is(err, errTruncated) {
		cn.raw.Close()
		return
	}
	half, ok := cn.raw.(interface{ CloseWrite() error })
	if !unread || !ok || cn.conn.CloseWrite() != nil || half.CloseWrite() != nil ||
		cn.raw.SetReadDeadline(time.Now().Add(min(maxLinger, cn.guard))) != nil {
		return
	}
	_, _ = io.Copy(io.Discard, cn.raw)
}

// respond has r answered and writes the answer, head and then each part of its body, copying a body whole only to code
// it; a HEAD answer is its head alone, a coded one's stating the coded length. The answer is done, and nothing holds it,
// once respond returns. A request read once ctx has ended is not answered: the listener is closing. An error ends the
// connection.
func (cn *connection) respond(ctx context.Context, r *controller.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	streamed := r.Stream != nil
	// Before any fault is matched, so that a surface that answers nothing uses none of a fault's count.
	if cn.lv.sf != nil {
		// Counted and judged in one step: the sweep may not yet have reset the connection of a process that died, and
		// the process up now, which never read its request, must not count it.
		met := cn.lv.sf.Request(cn.lv.gen)
		r.Lost = met.Lost // before any hold, under which a reset of the controller may kill the process that read it
		if err := cn.heldAt(ctx, met, streamed, true); err != nil {
			return err
		}
	}
	var waits []wait
	if cn.lv.sf != nil {
		if now := cn.lv.sf.Status(); now.State == life.Slow {
			waits = append(waits, func(ctx context.Context) bool { return cn.lv.sf.Wait(ctx, now.Step.Delay) })
		}
	}
	if d, on := cn.c.Delay(r); d > 0 {
		waits = append(waits, func(ctx context.Context) bool { return clock.Wait(ctx, on, d) == nil })
	}
	if err := cn.slowed(ctx, waits, streamed); err != nil {
		return err
	}
	if cn.lv.sf != nil && cn.lv.gone(cn.lv.sf.Status()) {
		return reset(cn.raw)
	}
	a, f, err := cn.faulted(ctx, r)
	if err != nil {
		return err
	}
	done := sync.OnceFunc(func() {
		if a.Done != nil {
			a.Done()
		}
	})
	defer done()
	if a.Unanswered {
		return reset(cn.raw)
	}
	a = coded(a)
	// What the controller took is done, whatever the surface does with the answer; what it lent the answer goes back
	// before the answer is held, so that the door is let go once and a hold never keeps a move waiting.
	if cn.lv.sf != nil {
		now := cn.lv.sf.Status()
		if now.State == life.Stuck {
			done()
		}
		if err := cn.heldAt(ctx, now, streamed, false); err != nil {
			return err
		}
	}
	if f.Kind == StaleETag {
		a.Header = staled(cn.fl.fs.Seed(), a.Header)
	}
	if err := cn.conn.SetReadDeadline(time.Now().Add(cn.guard)); err != nil {
		return err
	}
	wr := &writing{conn: cn.conn, guard: cn.guard}
	if err := wr.renew(); err != nil {
		return err
	}
	if a.Waited != nil {
		a.Waited(wr.hurry)
	}
	if cn.bw == nil {
		cn.bw = bufio.NewWriterSize(cn.conn, 16<<10)
	}
	w := cn.bw
	head := framed(a)
	if leaves(r) {
		closing(head)
	}
	parts := append([][]byte{a.Body}, a.Parts...)
	if r.Method == http.MethodHead || controller.EndsAtHead(a.Status) {
		parts = nil
	}
	if f.Kind == Truncate || f.Kind == Hang {
		if err := cut(w, head, parts, f.Bytes); err != nil {
			return err
		}
		if f.Kind == Hang {
			// What the controller lent the answer goes back now: a hang holds the connection, never the controller.
			done()
			return cn.fl.hold(cn.conn, f.id)
		}
		return errTruncated
	}
	if a.Feed != nil {
		if r.Method == http.MethodHead {
			return cmp.Or(wire.WriteHead(w, fedHead(a)), w.Flush(), errFed)
		}
		return fed(ctx, cn.conn, cn.br, w, a, cn.guard)
	}
	if err := wire.WriteHead(w, head); err != nil {
		return err
	}
	for _, p := range parts {
		if err := wr.renew(); err != nil {
			return err
		}
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	if err := wr.renew(); err != nil {
		return err
	}
	return w.Flush()
}

// faulted is the answer to r with the protocol fault that matches it applied, and that fault, the zero one where none
// does; or the error of a fault that ends the connection.
//
// A fault is applied here, where the request is read whole, the controller not yet asked and the socket under the TLS
// in reach: one that answers in the controller's place never reaches it, and one that breaks the connection does so
// beneath the protocol.
func (cn *connection) faulted(ctx context.Context, r *controller.Request) (controller.Answer, applied, error) {
	var (
		none controller.Answer
		f    applied
	)
	// A controller that is down answers nothing, so no fault answers or breaks in its place.
	if cn.fl != nil && !cn.fl.c.Down() {
		if g, id, ok := fault.Match(cn.fl.fs, func(f Fault) bool { return f.matches(r.Method, r.Path) }); ok {
			f = applied{g, id}
		}
	}
	r.Fault = string(f.Kind)
	switch {
	case f.Kind == Status:
		a := override(cn.fl.c, f.Fault, r.Path)
		switch {
		case a.Unanswered: // a request the door refuses is no more logged than one it refuses through Do
		case a.Standin:
			// The fault sits on a relayed controller that cannot answer, so the request goes on as one no fault met.
			// Its count is lent while the answer is made, since only asking shows a stand-in, a panic's included.
			// A later fault matching the path stays unmet, as under first-match a request meets one fault at most.
			if a.Done != nil {
				a.Done()
			}
			cn.fl.fs.Unapply(f.id)
			r.Fault = ""
			return cn.asked(ctx, r), f, nil
		default:
			cn.fl.c.Taken(r, a.Status)
		}
		return a, f, nil
	case f.Kind == Reset:
		cn.fl.c.Taken(r, 0)
		return none, f, reset(cn.raw)
	case f.Kind == TLS:
		cn.fl.c.Taken(r, 0)
		return none, f, broken(cn.raw, cn.guard)
	case f.Kind == Hang && f.Bytes < 0:
		cn.fl.c.Taken(r, 0)
		return none, f, cn.fl.hold(cn.conn, f.id)
	case f.Kind == Latency:
		// Waited before the controller is asked, so the wait holds nothing of the controller's and the answer is
		// made, and dated, when it is sent.
		if err := cn.fl.delayed(ctx, cn.conn, cn.br, f.Delay); err != nil {
			cn.fl.c.Taken(r, 0)
			return none, f, err
		}
	case f.Kind == Expire:
		cn.fl.c.Expire(r)
	}
	return cn.asked(ctx, r), f, nil
}

// asked is the controller's answer to r, asked with a context that also ends when the client goes: what the controller
// waits on, node time or a fetch, never outlives the client, so a request whose client has left holds nothing waiting
// for it.
func (cn *connection) asked(ctx context.Context, r *controller.Request) controller.Answer {
	st, streamed := r.Stream.(*stream)
	// An empty stream reads nothing from br, so the client is watched from the start.
	if !streamed || r.Length == 0 {
		ctx, stop := watch(ctx, cn.conn, cn.br)
		defer func() { _ = stop() }()
		return cn.c.Do(ctx, r)
	}
	// The controller reads the body from br itself, so nothing else may until it has read the last byte: a client that
	// goes before then fails its reads.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := func() error { return nil }
	st.drained = func() {
		var watched context.Context
		watched, stop = watch(ctx, cn.conn, cn.br)
		context.AfterFunc(watched, cancel)
	}
	defer func() { _ = stop() }()
	return cn.c.Do(ctx, r)
}

// watch is ctx, ended too when the client goes; a client that sends its next request meanwhile is still there, and
// its request waits in br. What it returns ends the watch, leaving nothing reading, and returns the error of a
// connection that does not read on.
func watch(ctx context.Context, conn *tls.Conn, br *bufio.Reader) (context.Context, func() error) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := br.Peek(1); err != nil && !isTimeout(err) {
			cancel()
		}
	}()
	return ctx, func() error {
		// A deadline already past wakes the watcher, which takes it for no news.
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		<-done
		cancel()
		return conn.SetReadDeadline(time.Time{})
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
// the end of a head that holds none. An answer that its status ends at its head keeps the length that the head holds, or
// none. A head's other framing is dropped, and a second Content-Length with it.
func framed(a controller.Answer) *wire.Response {
	n := len(a.Body)
	for _, p := range a.Parts {
		n += len(p)
	}
	ends := controller.EndsAtHead(a.Status)
	length := wire.Header{Name: "Content-Length", Value: strconv.Itoa(n)}
	headers := make([]wire.Header, 0, len(a.Header)+1)
	set := false
	for _, h := range a.Header {
		switch {
		case strings.EqualFold(h.Name, "Transfer-Encoding"):
		case strings.EqualFold(h.Name, "Content-Length"):
			if !set {
				if !ends { // else it tells of a body not sent, as a 304 does of the one the client holds
					h = wire.Header{Name: h.Name, Value: length.Value}
				}
				headers = append(headers, h)
				set = true
			}
		default:
			headers = append(headers, h)
		}
	}
	if !set && !ends {
		headers = append(headers, length)
	}
	return &wire.Response{Status: a.Status, Reason: http.StatusText(a.Status), Headers: headers}
}

// closing has head say that the connection closes after it, whatever it said of that.
func closing(head *wire.Response) {
	head.Headers = slices.DeleteFunc(head.Headers, func(h wire.Header) bool { return strings.EqualFold(h.Name, "Connection") })
	head.Headers = append(head.Headers, wire.Header{Name: "Connection", Value: "close"})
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
	var (
		mu      sync.Mutex
		shown   *tls.Certificate
		current = withCert(&cert)
	)
	return &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		if own := c.Certificate(); own != shown {
			shown, current = own, withCert(cmp.Or(own, &cert))
		}
		return current, nil
	}}
}
