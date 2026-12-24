// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"encoding"
	"fmt"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// Whole sessions agree, byte for byte and in both directions, with an implementation that shares no code with this one:
// what it wrote is read and opened here, and what is written here from the same inputs is what it wrote.
func TestIndependentImplementation(t *testing.T) {
	seen := map[uint8]int{}
	for _, e := range goIPMIExchanges(t) {
		seen[e.Suite]++
		t.Run(fmt.Sprintf("suite %d user %q", e.Suite, e.User), func(t *testing.T) { agrees(t, e) })
	}
	for id := range suites {
		if seen[id] != 3 {
			t.Errorf("%d exchanges under suite %d, want one key, two keys and none", seen[id], id)
		}
	}
}

func agrees(t *testing.T, e exchange) {
	if s, ok := ipmi.LookupSuite(e.Suite); !ok || s != e.suite() {
		t.Errorf("suite %d is %+v, %v, want %+v", e.Suite, s, ok, e.suite())
	}
	h, user, bmc := e.handshake(), mustKey(t, e.Password), mustKey(t, e.BMCKey)
	s, tag := h.Suite, uint8(0x5a)
	codeFrom := func(code []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	code2, code3 := codeFrom(h.RAKP2Code(user)), codeFrom(h.RAKP3Code(user))
	code4 := codeFrom(h.RAKP4Code(user, bmc))
	for i, want := range []encoding.BinaryMarshaler{
		OpenRequest{Tag: tag, Privilege: h.Role.Privilege(), ConsoleID: e.ConsoleID,
			Authentication: []ipmi.Authentication{s.Authentication}, Integrity: []ipmi.Integrity{s.Integrity},
			Confidentiality: []ipmi.Confidentiality{s.Confidentiality}},
		OpenResponse{Tag: tag, Privilege: h.Role.Privilege(), ConsoleID: e.ConsoleID, SystemID: e.SystemID,
			Authentication: s.Authentication, Integrity: s.Integrity, Confidentiality: s.Confidentiality},
		RAKP1{Tag: tag + 1, SystemID: e.SystemID, ConsoleRandom: h.ConsoleRandom, Role: h.Role, User: e.User},
		RAKP2{Tag: tag + 1, ConsoleID: e.ConsoleID, SystemRandom: h.SystemRandom, SystemGUID: h.SystemGUID, Code: code2},
		RAKP3{Tag: tag + 2, SystemID: e.SystemID, Code: code3},
		RAKP4{Tag: tag + 2, ConsoleID: e.ConsoleID, Code: code4},
	} {
		kind := PayloadOpenRequest + uint8(i)
		payload, err := want.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		if b, err := Encode(Packet{Type: kind, Payload: payload}); err != nil || !bytes.Equal(b, e.Setup[i]) {
			t.Errorf("message %#x is %x, %v, want %x", kind, b, err, e.Setup[i])
		}
		d, err := Decode(e.Setup[i], limit)
		if p, ok := d.(Packet); err != nil || !ok || p.Type != kind {
			t.Errorf("message %#x read as %+v, %v", kind, d, err)
		} else if m, err := parsed(kind, p.Payload); err != nil || !sameMessage(m, want) {
			t.Errorf("message %#x read as %+v, %v, want %+v", kind, m, err, want)
		}
	}

	c := e.cipher(t)
	var toSystem, toConsole Window
	for i, p := range e.Packets {
		to, w := e.ConsoleID, &toConsole
		if p.FromConsole {
			to, w = e.SystemID, &toSystem
		}
		sealed, err := c.Seal(Packet{Type: p.Type, SessionID: to, Sequence: p.Sequence, Payload: p.Payload}, [16]byte(p.IV))
		if err != nil || !bytes.Equal(sealed, p.Datagram) {
			t.Errorf("packet %d is sealed as %x, %v, want %x", i, sealed, err, p.Datagram)
		}
		d, err := Decode(p.Datagram, limit)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		got := d.(Packet)
		if got.Type != p.Type || got.SessionID != to || got.Sequence != p.Sequence {
			t.Errorf("packet %d read as type %#x of session %#x, number %d", i, got.Type, got.SessionID, got.Sequence)
		}
		if s.Integrity != ipmi.IntegrityNone {
			other := h
			other.ConsoleRandom[0] ^= 1
			wrong, err := other.Cipher(user, bmc)
			if err != nil {
				t.Fatal(err)
			}
			wantRefusal(t, second(wrong.Open(got, w)), ErrIntegrity)
		}
		if payload, err := c.Open(got, w); err != nil || !bytes.Equal(payload, p.Payload) {
			t.Errorf("packet %d opened as %x, %v, want %x", i, payload, err, p.Payload)
		}
		if p.Type != PayloadIPMI {
			continue
		}
		if m, err := ParseMessage(p.Payload); err != nil {
			t.Errorf("packet %d: %v", i, err)
		} else if b, err := m.MarshalBinary(); err != nil || !bytes.Equal(b, p.Payload) {
			t.Errorf("packet %d's message is written as %x, %v, want %x", i, b, err, p.Payload)
		}
	}
}
