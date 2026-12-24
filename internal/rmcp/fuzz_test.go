// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// wantKnown checks that err is exactly one of the package's refusals, in fixed words.
func wantKnown(t *testing.T, err error) {
	t.Helper()
	n := 0
	for _, r := range refusals {
		if errors.Is(err, r) {
			n++
		}
	}
	if n != 1 || !fixedWords(err) {
		t.Fatalf("error %q is %d of the package's refusals", err, n)
	}
}

// masked is b with the bits of mask, from the offset at, set as in want.
func masked(b []byte, at int, mask, want byte) {
	if at < len(b) {
		b[at] = b[at]&^mask | want
	}
}

// normal is a datagram with everything that a reader ignores as a writer leaves it.
func normal(b []byte) []byte {
	b = slices.Clone(b)
	masked(b, 1, 0xff, 0)
	masked(b, 2, 0xff, 0xff)
	masked(b, 3, 0x60, 0)
	if b[3] == 0x06 {
		if len(b) > 8 && b[8] == 0x40 { // a pong's enterprise, which a reader takes in any form
			copy(b[4:8], []byte{0, 0, 0x11, 0xbe})
		}
		masked(b, 10, 0xff, 0)
		for i := 22; i < 28; i++ {
			masked(b, i, 0xff, 0)
		}
		return b
	}
	masked(b, 4, 0xf0, 0)
	sequence, id := 5, 9
	if b[4] == 0x06 {
		sequence, id = 10, 6
	}
	if bytes.Equal(b[id:id+4], make([]byte, 4)) {
		copy(b[sequence:], make([]byte, 4))
	}
	return b
}

// FuzzDecode reads any bytes as a datagram. What is read is written again as it was but for what a reader ignores, and
// what a session's cipher opens it seals again to the same bytes, and opens once.
func FuzzDecode(f *testing.F) {
	for _, c := range outside {
		f.Add(fromHex(c.wire))
	}
	for _, e := range goIPMIExchanges(f) {
		if e.User != "" && len(e.BMCKey) == 0 {
			f.Add([]byte(e.Setup[3]))
			f.Add([]byte(e.Packets[0].Datagram))
			f.Add([]byte(e.Packets[3].Datagram))
		}
	}
	f.Add(fromHex("0600ff06 be110000 80 2a 00 00"))
	f.Add(fromHex("0600ff06 be110000 40 2a 00 10  000011be 00000000 81 00 000000000000"))
	e := login(f, 3)
	f.Add(forged(e, Packet{SessionID: e.ConsoleID, Sequence: 1, Encrypted: true, Authenticated: true,
		Payload: encrypted(e, iv1, wholePadded(sample))}))
	f.Add(fromHex("0600ff07 02 00000000 00000000 000102030405060708090a0b0c0d0e0f 01 00"))
	f.Add(fromHex("0600ff07 06 02 a2b30100 0100 00000000 00000000 0100 00"))
	f.Add(fromHex("0600ff07 06 00 00000000 00000000 ffff 00"))
	f.Add(fromHex("0600ff07 06 c0 01000000 01000000 0300 000000 ffffff 02 07 0102030405060708090a0b0c"))
	f.Add(make([]byte, limit+1))
	ciphers := []Cipher{}
	for _, id := range []uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17} {
		ciphers = append(ciphers, login(f, id).cipher(f))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		before := slices.Clone(b)
		d, err := Decode(b, limit)
		if errors.Is(err, ErrTooLong) != (len(b) > limit) {
			t.Fatalf("%d bytes under a limit of %d: %v", len(b), limit, err)
		}
		if err != nil {
			if d != nil {
				t.Fatalf("read %+v beside %v", d, err)
			}
			wantKnown(t, err)
			return
		}
		p, ok := d.(Packet)
		if !ok || p.SessionID == 0 {
			again, err := Encode(d)
			if err != nil || !bytes.Equal(again, normal(b)) {
				t.Fatalf("%x is written again as %x, %v", b, again, err)
			}
			if d2, err := Decode(again, limit); err != nil || !reflect.DeepEqual(d2, d) {
				t.Fatalf("%x reads as %+v, then %+v, %v", b, d, d2, err)
			}
			return
		}
		for _, c := range ciphers {
			var w Window
			payload, err := c.Open(p, &w)
			if err != nil {
				wantKnown(t, err)
				continue
			}
			var iv [16]byte
			if p.Encrypted {
				iv = [16]byte(p.Payload)
			}
			again, err := c.Seal(Packet{Type: p.Type, SessionID: p.SessionID, Sequence: p.Sequence, Payload: payload}, iv)
			// A whole block of padding is sealed again as none.
			padded := p.Encrypted && len(payload)%16 == 15 && len(normal(b)) == len(again)+16
			if err != nil || !padded && !bytes.Equal(again, normal(b)) {
				t.Fatalf("%x is sealed again as %x, %v", b, again, err)
			}
			wantRefusal(t, second(c.Open(p, &w)), ErrSequence)
		}
		if !bytes.Equal(b, before) {
			t.Fatal("the datagram changed")
		}
	})
}

