// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"bytes"
	"time"

	"github.com/sineferro/tyto/internal/wire"
)

// send writes the answer to c. It returns the side that ended the connection, or "" when the
// connection may serve another request.
func (s *Server) send(c *conn, method string, a answer) Side {
	switch {
	case a.script != nil:
		return s.play(c, a.script, a.fault)
	case a.raw != nil:
		return s.playRaw(c, a.raw)
	case a.fault == FaultReset:
		reset(c.raw)
		return SideStub
	}
	if !s.wait(c, a.hold) {
		return SideClient
	}
	write := wire.WriteResponse
	if method == "HEAD" {
		write = wire.WriteHead
	}
	if write(c.tls, a.resp) != nil {
		return SideClient // the client has gone
	}
	return ""
}

// play sends a scripted response with its timing: the delay once before the status line, the body
// in trickled pieces, then the body again every repeat. Each wait arms exactly one timer, which is
// what a test's BlockUntil counts.
func (s *Server) play(c *conn, r *Respond, fault Fault) Side {
	if !s.wait(c, r.Delay) {
		return SideClient
	}
	resp := &wire.Response{Status: r.Status, Reason: r.Reason, Headers: r.Headers, Body: r.Body}
	switch fault {
	case FaultResetMidBody:
		resp.Body = r.Body[:len(r.Body)/2]
		_ = wire.WriteResponse(c.tls, resp) // the stub cuts it short either way, so the side is the stub's
		reset(c.raw)
		return SideStub
	case FaultCloseAfterHeaders:
		_ = wire.WriteHead(c.tls, resp)
		return SideStub
	case FaultCloseInHead, FaultHangInHead:
		var head bytes.Buffer
		if wire.WriteHead(&head, resp) == nil {
			_, _ = c.tls.Write(bytes.TrimSuffix(head.Bytes(), []byte("\r\n")))
		}
		if fault == FaultCloseInHead {
			return SideStub
		}
		select {
		case <-s.done:
			return SideStub
		case <-c.gone:
			return SideClient
		}
	}
	var rest []byte
	t := r.Trickle
	if t != nil && len(r.Body) > t.Bytes {
		resp.Body, rest = r.Body[:t.Bytes], r.Body[t.Bytes:]
	}
	if wire.WriteResponse(c.tls, resp) != nil {
		return SideClient
	}
	for len(rest) > 0 {
		n := min(t.Bytes, len(rest))
		if !s.wait(c, t.Every) || s.writeBody(c, rest[:n]) != nil {
			return SideClient
		}
		rest = rest[n:]
	}
	for r.Repeat > 0 {
		if !s.wait(c, r.Repeat) || s.writeBody(c, r.Body) != nil {
			return SideClient
		}
	}
	if _, framed := headerValue(r.Headers, "Content-Length"); framed && !hasToken(r.Headers, "Connection", "close") {
		return ""
	}
	return SideStub
}

func (s *Server) playRaw(c *conn, r *Raw) Side {
	if s.writeBody(c, r.Bytes) != nil {
		return SideClient
	}
	switch r.End {
	case RawKeep:
		return ""
	case RawReset:
		reset(c.raw)
	case RawHang:
		select {
		case <-s.done:
		case <-c.gone:
			return SideClient
		}
	case RawEndless:
		// Pieces of a few KiB, so a client reading a head of a byte at a time does not take a record each.
		piece := bytes.Repeat(r.Bytes, 1+4096/len(r.Bytes))
		for {
			if s.writeBody(c, piece) != nil {
				return SideClient
			}
		}
	}
	return SideStub
}

func (s *Server) writeBody(c *conn, b []byte) error {
	_, err := c.tls.Write(b)
	return err
}

// wait holds for d on the injected clock, and reports false if Close or the client ended it.
func (s *Server) wait(c *conn, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := s.clk.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return true
	case <-s.done:
		return false
	case <-c.gone:
		return false
	}
}
