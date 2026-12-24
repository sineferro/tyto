// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"errors"
	"slices"

	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
)

const (
	// systemAddress is the one responder, which every request is for.
	systemAddress = 0x20
	// maxData is the most data of an answer that fits every framing.
	maxData = 247
	// tooLong is the completion code that says so many bytes cannot be returned.
	tooLong = 0xca
)

// entry is a command the engine serves, and the level it needs.
type entry struct {
	level ipmi.Privilege
	run   runner
}

// runner runs a command. The session is nil outside one.
type runner func(c *call, s *session, data []byte) (code uint8, out []byte)

// bytesOf is what a codec wrote, of a value that cannot fail to be written: each caller says why, or builds it of fields whose
// bounds were checked as they came in. If one did fail, nothing would be sent.
func bytesOf(b []byte, _ error) []byte { return b }

// message is the datagram of an answer to a login. Neither step can fail: the fields of each answer are as long as their
// types make them, but for a code, of 32 bytes at most, and the payload they make is far under what a packet holds.
func message(kind uint8, m interface{ MarshalBinary() ([]byte, error) }) []byte {
	return bytesOf(rmcp.Encode(rmcp.Packet{Type: kind, Payload: bytesOf(m.MarshalBinary())}))
}

// route sends a datagram where it is read, and gives the answer, if any. Every datagram that gets none is counted, but
// those that break no rule: a ping that asks for none, a RAKP Message 3 that reports an error, and a request that Config.Came
// does not serve or that a fault left without one, though not for want of its session.
func (c *call) route() []byte {
	e := c.e
	d, err := rmcp.Decode(c.datagram, MaxDatagram)
	switch d := d.(type) {
	case rmcp.Ping:
		if d.Tag == 0xff {
			return nil
		}
		return bytesOf(rmcp.Encode(rmcp.Pong{Tag: d.Tag, Enterprise: rmcp.ASFEnterprise, Entities: rmcp.EntitiesIPMI}))
	case rmcp.Legacy:
		if c.access.Disabled() {
			return c.drop(&e.dropped.Unserved)
		}
		return c.bare(d.Payload, func(b []byte) rmcp.Datagram { return rmcp.Legacy{Payload: b} })
	case rmcp.Packet:
		return c.packet(d)
	case nil:
		if errors.Is(err, ipmi.ErrUnserved) {
			return c.drop(&e.dropped.Unserved)
		}
		return c.drop(&e.dropped.Malformed)
	}
	return c.drop(&e.dropped.Unserved) // a pong
}

func (c *call) packet(p rmcp.Packet) []byte {
	switch {
	case p.SessionID != 0:
		return c.inSession(p)
	case c.access.Disabled():
		return c.drop(&c.e.dropped.Unserved)
	case p.Type == rmcp.PayloadIPMI:
		return c.bare(p.Payload, func(b []byte) rmcp.Datagram { return rmcp.Packet{Payload: b} })
	case p.Type == rmcp.PayloadOpenRequest:
		return c.answerOpen(p.Payload)
	case p.Type == rmcp.PayloadRAKP1:
		return c.answerRAKP1(p.Payload)
	case p.Type == rmcp.PayloadRAKP3:
		return c.answerRAKP3(p.Payload)
	}
	return c.drop(&c.e.dropped.Unserved) // the answers to a login
}

// request reads the message of a request. Where it is not one that the engine answers it gives the count to drop it under.
func (c *call) request(payload []byte) (rmcp.Message, *uint64) {
	m, err := rmcp.ParseMessage(payload)
	switch {
	case err != nil || m.NetFn&1 != 0:
		return m, &c.e.dropped.Malformed
	case m.To != systemAddress:
		return m, &c.e.dropped.Unserved
	}
	return m, nil
}

// bare answers a command outside a session, in the framing that frame gives.
func (c *call) bare(payload []byte, frame func([]byte) rmcp.Datagram) []byte {
	m, wrong := c.request(payload)
	if wrong != nil {
		return c.drop(wrong)
	}
	return c.answer(nil, m, func(b []byte) []byte { return bytesOf(rmcp.Encode(frame(b))) })
}

// answer is what send makes of the answer to a request, which is asked of Config.Came first, or nil for none.
func (c *call) answer(s *session, m rmcp.Message, send func([]byte) []byte) []byte {
	e := c.e
	served, f := true, Fault{}
	if came := e.cfg.came; came != nil {
		c.outside(func() { f, served = came(Command{NetFn: m.NetFn, Number: m.Command}, s != nil) })
	}
	switch {
	case !served:
		return nil
	case f.Kind == FaultExpire:
		e.sessions = slices.DeleteFunc(e.sessions, func(o *session) bool { return o == s })
		return c.lost(s, m, f.Kind)
	case !c.open(s):
		return c.lost(s, m, f.Kind)
	case f.Kind == FaultLatency:
		m.Data = slices.Clone(m.Data)
		ended := e.ended
		c.outside(func() {
			e.cfg.later(f.Delay, func(served bool) []byte { return e.resume(s, m, send, served, ended) })
		})
		return nil
	}
	return c.carry(s, m, f, send)
}

