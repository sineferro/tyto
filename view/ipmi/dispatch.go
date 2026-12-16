// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"errors"

	"github.com/sineferro/tyto/internal/ipmi"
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
	return bytesOf(ipmi.Encode(ipmi.Packet{Type: kind, Payload: bytesOf(m.MarshalBinary())}))
}

// route sends a datagram where it is read, and gives the answer, if any. Every datagram that gets none is counted, but
// two: a ping that asks for none, and a RAKP Message 3 that reports an error.
func (c *call) route() []byte {
	e := c.e
	d, err := ipmi.Decode(c.datagram, MaxDatagram)
	switch d := d.(type) {
	case ipmi.Ping:
		if d.Tag == 0xff {
			return nil
		}
		return bytesOf(ipmi.Encode(ipmi.Pong{Tag: d.Tag, Enterprise: ipmi.ASFEnterprise, Entities: ipmi.EntitiesIPMI}))
	case ipmi.Legacy:
		if c.access.Disabled() {
			return c.drop(&e.dropped.Unserved)
		}
		return c.bare(d.Payload, func(b []byte) ipmi.Datagram { return ipmi.Legacy{Payload: b} })
	case ipmi.Packet:
		return c.packet(d)
	case nil:
		if errors.Is(err, ipmi.ErrUnserved) {
			return c.drop(&e.dropped.Unserved)
		}
		return c.drop(&e.dropped.Malformed)
	}
	return c.drop(&e.dropped.Unserved) // a pong
}

func (c *call) packet(p ipmi.Packet) []byte {
	switch {
	case p.SessionID != 0:
		return c.inSession(p)
	case c.access.Disabled():
		return c.drop(&c.e.dropped.Unserved)
	case p.Type == ipmi.PayloadIPMI:
		return c.bare(p.Payload, func(b []byte) ipmi.Datagram { return ipmi.Packet{Payload: b} })
	case p.Type == ipmi.PayloadOpenRequest:
		return c.answerOpen(p.Payload)
	case p.Type == ipmi.PayloadRAKP1:
		return c.answerRAKP1(p.Payload)
	case p.Type == ipmi.PayloadRAKP3:
		return c.answerRAKP3(p.Payload)
	}
	return c.drop(&c.e.dropped.Unserved) // the answers to a login
}

// request reads the message of a request. Where it is not one that the engine answers it gives the count to drop it under.
func (c *call) request(payload []byte) (ipmi.Message, *uint64) {
	m, err := ipmi.ParseMessage(payload)
	switch {
	case err != nil || m.NetFn&1 != 0:
		return m, &c.e.dropped.Malformed
	case m.To != systemAddress:
		return m, &c.e.dropped.Unserved
	}
	return m, nil
}

// bare answers a command outside a session, in the framing that frame gives.
func (c *call) bare(payload []byte, frame func([]byte) ipmi.Datagram) []byte {
	m, wrong := c.request(payload)
	if wrong != nil {
		return c.drop(wrong)
	}
	code, data, _ := c.execute(nil, m) // which is answered, as no session of it ends
	return bytesOf(ipmi.Encode(frame(reply(m, code, data))))
}

// execute is the answer to a command, which it tells Config.Ran of, or false for none.
func (c *call) execute(s *session, m ipmi.Message) (uint8, []byte, bool) {
	ran := Ran{Channel: c.e.cfg.channel, Command: Command{NetFn: m.NetFn, Number: m.Command}, Length: len(m.Data), At: c.now}
	if s != nil {
		ran.Session, ran.Level = s.id, s.level
	}
	code, out := c.run(s, m)
	if c.silent {
		return 0, nil, false
	}
	if tell := c.e.cfg.ran; tell != nil {
		ran.Code = code
		c.outside(func() { tell(ran) })
	}
	return code, out, true
}

// run runs a command if the session, or the lack of one, may. It lets go of the lock while a Handler runs.
func (c *call) run(s *session, m ipmi.Message) (uint8, []byte) {
	e := c.e
	cmd, ok := e.cfg.commands[Command{NetFn: m.NetFn, Number: m.Command}]
	if !ok {
		return e.cfg.codes.Unserved, nil
	}
	if s == nil && cmd.level > 0 || s != nil && cmd.level > s.level {
		return e.cfg.codes.Privilege, nil
	}
	c.needs = cmd.level
	code, out := cmd.run(c, s, m.Data)
	if len(out) > maxData {
		return tooLong, nil
	}
	return code, out
}

// reply is the response to a request, from the address and the logical unit it was sent to, to those it came from. It is of
// the request's own fields and of no more than maxData, which every framing holds.
func reply(m ipmi.Message, code uint8, data []byte) []byte {
	return bytesOf(ipmi.Message{To: m.From, ToLUN: m.FromLUN, From: m.To, FromLUN: m.ToLUN, NetFn: m.NetFn | 1,
		Sequence: m.Sequence, Command: m.Command, Completion: code, Data: data}.MarshalBinary())
}
