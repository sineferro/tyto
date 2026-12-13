// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"

	"github.com/sineferro/tyto/internal/wire"
)

type conn struct {
	id   int
	raw  net.Conn
	tls  *tls.Conn
	gone chan struct{} // closed when reading stops, which a client that hangs up causes
}

// reply is one thing to write, in request order: a 100 Continue as much as an answer.
type reply struct {
	method string
	a      answer
	last   bool // the connection closes after it
}

func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		id, ok := s.register(c)
		if !ok {
			// Closing, the listener is closed too and the next Accept ends the loop.
			c.Close()
			continue
		}
		s.wg.Add(1)
		go s.serve(id, c)
	}
}

// register numbers the connection from 1 in accept order, unless the server is closing or the
// connection would pass a bound.
func (s *Server) register(c net.Conn) (id int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, false
	}
	if len(s.conns) >= s.lim.conns || len(s.events) >= s.lim.events {
		s.overflow = true
		return 0, false
	}
	s.connSeq++
	s.conns[c] = struct{}{}
	s.logEvent(ConnEvent{ConnID: s.connSeq, Kind: EventOpen})
	return s.connSeq, true
}

func (s *Server) serve(id int, raw net.Conn) {
	defer s.wg.Done()
	by := s.run(id, raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, raw)
	if s.closed { // Close ended it, even when the client hung up as Close ran
		by = SideStub
	}
	s.logEvent(ConnEvent{ConnID: id, Kind: EventClose, By: by})
}

// run serves the connection until it ends, and says which side ended it.
func (s *Server) run(id int, raw net.Conn) Side {
	for _, r := range s.script.Connections {
		if r.Ordinal == id {
			return inflict(raw, r.Fault)
		}
	}
	var presented *tls.Certificate
	conf := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// A resumed session skips GetCertificate, and with it the record of what was presented.
		SessionTicketsDisabled: true,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			presented = s.certificate()
			return presented, nil
		},
	}
	c := &conn{id: id, raw: raw, tls: tls.Server(raw, conf), gone: make(chan struct{})}
	if err := c.tls.Handshake(); err != nil {
		raw.Close()
		return handshakeSide(err)
	}
	sum := sha256.Sum256(presented.Certificate[0])
	sni := c.tls.ConnectionState().ServerName
	s.mu.Lock()
	s.logEvent(ConnEvent{ConnID: id, Kind: EventHandshake, SNI: sni, Fingerprint: hex.EncodeToString(sum[:])})
	s.mu.Unlock()
	q := &replyQueue{more: make(chan struct{}, 1)}
	// Reading runs beside writing and never waits on it, so a client hanging up ends any wait.
	go func() {
		defer close(c.gone)
		defer q.end()
		s.read(c, q)
	}()
	by := s.write(c, q)
	c.tls.Close()
	<-c.gone
	return by
}

// handshakeSide says who ended a failed handshake: the client, by hanging up or sending an
// alert, or else the stub, refusing what the client offered.
func handshakeSide(err error) Side {
	var op *net.OpError
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, &op) && op.Op == "remote error" {
		return SideClient
	}
	return SideStub
}

type replyQueue struct {
	mu      sync.Mutex
	replies []reply
	ended   bool          // reading has stopped
	more    chan struct{} // holds a token while there is news for the writer
}

func (q *replyQueue) put(r reply) {
	q.mu.Lock()
	q.replies = append(q.replies, r)
	q.mu.Unlock()
	q.nudge()
}

func (q *replyQueue) end() {
	q.mu.Lock()
	q.ended = true
	q.mu.Unlock()
	q.nudge()
}

func (q *replyQueue) nudge() {
	select {
	case q.more <- struct{}{}:
	default:
	}
}

// next returns the next reply, waiting for one, or false once reading has stopped and none is left.
func (q *replyQueue) next() (reply, bool) {
	for {
		q.mu.Lock()
		if len(q.replies) > 0 {
			r := q.replies[0]
			q.replies = q.replies[1:]
			q.mu.Unlock()
			return r, true
		}
		ended := q.ended
		q.mu.Unlock()
		if ended {
			return reply{}, false
		}
		<-q.more
	}
}

// inflict plays a connection fault in place of the TLS handshake. A fault that waits ends when
// the client does.
func inflict(raw net.Conn, f ConnFault) Side {
	if f == ConnReset {
		reset(raw)
		return SideStub
	}
	defer raw.Close()
	if f != ConnSilent {
		// On TCP, reading the hello first keeps the close from turning the reply into a reset; on Pipes no
		// close does.
		if _, err := raw.Read(make([]byte, 4096)); err != nil {
			return SideClient
		}
	}
	switch f {
	case ConnTLSAlert:
		if _, err := raw.Write(handshakeFailure); err != nil {
			return SideClient
		}
		return SideStub
	case ConnCloseInHandshake:
		return SideStub
	case ConnTLSFail:
		if _, err := io.WriteString(raw, "HTTP/1.1 400 Bad Request\r\n\r\n"); err != nil {
			return SideClient
		}
	}
	_, _ = io.Copy(io.Discard, raw) // silent, or waiting for the client to give up
	return SideClient
}

