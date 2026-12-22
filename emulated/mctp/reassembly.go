// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"bytes"
	"errors"
	"slices"
	"time"
)

const (
	// MaxMessage is the most bytes of a message, its type byte with them, and MaxPackets the most packets that carry one.
	MaxMessage = 2048
	MaxPackets = 40

	// unit is the payload of a packet this side sends, the transport's baseline.
	unit       = 64
	assemblies = 2
	idle       = time.Second
)

var (
	// ErrNoStart is a middle or last packet of no message under way.
	ErrNoStart = errors.New("mctp: a packet continues no message")
	// ErrSequence is a packet out of sequence.
	ErrSequence = errors.New("mctp: a packet is out of sequence")
	// ErrRestart is a first packet for a message already under way; the older one is dropped.
	ErrRestart = errors.New("mctp: a message was begun again")
	// ErrIdle is a message that waited a second for its next packet.
	ErrIdle = errors.New("mctp: a message was left unfinished")
	// ErrBusy is a first packet while as many messages as are kept are under way.
	ErrBusy = errors.New("mctp: too many messages at once")
	// ErrPacketSize is a packet with no payload, or a last packet longer than the first.
	ErrPacketSize = errors.New("mctp: a packet has a size out of place")
	// ErrTooLong is a message over MaxMessage.
	ErrTooLong = errors.New("mctp: a message is over the bound")
	// ErrTooMany is a message of more than MaxPackets.
	ErrTooMany = errors.New("mctp: a message has too many packets")
	// ErrIntegrity is a message that carries an integrity check, which neither kind of message here does.
	ErrIntegrity = errors.New("mctp: a message asks for an integrity check")
)

// Message is one message: who it is from and to, its tag, its type and what follows the type byte.
type Message struct {
	Src             uint8
	SrcEID, DestEID uint8
	TagOwner        bool
	Tag             uint8
	Type            uint8
	Body            []byte
}

// Packets is the message cut into packets of the baseline size, numbered from 0.
func (m Message) Packets() ([]Packet, error) {
	if 1+len(m.Body) > MaxMessage {
		return nil, ErrTooLong
	}
	whole := append([]byte{m.Type & 0x7f}, m.Body...)
	var out []Packet
	for seq := uint8(0); len(whole) > 0; seq = (seq + 1) & 3 {
		n := min(len(whole), unit)
		out = append(out, Packet{DestEID: m.DestEID, SrcEID: m.SrcEID, SOM: len(out) == 0, EOM: n == len(whole), Seq: seq,
			TagOwner: m.TagOwner, Tag: m.Tag, Payload: whole[:n]})
		whole = whole[n:]
	}
	return out, nil
}

// key tells one message under way from another: the source's EID and the tag with its owner, and the source's address where it
// has no EID.
type key struct {
	eid, addr, tag uint8
	owner          bool
}

type assembly struct {
	key     key
	msg     Message
	data    []byte
	first   int
	packets int
	seq     uint8
	last    time.Time
}

// Reassembler puts packets together into messages, at most two at once. Its zero value is ready. It is not safe for concurrent
// use.
type Reassembler struct{ open []*assembly }

// Add takes a frame that arrived at now, and gives the message it completes. An error names what was dropped, the frame or a
// message under way, and may name more than one (errors.Is finds each); a message can be completed beside it.
func (r *Reassembler) Add(f Frame, now time.Time) (Message, bool, error) {
	var drops []error
	kept := r.open[:0]
	for _, a := range r.open {
		if now.Sub(a.last) >= idle {
			drops = append(drops, ErrIdle)
			continue
		}
		kept = append(kept, a)
	}
	clear(r.open[len(kept):])
	r.open = kept
	m, done, err := r.add(f, now)
	return m, done, errors.Join(append(drops, err)...)
}

func (r *Reassembler) add(f Frame, now time.Time) (Message, bool, error) {
	p := f.Packet
	k := key{eid: p.SrcEID, tag: p.Tag, owner: p.TagOwner}
	if p.SrcEID == 0 {
		k.addr = f.Src
	}
	at := -1
	for i, a := range r.open {
		if a.key == k {
			at = i
		}
	}
	if p.SOM {
		var restart error
		if at >= 0 {
			r.drop(at)
			restart = ErrRestart
		}
		m, done, err := r.begin(k, f, now)
		return m, done, errors.Join(restart, err)
	}
	if at < 0 {
		return Message{}, false, ErrNoStart
	}
	a := r.open[at]
	switch {
	case p.Seq != a.seq:
		r.drop(at)
		return Message{}, false, ErrSequence
	case len(p.Payload) == 0 || len(p.Payload) > a.first:
		r.drop(at)
		return Message{}, false, ErrPacketSize
	case len(a.data)+len(p.Payload) > MaxMessage:
		r.drop(at)
		return Message{}, false, ErrTooLong
	case a.packets == MaxPackets:
		r.drop(at)
		return Message{}, false, ErrTooMany
	}
	a.data = append(a.data, p.Payload...)
	a.packets++
	a.seq = (a.seq + 1) & 3
	a.last = now
	if !p.EOM {
		return Message{}, false, nil
	}
	r.drop(at)
	a.msg.Body = a.data[1:]
	return a.msg, true, nil
}

func (r *Reassembler) begin(k key, f Frame, now time.Time) (Message, bool, error) {
	p := f.Packet
	switch {
	case len(p.Payload) == 0:
		return Message{}, false, ErrPacketSize
	case p.Payload[0]&0x80 != 0:
		return Message{}, false, ErrIntegrity
	}
	msg := Message{Src: f.Src, SrcEID: p.SrcEID, DestEID: p.DestEID, TagOwner: p.TagOwner, Tag: p.Tag, Type: p.Payload[0]}
	if p.EOM {
		msg.Body = bytes.Clone(p.Payload[1:])
		return msg, true, nil
	}
	if len(r.open) == assemblies {
		return Message{}, false, ErrBusy
	}
	r.open = append(r.open, &assembly{key: k, msg: msg, data: bytes.Clone(p.Payload), first: len(p.Payload), packets: 1,
		seq: (p.Seq + 1) & 3, last: now})
	return Message{}, false, nil
}

func (r *Reassembler) drop(at int) { r.open = slices.Delete(r.open, at, at+1) }

// held is the messages under way and the bytes they hold.
func (r *Reassembler) held() (n, size int) {
	for _, a := range r.open {
		size += len(a.data)
	}
	return len(r.open), size
}
