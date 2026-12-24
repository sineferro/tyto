// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// The datagrams outside a session, laid out by hand from the specification's tables.
var outside = []struct {
	name string
	wire string
	want Datagram
}{
	{"a ping", "0600ff06 000011be 80 2a 00 00", Ping{Tag: 0x2a}},
	{"a pong of a system that speaks IPMI", "0600ff06 000011be 40 2a 00 10  000011be 00000000 81 00 000000000000",
		Pong{Tag: 0x2a, Enterprise: ASFEnterprise, Entities: EntitiesIPMI}},
	{"a pong with something of an OEM's", "0600ff06 000011be 40 fe 00 10  0001a2b3 01020304 01 20 000000000000",
		Pong{Tag: 0xfe, Enterprise: 0x1a2b3, OEM: 0x01020304, Entities: 0x01, Interactions: 0x20}},
	{"a pong with every bit of its fields set", "0600ff06 000011be 40 00 00 10  ffffffff ffffffff ff ff 000000000000",
		Pong{Enterprise: 0xffffffff, OEM: 0xffffffff, Entities: 0xff, Interactions: 0xff}},
	{"Get Channel Authentication Capabilities in IPMI 1.5 framing",
		"0600ff07 00 00000000 00000000 09  2018c8 81 04 38 0e 04 31", Legacy{Payload: fromHex("2018c8810438 0e0431")}},
	{"Get Channel Cipher Suites in an RMCP+ packet",
		"0600ff07 06 00 00000000 00000000 0a00  2018c8 81 08 54 0e 00 80 95",
		Packet{Type: PayloadIPMI, Payload: fromHex("2018c8810854 0e008095")}},
	{"an Open Session Request", "0600ff07 06 10 00000000 00000000 0100 00", Packet{Type: PayloadOpenRequest, Payload: []byte{0}}},
	{"an Open Session Response", "0600ff07 06 11 00000000 00000000 0100 00",
		Packet{Type: PayloadOpenResponse, Payload: []byte{0}}},
	{"a RAKP Message 1", "0600ff07 06 12 00000000 00000000 0100 00", Packet{Type: PayloadRAKP1, Payload: []byte{0}}},
	{"a RAKP Message 2", "0600ff07 06 13 00000000 00000000 0100 00", Packet{Type: PayloadRAKP2, Payload: []byte{0}}},
	{"a RAKP Message 3", "0600ff07 06 14 00000000 00000000 0100 00", Packet{Type: PayloadRAKP3, Payload: []byte{0}}},
	{"a RAKP Message 4", "0600ff07 06 15 00000000 00000000 0100 00", Packet{Type: PayloadRAKP4, Payload: []byte{0}}},
}

func TestOutsideASession(t *testing.T) {
	for _, c := range outside {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(c.wire)
			d, err := Decode(b, len(b))
			if err != nil || !reflect.DeepEqual(d, c.want) {
				t.Errorf("read %+v, %v, want %+v", d, err, c.want)
			}
			if got, err := Encode(c.want); err != nil || !bytes.Equal(got, b) {
				t.Errorf("wrote %x, %v, want %x", got, err, b)
			}
			_, err = Decode(b, len(b)-1)
			wantRefusal(t, err, ErrTooLong)
			for n := range b {
				if _, err := Decode(b[:n], limit); err == nil {
					t.Errorf("the first %d bytes of %d were read", n, len(b))
				} else {
					wantRefusal(t, err, ipmi.ErrMalformed)
				}
			}
			_, err = Decode(append(slices.Clone(b), 0), limit)
			wantRefusal(t, err, ipmi.ErrMalformed)
		})
	}
}