// handshakeFailure is a TLS 1.2 alert record: fatal, handshake_failure.
var handshakeFailure = []byte{21, 3, 3, 0, 2, 2, 40}

// write sends the replies in order until the connection ends, and says which side ended it.
func (s *Server) write(c *conn, q *replyQueue) Side {
	silent := false // after a hang the connection still reads and logs, but never answers
	for {
		r, ok := q.next()
		if !ok {
			return SideClient
		}
		if silent = silent || r.a.fault == FaultHang; silent {
			continue
		}
		if by := s.send(c, r.method, r.a); by != "" {
			return by
		}
		if r.last {
			return SideStub
		}
	}
}

// reset closes raw with a TCP reset. It acts on the TCP connection itself: closing the TLS
// wrapper would send a close_notify alert first.
func reset(raw net.Conn) {
	_ = raw.(interface{ SetLinger(sec int) error }).SetLinger(0)
	raw.Close()
}

// read logs and resolves each request in turn, handing its replies to the writer. After the last,
// it reads on only to see the client hang up.
func (s *Server) read(c *conn, q *replyQueue) {
	br := bufio.NewReader(c.tls)
	hangup := func() { _, _ = io.Copy(io.Discard, br) }
	for {
		req, err := wire.ReadRequest(br)
		if errors.Is(err, wire.ErrMalformed) {
			s.logMalformed(c, req)
			q.put(reply{a: answer{resp: plain(400)}, last: true}) // the rest of the stream is unframed
			hangup()
			return
		}
		if err != nil {
			return
		}
		rt := s.admit(c.id, req)
		if rt.idx < 0 {
			q.put(reply{method: req.Method, a: answer{resp: rt.own}, last: true})
			hangup()
			return
		}
		if hasToken(req.Headers, "Expect", "100-continue") {
			q.put(reply{method: req.Method, a: answer{resp: &wire.Response{Status: 100, Reason: "Continue"}}})
		}
		body, ok := s.receive(rt, req.Body)
		if !ok {
			return
		}
		last := closesAfter(req)
		q.put(reply{method: req.Method, a: s.resolve(req, rt, body), last: last})
		if last {
			hangup()
			return
		}
	}
}

// receive reads the request body while logging its progress, so a test sees bytes arrive while the
// client is still sending. It returns the body only when the route needs it, and false when the
// body was cut short, after logging what arrived.
func (s *Server) receive(rt route, body io.Reader) ([]byte, bool) {
	var keep bytes.Buffer
	over := false // the body passed the bound on what is kept
	sum := sha256.New()
	buf := make([]byte, 32<<10)
	var err error
	for err == nil {
		var n int
		n, err = body.Read(buf)
		if n == 0 {
			continue
		}
		sum.Write(buf[:n])
		if rt.wantsBody && !over {
			if keep.Len()+n > s.lim.createBody {
				over = true
				keep.Reset()
			} else {
				keep.Write(buf[:n])
			}
		}
		s.mu.Lock()
		e := &s.log[rt.idx]
		if e.FirstByte.IsZero() {
			e.FirstByte = s.clk.Now()
		}
		e.BodyLen += n
		s.logChanged()
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.log[rt.idx].BodySHA256 = hex.EncodeToString(sum.Sum(nil))
	s.logChanged()
	s.mu.Unlock()
	if over {
		return nil, err == io.EOF // the session service refuses an empty body as unauthorised
	}
	return keep.Bytes(), err == io.EOF
}

// closesAfter applies HTTP's keep-alive rules: 1.1 keeps the connection unless asked to close, 1.0
// closes it unless asked to keep it.
func closesAfter(req *wire.Request) bool {
	if hasToken(req.Headers, "Connection", "close") {
		return true
	}
	return req.Proto == "HTTP/1.0" && !hasToken(req.Headers, "Connection", "keep-alive")
}

func (s *Server) logMalformed(c *conn, req *wire.Request) {
	e := Entry{ConnID: c.id, Arrived: s.clk.Now(), BodySHA256: hex.EncodeToString(sha256.New().Sum(nil))}
	if req != nil {
		e.Method, e.Target, e.Headers = req.Method, req.Target, req.Headers
	}
	s.mu.Lock()
	if !s.logRoom(e.Method, e.Target, e.Headers) {
		s.mu.Unlock()
		return
	}
	s.log = append(s.log, e)
	s.logChanged()
	s.mu.Unlock()
}
