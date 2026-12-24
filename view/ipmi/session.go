// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"errors"
	"net/netip"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

// session is an open session. Everything of it is its own: its keys, its window of the console's sequence numbers, and the
// numbers it answers with.
type session struct {
	id, console  uint32 // the system's and the console's
	handle       uint8  // which of the places there are it takes
	user         string
	userID       uint8
	level, limit ipmi.Privilege
	from         netip.AddrPort // of the console's last packet, which may move
	last         time.Time      // of that packet
	cipher       rmcp.Cipher
	window       rmcp.Window
	answered     uint32 // the last sequence number it answered with
	standing     func() ipmi.Privilege
}

func (e *Engine) sessionOf(id uint32) *session {
	for _, s := range e.sessions {
		if s.id == id {
			return s
		}
	}
	return nil
}

// inSession answers a command of a session. The packet is judged before anything of the session moves.
func (c *call) inSession(p rmcp.Packet) []byte {
	e := c.e
	if p.Type == rmcp.PayloadSOL && e.cfg.sol == nil {
		return c.drop(&e.dropped.Unserved)
	}
	s := e.sessionOf(p.SessionID)
	if s == nil {
		return c.drop(&e.dropped.Session)
	}
	payload, err := s.cipher.Open(p, &s.window)
	switch {
	case errors.Is(err, rmcp.ErrSequence):
		return c.drop(&e.dropped.Sequence)
	case errors.Is(err, rmcp.ErrProtection), errors.Is(err, rmcp.ErrIntegrity):
		return c.drop(&e.dropped.Integrity)
	case err != nil:
		return c.drop(&e.dropped.Malformed)
	}
	// The packet is the console's own, so it keeps the session open and moves it, whatever the message in it is.
	s.last, s.from = c.now, c.from
	if p.Type == rmcp.PayloadSOL {
		return c.serial(s, payload)
	}
	m, wrong := c.request(payload)
	if wrong != nil {
		return c.drop(wrong)
	}
	return c.answer(s, m, func(b []byte) []byte { return e.seal(s, rmcp.PayloadIPMI, b) })
}

// seal is the packet that carries a payload to the console of the session. It works for a session that has ended since, and
// does not fail: the console's id was checked as the setup began, and the number is never zero.
func (e *Engine) seal(s *session, kind uint8, payload []byte) []byte {
	s.answered = max(1, s.answered+1) // zero is no sequence number
	p := rmcp.Packet{Type: kind, SessionID: s.console, Sequence: s.answered, Payload: payload}
	return bytesOf(s.cipher.Seal(p, e.rand.block()))
}

// freeHandle is the lowest place that no session has.
func (e *Engine) freeHandle() uint8 {
	for h := uint8(1); ; h++ {
		if e.handleOf(h) == nil {
			return h
		}
	}
}

func (e *Engine) handleOf(h uint8) *session {
	for _, s := range e.sessions {
		if s.handle == h {
			return s
		}
	}
	return nil
}