func TestInASession(t *testing.T) {
	for _, c := range []struct {
		name string
		wire string
		want Packet
	}{
		{"an unprotected message", "0600ff07 06 00 04030201 d4c3b2a1 0300 aabbcc",
			Packet{SessionID: 0x01020304, Sequence: 0xa1b2c3d4, Payload: fromHex("aabbcc")}},
		{"an encrypted console payload", "0600ff07 06 81 04030201 d4c3b2a1 0300 aabbcc",
			Packet{Type: PayloadSOL, SessionID: 0x01020304, Sequence: 0xa1b2c3d4, Encrypted: true, Payload: fromHex("aabbcc")}},
		{"an authenticated message with padding",
			"0600ff07 06 40 04030201 d4c3b2a1 0300 aabbcc  ffffff 03 07 0102030405060708090a0b0c",
			Packet{SessionID: 0x01020304, Sequence: 0xa1b2c3d4, Authenticated: true, Payload: fromHex("aabbcc"),
				Signed: fromHex("06 40 04030201 d4c3b2a1 0300 aabbcc  ffffff 03 07"), Code: fromHex("0102030405060708090a0b0c")}},
		{"a message with both and no padding",
			"0600ff07 06 c0 04030201 d4c3b2a1 0200 aabb  00 07 0102030405060708090a0b0c0d0e0f10",
			Packet{SessionID: 0x01020304, Sequence: 0xa1b2c3d4, Encrypted: true, Authenticated: true, Payload: fromHex("aabb"),
				Signed: fromHex("06 c0 04030201 d4c3b2a1 0200 aabb  00 07"), Code: fromHex("0102030405060708090a0b0c0d0e0f10")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if d, err := Decode(fromHex(c.wire), limit); err != nil || !reflect.DeepEqual(d, Datagram(c.want)) {
				t.Errorf("read %+v, %v, want %+v", d, err, c.want)
			}
		})
	}
}

