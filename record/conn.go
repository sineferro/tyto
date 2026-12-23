// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
)

var (
	// errGone is why a connection ends when its client leaves, errCut when the run cuts it after the upstream's
	// certificate changed, errDrain when the stop cuts it.
	errGone  = errors.New("record: the client left")
	errCut   = errors.New("record: the run cut the connection")
	errDrain = errors.New("record: the stop cut the connection")
)

type conn struct {
	s  *server
	id int
	nc net.Conn
	tc *tls.Conn
	in *ahead
	br *bufio.Reader
	// ctx ends when the client leaves or the run cuts the connection, and the connection ends with it.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// state says whether the connection is busy with a request, waiting for one, or ended by the stop while it
	// waited; the stop and the connection race to change it from waiting.
	state atomic.Int32

	upMu sync.Mutex // up as the closing on ctx's end sees it; serve alone sets it
	up   *upstream
}

type upstream struct {
	nc net.Conn // as dialled: closing it ends the connection at once, with no TLS alert to write first
	c  *tls.Conn
	in *ahead
	br *bufio.Reader
}

// A connection's states.
const (
	busy int32 = iota
	waiting
	ended
)

func (s *server) newConn(nc net.Conn, conf *tls.Config) *conn {
	c := &conn{s: s, id: int(s.connID.Add(1)), nc: nc, tc: tls.Server(nc, conf)}
	c.ctx, c.cancel = context.WithCancelCause(context.Background())
	c.in = newAhead(c.tc, func() { c.cancel(errGone) })
	takingOn()
	c.br = bufio.NewReader(c.in)
	return c
}

func (c *conn) serve() {
	defer c.s.wg.Done()
	defer c.s.untrack(c)
	defer c.cancel(nil)
	defer c.end()
	defer func() { _ = c.tc.Close() }()
	defer context.AfterFunc(c.ctx, c.lose)()
	for {
		if !c.state.CompareAndSwap(busy, waiting) || c.s.isStopping() || !c.await() {
			return
		}
		req, err := wire.ReadRequest(c.br)
		read()
		// A request read as the stop let the connection go is never taken on.
		if !c.state.CompareAndSwap(waiting, busy) {
			return
		}
		if err != nil && !errors.Is(err, wire.ErrMalformed) {
			return
		}
		if !c.handle(req, err) {
			return
		}
	}
}

// await waits for the client's next request to begin, and says whether the connection goes on: not once the
// upstream it keeps has closed or said something nobody asked for, nor once the connection has ended.
func (c *conn) await() bool {
	for {
		if c.br.Buffered() > 0 {
			return true
		}
		ready, changed := c.in.poll()
		if ready {
			return true
		}
		var upChanged <-chan struct{}
		if c.up != nil {
			// One poll, so a close between a look and the wait cannot go unseen.
			spoke, ch := c.up.in.poll()
			if spoke || c.up.br.Buffered() > 0 {
				return c.clientLeft()
			}
			upChanged = ch
		}
		select {
		case <-changed:
		case <-upChanged:
		case <-c.ctx.Done():
			return c.clientLeft()
		}
	}
}

// clientLeft says whether the connection ended because its client left. What the client sent first may have
// landed after await last looked, so it is still read; the upstream, closed for the leaving, says nothing.
func (c *conn) clientLeft() bool { return errors.Is(context.Cause(c.ctx), errGone) }

// upstreamSpoke says whether the kept upstream has closed or sent bytes while no request was out.
func (c *conn) upstreamSpoke() bool {
	ready, _ := c.up.in.poll()
	return ready || c.up.br.Buffered() > 0
}

// lose closes the connection and its upstream once its client has left or the run has cut it. A client that
// left may have sent whole requests first: they are still read, and recorded, though never sent.
func (c *conn) lose() {
	cause := context.Cause(c.ctx)
	if !errors.Is(cause, errGone) {
		c.in.abort()
	}
	if errors.Is(cause, errCut) || errors.Is(cause, errDrain) {
		c.linger()
	}
	c.close()
}

// end ends the connection and its upstream at once, dropping what the client sent that is not yet read.
func (c *conn) end() {
	c.in.abort()
	c.close()
}

// close closes both sockets as they are, with no TLS alert to write first, which a stalled peer could hold.
func (c *conn) close() {
	_ = c.nc.Close()
	c.upMu.Lock()
	up := c.up
	c.upMu.Unlock()
	if up != nil {
		up.in.abort()
		_ = up.nc.Close()
	}
}

// reset ends the connection as a reset, which is how a client is told its request failed.
func (c *conn) reset() {
	c.linger()
	c.end()
}

// linger has the connection close as a reset.
func (c *conn) linger() {
	if tcp, ok := c.nc.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
}

// lost is the failure of a request whose connection ended under it: a timeout when its client left or the stop
// cut it, else a reset.
func (c *conn) lost() string {
	if cause := context.Cause(c.ctx); errors.Is(cause, errGone) || errors.Is(cause, errDrain) {
		return trace.Timeout
	}
	return trace.Reset
}