// FuzzSealOpen seals any payload under any suite to the bytes that the tests' own code makes of it, and its datagram opens to
// the payload again.
func FuzzSealOpen(f *testing.F) {
	for _, id := range slices.Sorted(maps.Keys(suites)) {
		f.Add(id, false, uint32(1), uint32(1), []byte(random1), sample)
		f.Add(id, true, uint32(0xffffffff), uint32(0xffffffff), []byte{}, []byte{0})
	}
	f.Add(uint8(3), false, uint32(1), uint32(0), []byte{}, sample)
	f.Add(uint8(3), false, uint32(0), uint32(1), []byte{}, sample)
	f.Add(uint8(3), false, uint32(1), uint32(1), []byte{}, []byte{})
	ciphers, logins := map[uint8]Cipher{}, map[uint8]exchange{}
	for id := range suites {
		logins[id] = login(f, id)
		ciphers[id] = logins[id].cipher(f)
	}
	f.Fuzz(func(t *testing.T, id uint8, console bool, to, sequence uint32, random, payload []byte) {
		c, ok := ciphers[id]
		if !ok || len(payload) > limit {
			return
		}
		p := Packet{SessionID: to, Sequence: sequence, Payload: payload}
		if console {
			p.Type = PayloadSOL
		}
		var iv [16]byte
		copy(iv[:], random)
		before := slices.Clone(payload)
		b, err := c.Seal(p, iv)
		if to == 0 || sequence == 0 || len(payload) == 0 {
			wantRefusal(t, err, ipmi.ErrValue)
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		// The same packet as the tests' own code writes it.
		same := p
		same.Encrypted = suites[id].Confidentiality != ipmi.ConfidentialityNone
		same.Authenticated = suites[id].Integrity != ipmi.IntegrityNone
		if same.Encrypted {
			plain := slices.Clone(payload)
			n := byte(15 - len(payload)%16)
			for i := range n {
				plain = append(plain, i+1)
			}
			same.Payload = encrypted(logins[id], iv, append(plain, n))
		}
		if want := forged(logins[id], same); !bytes.Equal(b, want) {
			t.Fatalf("sealed %x, want %x", b, want)
		}
		if same.Encrypted && len(payload)%16 == 15 {
			same.Payload = encrypted(logins[id], iv, wholePadded(payload))
			padded := forged(logins[id], same)
			d, err := Decode(padded, len(padded))
			if err != nil {
				t.Fatal(err)
			}
			if back, err := c.Open(d.(Packet), new(Window)); err != nil || !bytes.Equal(back, payload) {
				t.Fatalf("opened with a whole block of padding %x, %v, want %x", back, err, payload)
			}
		}
		d, err := Decode(b, len(b))
		if err != nil {
			t.Fatal(err)
		}
		got, ok := d.(Packet)
		if !ok || got.Type != p.Type || got.SessionID != to || got.Sequence != sequence {
			t.Fatalf("read %+v, want type %#x of session %#x, number %d", d, p.Type, to, sequence)
		}
		if opened, err := c.Open(got, new(Window)); err != nil || !bytes.Equal(opened, payload) {
			t.Fatalf("opened %x, %v, want %x", opened, err, payload)
		}
		if !bytes.Equal(payload, before) {
			t.Fatal("the payload changed")
		}
	})
}

// wholePadded is payload, which with its pad length fills its last block, padded with a whole block more.
func wholePadded(payload []byte) []byte {
	return append(slices.Clone(payload), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 16)
}

// normalSetup is a session setup message with everything that a reader ignores as a writer leaves it.
func normalSetup(kind uint8, b []byte) []byte {
	b = slices.Clone(b)
	proposals := func(at int) {
		for ; at+8 <= len(b); at += 8 {
			b[at+1], b[at+2], b[at+5], b[at+6], b[at+7] = 0, 0, 0, 0, 0
			b[at+4] &= 0x3f
			if b[at+3] == 0 {
				b[at+4] = 0
			}
		}
	}
	switch kind {
	case PayloadOpenRequest:
		masked(b, 1, 0xf0, 0)
		b[2], b[3] = 0, 0
		proposals(8)
	case PayloadOpenResponse:
		masked(b, 2, 0xf0, 0)
		b[3] = 0
		if b[1] != 0 {
			b[2] = 0
		}
		proposals(12)
	case PayloadRAKP1:
		b[1], b[2], b[3], b[25], b[26] = 0, 0, 0, 0, 0
	default:
		b[2], b[3] = 0, 0
	}
	if kind != PayloadOpenRequest && kind != PayloadRAKP1 && b[1] != 0 {
		b = b[:8]
	}
	return b
}

// FuzzSetup reads any bytes as a message that opens a session. What is read is written again as it was but for what a
// reader ignores.
func FuzzSetup(f *testing.F) {
	for _, c := range setupMessages {
		f.Add(c.kind, fromHex(c.wire))
	}
	f.Add(PayloadRAKP1, append(fromHex("5b 000000 d4c3b2a1 "+random1+" 14 0000 11"), make([]byte, 17)...))
	f.Add(PayloadRAKP2, fromHex("5b 00 0000 04030201 "+random2+guid))
	f.Add(PayloadRAKP3, fromHex("5c 0f 0000 d4c3b2a1 "+code20))
	f.Add(PayloadOpenRequest, fromHex("5a f4 a5a5 04030201  00a5a500 c1a5a5a5  01a5a508 41a5a5a5  02a5a508 81a5a5a5"))
	f.Fuzz(func(t *testing.T, kind uint8, b []byte) {
		if kind < PayloadOpenRequest || kind > PayloadRAKP4 {
			return
		}
		m, err := parsed(kind, b)
		if err != nil {
			wantKnown(t, err)
			return
		}
		again, err := m.MarshalBinary()
		if err != nil || !bytes.Equal(again, normalSetup(kind, b)) {
			t.Fatalf("%x is written again as %x, %v", b, again, err)
		}
		if m2, err := parsed(kind, again); err != nil || !sameMessage(m2, m) {
			t.Fatalf("%x reads as %+v, then %+v, %v", b, m, m2, err)
		}
	})
}

// FuzzMessage reads any bytes as an IPMI message, which has nothing that a reader ignores.
func FuzzMessage(f *testing.F) {
	for _, c := range messages {
		f.Add(fromHex(c.wire))
	}
	f.Add(fromHex("811c63 20 04 38 a4"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := ParseMessage(b)
		if err != nil {
			wantKnown(t, err)
			return
		}
		if again, err := m.MarshalBinary(); err != nil || !bytes.Equal(again, b) {
			t.Fatalf("%x is written again as %x, %v", b, again, err)
		}
	})
}