// What the specification reserves, or says a receiver ignores, does not change what is read.
func TestReservedIgnored(t *testing.T) {
	for _, c := range []struct{ name, wire, set string }{
		{"the RMCP reserved byte", "0600ff06 000011be 80 2a 00 00", "06a5ff06 000011be 80 2a 00 00"},
		{"the RMCP sequence number of a ping", "0600ff06 000011be 80 2a 00 00", "06000006 000011be 80 2a 00 00"},
		{"the RMCP sequence number of a message",
			"0600ff07 06 12 00000000 00000000 0100 00", "06000907 06 12 00000000 00000000 0100 00"},
		{"the reserved bits of the class", "0600ff06 000011be 80 2a 00 00", "0600ff66 000011be 80 2a 00 00"},
		{"the reserved byte of a ping", "0600ff06 000011be 80 2a 00 00", "0600ff06 000011be 80 2a ff 00"},
		{"the reserved bytes of a pong", "0600ff06 000011be 40 2a 00 10  000011be 00000000 81 00 000000000000",
			"0600ff06 000011be 40 2a 00 10  000011be 00000000 81 00 010203040506"},
		{"the enterprise of a pong's header, in the other byte order",
			"0600ff06 000011be 40 2a 00 10  000011be 00000000 81 00 000000000000",
			"0600ff06 be110000 40 2a 00 10  000011be 00000000 81 00 000000000000"},
		{"the enterprise of a pong's header, of no enterprise at all",
			"0600ff06 000011be 40 2a 00 10  0001a2b3 01020304 01 20 000000000000",
			"0600ff06 00000000 40 2a 00 10  0001a2b3 01020304 01 20 000000000000"},
		{"the reserved bits of the IPMI 1.5 authentication type", "0600ff07 00 00000000 00000000 01 00",
			"0600ff07 f0 00000000 00000000 01 00"},
		{"the sequence number of an IPMI 1.5 message",
			"0600ff07 00 00000000 00000000 01 00", "0600ff07 00 01020304 00000000 01 00"},
		{"the reserved bits of the RMCP+ format", "0600ff07 06 12 00000000 00000000 0100 00",
			"0600ff07 a6 12 00000000 00000000 0100 00"},
		{"the sequence number of a packet outside a session", "0600ff07 06 00 00000000 00000000 0100 00",
			"0600ff07 06 00 00000000 01020304 0100 00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			want, err := Decode(fromHex(c.wire), limit)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Decode(fromHex(c.set), limit); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("read %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

func TestDecodeRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		wire string
		want error
	}{
		{"another RMCP version", ".. 00ff06 000011be 80 .. 00 00", ipmi.ErrMalformed},
		{"a class of an OEM's", "0600ff08 000011be 80 .. 00 00", ipmi.ErrUnserved},
		{"a reserved class", "0600ff05 000011be 80 .. 00 00", ipmi.ErrUnserved},
		{"an acknowledgement", "0600..86", ipmi.ErrUnserved},
		{"an acknowledgement of a message", "0600ff87 06 12 00000000 00000000 0100 ..", ipmi.ErrUnserved},

		{"a ping of another enterprise", "0600ff06 000011 .. 80 .. 00 00", ipmi.ErrMalformed},
		{"a ping's enterprise in the other byte order", "0600ff06 be110000 80 .. 00 00", ipmi.ErrMalformed},
		{"another ASF message", "0600ff06 000011be 81 .. 00 00", ipmi.ErrUnserved},
		{"a ping with data", "0600ff06 000011be 80 .. 00 01 ..", ipmi.ErrMalformed},
		{"a ping that claims data it lacks", "0600ff06 000011be 80 .. 00 01", ipmi.ErrMalformed},
		{"a pong a byte short", "0600ff06 000011be 40 .. 00 0f  000011be 00000000 81 00 0000000000", ipmi.ErrMalformed},
		{"a pong a byte long", "0600ff06 000011be 40 .. 00 11  000011be 00000000 81 00 00000000000000", ipmi.ErrMalformed},
		{"a pong longer than its length", "0600ff06 000011be 40 .. 00 0f  000011be 00000000 81 00 000000000000",
			ipmi.ErrMalformed},
		{"a pong of no data", "0600ff06 000011be 40 .. 00 00", ipmi.ErrMalformed},
		{"a pong of another enterprise a byte short", "0600ff06 be110000 40 .. 00 0f  000011be 00000000 81 00 0000000000",
			ipmi.ErrMalformed},

		{"an IPMI 1.5 message with an MD2 code",
			"0600ff07 01 00000000 00000000 ................................ 01 ..", ipmi.ErrUnserved},
		{"an IPMI 1.5 message with an MD5 code",
			"0600ff07 02 00000000 00000000 ................................ 01 ..", ipmi.ErrUnserved},
		{"an IPMI 1.5 message with a password",
			"0600ff07 04 00000000 00000000 ................................ 01 ..", ipmi.ErrUnserved},
		{"a message of an IPMI 1.5 session", "0600ff07 00 01000000 ........ 01 ..", ipmi.ErrUnserved},
		{"an empty IPMI 1.5 message", "0600ff07 00 ........ 00000000 00", ipmi.ErrMalformed},
		{"an IPMI 1.5 length over the bytes there", "0600ff07 00 00000000 00000000 03 ....", ipmi.ErrMalformed},
		{"an IPMI 1.5 length under the bytes there", "0600ff07 00 00000000 00000000 01 ....", ipmi.ErrMalformed},

		{"a payload that names its OEM", "0600ff07 06 02 ....0100 0100 00000000 00000000 0100 00", ipmi.ErrUnserved},
		{"an OEM payload handle", "0600ff07 06 20 00000000 00000000 0100 ..", ipmi.ErrUnserved},
		{"a reserved payload type", "0600ff07 06 16 00000000 00000000 0100 ..", ipmi.ErrUnserved},
		{"a reserved payload type in a session", "0600ff07 06 3f ........ 01000000 0100 ..", ipmi.ErrUnserved},
		{"an encrypted packet outside a session", "0600ff07 06 80 00000000 00000000 0100 ..", ipmi.ErrMalformed},
		{"an authenticated packet outside a session",
			"0600ff07 06 40 00000000 00000000 0200 ....  00 07 0102030405060708090a0b0c", ipmi.ErrMalformed},
		{"a console payload outside a session", "0600ff07 06 01 00000000 00000000 0100 ..", ipmi.ErrMalformed},
		{"an Open Session Request in a session", "0600ff07 06 10 ........ 01000000 0100 ..", ipmi.ErrMalformed},
		{"a RAKP Message 4 in a session", "0600ff07 06 15 ........ 01000000 0100 ..", ipmi.ErrMalformed},
		{"an empty packet", "0600ff07 06 00 00000000 ........ 0000", ipmi.ErrMalformed},
		{"an empty packet in a session", "0600ff07 06 00 ........ 01000000 0000", ipmi.ErrMalformed},
		{"a length over the bytes there", "0600ff07 06 00 00000000 00000000 0300 ....", ipmi.ErrMalformed},
		{"a length in the other byte order", "0600ff07 06 00 00000000 00000000 0001 ..", ipmi.ErrMalformed},
		{"a length under the bytes there", "0600ff07 06 00 ........ 01000000 0100 ....", ipmi.ErrMalformed},

		{"an authenticated packet with no trailer", "0600ff07 06 40 01000000 01000000 0200 ....", ipmi.ErrMalformed},
		{"an authenticated packet cut in its padding", "0600ff07 06 40 ........ 01000000 0300 ...... ffff", ipmi.ErrMalformed},
		{"an authenticated packet cut before its next header", "0600ff07 06 40 ........ 01000000 0300 ...... ffffff03",
			ipmi.ErrMalformed},
		{"integrity padding of another value",
			"0600ff07 06 40 ........ 01000000 0300 ...... ff..ff 03 07 0102030405060708090a0b0c",
			ipmi.ErrMalformed},
		{"a pad length that is not the padding's",
			"0600ff07 06 40 ........ 01000000 0300 ...... ffffff 02 07 0102030405060708090a0b0c",
			ipmi.ErrMalformed},
		{"padding where none is needed",
			"0600ff07 06 40 ........ 01000000 0200 .... ffffffff 04 07 0102030405060708090a0b0c", ipmi.ErrMalformed},
		{"another next header", "0600ff07 06 40 ........ 01000000 0200 .... 00 06 0102030405060708090a0b0c", ipmi.ErrMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusedAlike(t, c.want, func(fill byte) error { return second(Decode(filled(c.wire, fill), limit)) })
		})
	}
	t.Run("a datagram over the limit", func(t *testing.T) {
		wantRefusedAlike(t, ErrTooLong, func(fill byte) error {
			return second(Decode(bytes.Repeat([]byte{fill}, limit+1), limit))
		})
		wantRefusal(t, second(Decode(fromHex("0600ff06 000011be 80 2a 00 00"), 0)), ErrTooLong)
	})
}