// connect opens the connection to the upstream and returns the failure kind when it cannot.
func (c *conn) connect() (string, error) {
	up, kind, err := c.s.dialUpstream(c.ctx, c)
	if kind != "" {
		return kind, err
	}
	c.upMu.Lock()
	c.up = up
	c.upMu.Unlock()
	if c.ctx.Err() != nil {
		c.close() // the closing on ctx's end may have run before up was set
	}
	return "", nil
}

// dialUpstream opens a connection to the BMC, verified or pinned, and returns the failure kind when it cannot.
// found is the client connection it is for, which a change of leaf resets alone; the role read has none.
func (s *server) dialUpstream(ctx context.Context, found *conn) (*upstream, string, error) {
	s.mu.Lock()
	broken := s.pinHeld
	s.tried++
	s.mu.Unlock()
	if broken {
		return nil, trace.TLSPin, errPin
	}
	dial := s.p.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	nc, err := dial(ctx, "tcp", s.dialAddr)
	if err != nil {
		return nil, trace.Refused, err
	}
	conf := &tls.Config{ServerName: s.host, RootCAs: s.p.RootCAs, MinVersion: tls.VersionTLS12, Time: s.clk.Now}
	if s.p.InsecureUpstream {
		conf.InsecureSkipVerify, conf.VerifyConnection = true, s.checkPin
	}
	tc := tls.Client(nc, conf)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = nc.Close()
		if errors.Is(err, errPin) {
			s.mu.Lock()
			s.breakPin(found)
			s.mu.Unlock()
			return nil, trace.TLSPin, err
		}
		return nil, trace.TLS, err
	}
	if s.p.InsecureUpstream && !s.pinned(found, tc.ConnectionState()) {
		_ = nc.Close()
		return nil, trace.TLSPin, errPin
	}
	s.mu.Lock()
	s.reached++
	s.mu.Unlock()
	up := &upstream{nc: nc, c: tc, in: newAhead(tc, func() {})}
	up.br = bufio.NewReader(up.in)
	return up, "", nil
}

// checkPin holds the upstream to the certificate it first showed in a handshake that succeeded. The run is
// cut once the handshake has returned, so the handshake's own context does not mask the reason.
func (s *server) checkPin(cs tls.ConnectionState) error {
	sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pin != nil && *s.pin != sum {
		return errPin
	}
	return nil
}

// pinned takes the certificate of a handshake that succeeded as the pin when there is none yet, and says
// whether it is the pin.
func (s *server) pinned(c *conn, cs tls.ConnectionState) bool {
	sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pin == nil {
		s.pin = &sum
	}
	if *s.pin != sum {
		s.breakPin(c)
		return false
	}
	return true
}

// breakPin notes the upstream's certificate changed and cuts every other open connection, whose upstream may
// be the impostor's or the BMC's; found, the one that saw the change, resets its own client. s.mu is held.
func (s *server) breakPin(found *conn) {
	s.pinHeld = true
	for c := range s.conns {
		if c != found {
			c.cancel(errCut)
		}
	}
	if s.roleCancel != nil {
		s.roleCancel(errCut)
	}
}

func (s *server) write(l trace.Line, sides ...*trace.Sidecar) { s.q.push(l, sides...) }

// relayOut is what an answer is written to the client through: its heads, with each Location pointed at the run,
// then its body, counted.
type relayOut struct {
	c         io.Writer
	authority string
	head      bool // what is written is still the answer's head
	// final, when set, is called once, before the final head, the first that is not an interim one, is written.
	final    func()
	rewrites int
	body     int64
	err      error
}

func (w *relayOut) Write(p []byte) (int, error) {
	out := p
	if w.head {
		if w.final != nil && !interim(p) {
			w.final()
			w.final = nil
		}
		out = w.rewrite(p)
	} else {
		w.body += int64(len(p))
	}
	if _, err := w.c.Write(out); err != nil {
		w.err = err
		return 0, err
	}
	return len(p), nil
}

// interim says whether head, an answer's whole head as the relay writes it, is that of a 1xx answer.
func interim(head []byte) bool {
	_, rest, _ := strings.Cut(string(head[:min(len(head), 16)]), " ")
	return strings.HasPrefix(rest, "1")
}

// rewrite is a head with the authority of each absolute Location replaced, the rest as it came.
func (w *relayOut) rewrite(head []byte) []byte {
	lines := strings.Split(string(head), "\r\n")
	for i, line := range lines {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(name, "Location") {
			continue
		}
		value := strings.Trim(rest, " \t")
		if v, ok := rewriteLocation(value, w.authority); ok {
			lines[i] = name + ":" + strings.Replace(rest, value, v, 1)
			w.rewrites++
		}
	}
	return []byte(strings.Join(lines, "\r\n"))
}