// resume answers a request that a FaultLatency held back, as the session and the channel are now. It is called as Handle is.
func (e *Engine) resume(s *session, m rmcp.Message, send func([]byte) []byte, served bool, ended uint64) []byte {
	access := e.channel()
	e.lock()
	defer e.mu.Unlock()
	c := &call{e: e, now: e.expire(), access: access}
	c.review()
	switch {
	case !served, s == nil && (access.Disabled() || e.ended != ended):
		c.unanswered(s, m, FaultLatency)
		return nil
	case !c.open(s):
		return c.lost(s, m, FaultLatency)
	}
	return c.carry(s, m, Fault{Kind: FaultLatency}, send)
}

// open says whether the session is open still, as none always is.
func (c *call) open(s *session) bool { return s == nil || slices.Contains(c.e.sessions, s) }

// lost drops a request whose session ended before it was carried out. It is told of where a fault applied to it, as that
// fault has counted it.
func (c *call) lost(s *session, m rmcp.Message, kind FaultKind) []byte {
	if kind != "" {
		c.unanswered(s, m, kind)
	}
	return c.drop(&c.e.dropped.Session)
}

// ranOf is what Config.Ran is told of a request as it is now, with no more than the fault that applied to it.
func (c *call) ranOf(s *session, m rmcp.Message, kind FaultKind) Ran {
	r := Ran{Channel: c.e.cfg.channel, Command: Command{NetFn: m.NetFn, Number: m.Command}, Length: len(m.Data), At: c.now,
		Fault: kind}
	if s != nil {
		r.Session, r.Level = s.id, s.level
	}
	return r
}

// report tells Config.Ran of a request.
func (c *call) report(r Ran) {
	if ran := c.e.cfg.ran; ran != nil {
		c.outside(func() { ran(r) })
	}
}

// unanswered tells of a request that a fault left neither carried out nor answered.
func (c *call) unanswered(s *session, m rmcp.Message, kind FaultKind) {
	r := c.ranOf(s, m, kind)
	r.Lost = true
	c.report(r)
}

// carry carries a request out under a fault, the zero Fault for none, and gives its answer. A fault that loses or cuts the
// answer does so after the work. Every answer under a network function of many groups begins with the group that the request
// does, but for one to a request too short to name any.
func (c *call) carry(s *session, m rmcp.Message, f Fault, send func([]byte) []byte) []byte {
	ran := c.ranOf(s, m, f.Kind)
	group, named := ipmitable.GroupOf(m.NetFn, m.Data)
	code, out := f.Code, []byte(nil)
	switch {
	case f.Kind == FaultCode:
	case !named:
		code = c.e.cfg.codes.Length
	default:
		code, out = c.run(s, m)
	}
	if len(group)+len(out) > maxData {
		code, out = tooLong, nil
	}
	if c.silent {
		return c.lost(s, m, f.Kind)
	}
	ran.Code = code
	c.report(ran)
	b := reply(m, code, slices.Concat(group, out))
	if f.Kind == FaultTruncate {
		b = truncated(b, f.Bytes)
	}
	if b = send(b); f.Kind == FaultDrop {
		return nil
	}
	return b
}

// run runs a command, the engine's own or else one of Config.OEM, and gives its answer but for the group.
func (c *call) run(s *session, m rmcp.Message) (uint8, []byte) {
	cmd, ok := c.e.cfg.commands[Command{NetFn: m.NetFn, Number: m.Command}]
	if !ok {
		cmd, ok = c.oem(m)
	}
	if !ok {
		return c.e.cfg.codes.Unserved, nil
	}
	return c.runs(cmd, s, m)
}

// runs runs a command if the session, or the lack of one, may. It lets go of the lock while a Handler runs.
func (c *call) runs(cmd entry, s *session, m rmcp.Message) (uint8, []byte) {
	e := c.e
	if s == nil && cmd.level > 0 || s != nil && cmd.level > s.level {
		return e.cfg.codes.Privilege, nil
	}
	c.needs, c.lun, c.by = cmd.level, m.ToLUN, s
	return cmd.run(c, s, m.Data)
}

// reply is the response to a request, from the address and the logical unit it was sent to, to those it came from. It is of
// the request's own fields and of no more than maxData, which every framing holds.
func reply(m rmcp.Message, code uint8, data []byte) []byte {
	return bytesOf(rmcp.Message{To: m.From, ToLUN: m.FromLUN, From: m.To, FromLUN: m.ToLUN, NetFn: m.NetFn | 1,
		Sequence: m.Sequence, Command: m.Command, Completion: code, Data: data}.MarshalBinary())
}

// truncated is an answer cut after so many bytes of data, or, as it is to come short, before its last one; that of an answer
// with no data is its completion code.
func truncated(b []byte, data int) []byte {
	const head, sum = 7, 1 // of the header and the completion code, and of the checksum
	b = b[:min(head+data, len(b)-sum-1)]
	var left byte
	for _, c := range b[3:] { // past what the header's own checksum is of
		left -= c
	}
	return append(b, left)
}