// A length field sizes no memory: 100 packets that claim 64 KiB they do not hold take far less than one of that size each.
func TestDecodeAllocates(t *testing.T) {
	b := fromHex("0600ff07 06 00 00000000 00000000 ffff 00")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 100 {
		_, err := Decode(b, limit)
		wantRefusal(t, err, ipmi.ErrMalformed)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 100*0xffff/4 {
		t.Errorf("reading %d bytes allocated %d", 100*len(b), n)
	}
}

// maxUDP is the most that UDP carries over IPv4.
const maxUDP = 65507

func TestEncodeBounds(t *testing.T) {
	for _, c := range []struct {
		name string
		d    Datagram
		size int
	}{
		{"the longest IPMI 1.5 message", Legacy{Payload: make([]byte, 0xff)}, 14 + 0xff},
		{"the longest packet", Packet{Payload: make([]byte, maxUDP-16)}, maxUDP},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := Encode(c.d)
			if err != nil || len(b) != c.size {
				t.Fatalf("wrote %d bytes, %v, want %d", len(b), err, c.size)
			}
			if d, err := Decode(b, len(b)); err != nil || !reflect.DeepEqual(d, c.d) {
				t.Errorf("it does not read back: %v", err)
			}
		})
	}
	for _, c := range []struct {
		name string
		d    Datagram
	}{
		{"nothing", nil},
		{"an IPMI 1.5 message too long for its length", Legacy{Payload: make([]byte, 0x100)}},
		{"an empty IPMI 1.5 message", Legacy{}},
		{"a packet too long for a datagram", Packet{Payload: make([]byte, maxUDP-15)}},
		{"an empty packet", Packet{}},
		{"a packet of a session", Packet{SessionID: 1, Sequence: 1, Payload: []byte{0}}},
		{"a session id and no sequence number", Packet{SessionID: 1, Payload: []byte{0}}},
		{"a sequence number outside a session", Packet{Sequence: 1, Payload: []byte{0}}},
		{"an encrypted packet", Packet{Encrypted: true, Payload: []byte{0}}},
		{"an authenticated packet", Packet{Authenticated: true, Payload: []byte{0}}},
		{"a packet that says what a code covers", Packet{Signed: []byte{0}, Payload: []byte{0}}},
		{"a packet with a code", Packet{Code: []byte{0}, Payload: []byte{0}}},
		{"a console payload", Packet{Type: PayloadSOL, Payload: []byte{0}}},
		{"a payload type not served", Packet{Type: 0x02, Payload: []byte{0}}},
		{"a payload type that sets the encrypted bit", Packet{Type: 0x80, Payload: []byte{0}}},
	} {
		t.Run("not "+c.name, func(t *testing.T) {
			wantRefusedAlike(t, ipmi.ErrValue, func(fill byte) error {
				switch d := c.d.(type) {
				case Legacy:
					d.Payload = bytes.Repeat([]byte{fill}, len(d.Payload))
					return second(Encode(d))
				case Packet:
					d.Payload = bytes.Repeat([]byte{fill}, len(d.Payload))
					return second(Encode(d))
				}
				return second(Encode(c.d))
			})
		})
	}
}
