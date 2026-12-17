// SPDX-License-Identifier: BSD-3-Clause

package ipmiclient

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/sineferro/tyto/internal/ipmi"
)

// ErrDeactivated is that the server told of the end of a serial over LAN payload.
var ErrDeactivated = errors.New("ipmiclient: serial over LAN deactivated")

const (
	activatePayload   = 0x48
	deactivatePayload = 0x49
)

// solPayload names the one instance of serial over LAN, as the payload commands do.
var solPayload = []byte{ipmi.PayloadSOL, 1}

// SOL is a serial over LAN payload that a session activated. What comes of it during another call of the client waits for
// Next.
type SOL struct {
	// Sequence is the number of the last packet sent that is to be acknowledged. A test sets it to send another.
	Sequence uint8
	// Inbound and Outbound are the most bytes of a payload to the server and from it, and Port the server's, as it told.
	Inbound, Outbound, Port uint16

	s     *Session
	came  []ipmi.SOL
	heard uint8 // the number of the last output taken, 0 before any
}

// Activate activates serial over LAN in the session, protected as the session is. What a server answers that is no answer to it
// is refused with ErrAnswer.
func (s *Session) Activate(ctx context.Context) (*SOL, error) {
	const protected = 0xc0
	// What comes before the answer is of the payload already.
	p := &SOL{s: s}
	before := s.c.sol[s.console]
	s.c.sol[s.console] = p
	m, err := s.Command(ctx, netFnApp, activatePayload, append(solPayload, protected, 0, 0, 0)...)
	if err == nil && (len(m.Data) != 12 || m.Data[0]&1 != 0) {
		err = ErrAnswer
	}
	if err != nil {
		if delete(s.c.sol, s.console); before != nil {
			s.c.sol[s.console] = before
		}
		return nil, err
	}
	p.Inbound, p.Outbound = binary.LittleEndian.Uint16(m.Data[4:]), binary.LittleEndian.Uint16(m.Data[6:])
	p.Port = binary.LittleEndian.Uint16(m.Data[8:])
	return p, nil
}

// Deactivate deactivates it.
func (p *SOL) Deactivate(ctx context.Context) error {
	_, err := p.s.Command(ctx, netFnApp, deactivatePayload, append(solPayload, 0, 0, 0, 0)...)
	return err
}

// Send sends a packet as it is, through Client.Outgoing.
func (p *SOL) Send(ctx context.Context, m ipmi.SOL) error {
	b, err := m.MarshalBinary()
	if err != nil {
		return err
	}
	if b, err = p.s.Seal(ipmi.PayloadSOL, b); err != nil {
		return err
	}
	out := [][]byte{b}
	if f := p.s.c.Outgoing; f != nil {
		out = f(b)
	}
	for _, b := range out {
		if err := p.s.c.write(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// Next is the next packet that comes, as it came. Where the client has a fence it is one that has come already, or else
// ErrSilent.
func (p *SOL) Next(ctx context.Context) (ipmi.SOL, error) {
	return p.next(ctx, func(ipmi.SOL) bool { return true })
}

// next is the first packet that take takes. The others stay.
func (p *SOL) next(ctx context.Context, take func(ipmi.SOL) bool) (ipmi.SOL, error) {
	c := p.s.c
	w := wait{timer: c.clock.NewTimer(c.Wait)}
	defer w.timer.Stop()
	if c.Fence {
		if err := c.fence(ctx, &w); err != nil {
			return ipmi.SOL{}, err
		}
	}
	for seen := 0; ; {
		for ; seen < len(p.came); seen++ {
			if m := p.came[seen]; take(m) {
				p.came = slices.Delete(p.came, seen, seen+1)
				return m, nil
			}
		}
		if c.Fence {
			return ipmi.SOL{}, ErrSilent
		}
		if _, err := c.gather(ctx, &w); err != nil {
			return ipmi.SOL{}, err
		}
	}
}

// Type sends the characters in one packet of the next number, and gives the packet that answers it, which says how many the
// server took.
func (p *SOL) Type(ctx context.Context, text string) (ipmi.SOL, error) {
	p.Sequence = p.Sequence%15 + 1
	if err := p.Send(ctx, ipmi.SOL{Sequence: p.Sequence, Data: []byte(text)}); err != nil {
		return ipmi.SOL{}, err
	}
	return p.next(ctx, func(m ipmi.SOL) bool { return m.Acked == p.Sequence })
}

// Read gives the next output that comes, which it acknowledges. A packet that came again it acknowledges again, and takes no
// output from it. It fails with ErrDeactivated once the server tells of that.
func (p *SOL) Read(ctx context.Context) (string, error) {
	for {
		m, err := p.next(ctx, func(m ipmi.SOL) bool { return m.Sequence != 0 || m.Status&ipmi.SOLDeactivating != 0 })
		if err != nil {
			return "", err
		}
		if m.Status&ipmi.SOLDeactivating != 0 {
			return "", ErrDeactivated
		}
		again := m.Sequence == p.heard
		p.heard = m.Sequence
		//nolint:gosec // a packet has no more characters than its length says
		if err := p.Send(ctx, ipmi.SOL{Acked: m.Sequence, Accepted: uint8(len(m.Data))}); err != nil {
			return "", err
		}
		if !again {
			return string(m.Data), nil
		}
	}
}

// fence sends a ping and sets aside what comes before its pong.
func (c *Client) fence(ctx context.Context, w *wait) error {
	ping := ipmi.Ping{Tag: c.tag()}
	b, err := ipmi.Encode(ping)
	if err != nil {
		return err
	}
	if err := c.write(ctx, b); err != nil {
		return err
	}
	for {
		d, err := c.gather(ctx, w)
		if err != nil {
			return err
		}
		if p, ok := d.(ipmi.Pong); ok && p.Tag == ping.Tag {
			return nil
		}
	}
}

// gather gives the next datagram that comes, nil for one of serial over LAN, which it sets aside.
func (c *Client) gather(ctx context.Context, w *wait) (ipmi.Datagram, error) {
	b, err := c.next(ctx, w)
	if err != nil {
		return nil, err
	}
	d, err := ipmi.Decode(b, len(b))
	if err != nil {
		return nil, err
	}
	if serial, err := c.aside(d); serial || err != nil {
		return nil, err
	}
	return d, nil
}

// aside keeps a packet of a payload that a session activated for its Next, and says whether d is one.
func (c *Client) aside(d ipmi.Datagram) (bool, error) {
	packet, ok := d.(ipmi.Packet)
	if !ok || packet.Type != ipmi.PayloadSOL || c.sol[packet.SessionID] == nil {
		return false, nil
	}
	p := c.sol[packet.SessionID]
	b, err := p.s.cipher.Open(packet, &p.s.window)
	if err != nil {
		return true, err
	}
	m, err := ipmi.ParseSOL(b)
	if err != nil {
		return true, err
	}
	p.came = append(p.came, m)
	return true, nil
}
