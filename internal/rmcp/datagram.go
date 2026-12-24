// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"encoding/binary"

	"github.com/sineferro/tyto/internal/ipmi"
)

// Datagram is what one RMCP datagram carries: a Ping, a Pong, a Legacy or a Packet.
type Datagram interface{ datagram() }

// Ping is an ASF Presence Ping. A tag of FFh asks for no answer.
type Ping struct{ Tag uint8 }

// Pong is an ASF Presence Pong, the answer to the Ping of the same tag.
type Pong struct {
	Tag uint8
	// Enterprise is the IANA number that defines OEM: ASFEnterprise where there is nothing of an OEM's to tell.
	Enterprise, OEM uint32
	// Entities and Interactions are the bits of the fields of those names. EntitiesIPMI says that IPMI is supported.
	Entities, Interactions uint8
}

// ASFEnterprise is the IANA enterprise number of ASF.
const ASFEnterprise = 4542

// EntitiesIPMI is the supported entities of a system that speaks IPMI: IPMI itself, and version 1.0 of ASF.
const EntitiesIPMI = 0x81

// Legacy is an IPMI message in IPMI 1.5 framing, outside a session and with no authentication.
type Legacy struct{ Payload []byte }

// Packet is an RMCP+ packet. Outside a session it has no session id, no sequence number and no protection.
type Packet struct {
	Type                uint8
	SessionID, Sequence uint32
	// Payload is the payload. One that was read is as it was on the wire, and a Cipher opens it.
	Payload []byte

	// The rest say how a packet that was read is protected. A writer leaves them unset, since a Cipher protects a packet
	// as its suite says, and a packet with any of them set is not written.
	Encrypted, Authenticated bool
	// Signed and Code are of an authenticated packet: what its authentication code covers, which runs from the session
	// header to the last byte before the code, and the code.
	Signed, Code []byte
}

// The payload types served. A session carries PayloadIPMI and PayloadSOL; every type but PayloadSOL travels outside one.
const (
	PayloadIPMI         uint8 = 0x00
	PayloadSOL          uint8 = 0x01
	PayloadOpenRequest  uint8 = 0x10
	PayloadOpenResponse uint8 = 0x11
	PayloadRAKP1        uint8 = 0x12
	PayloadRAKP2        uint8 = 0x13
	PayloadRAKP3        uint8 = 0x14
	PayloadRAKP4        uint8 = 0x15
)

func (Ping) datagram()   {}
func (Pong) datagram()   {}
func (Legacy) datagram() {}
func (Packet) datagram() {}

const (
	rmcpVersion = 0x06
	classASF    = 0x06
	classIPMI   = 0x07
	// formatRMCPPlus is the authentication type of a session header that says the packet is RMCP+.
	formatRMCPPlus = 0x06

	asfPing = 0x80
	asfPong = 0x40

	rmcpSize    = 4
	headerSize  = 12 // of an RMCP+ packet after the RMCP header: format, type, session id, sequence, length
	nextHeader  = 0x07
	maxDatagram = 65507
)

// Decode reads a datagram of at most limit bytes. What it returns may share b's memory.
//
// The RMCP sequence number is ignored, since an IPMI message asks for no RMCP acknowledgement, and so is the session
// sequence number of a packet outside a session. The length of an authentication code is left to the Cipher, which knows
// the algorithm.
func Decode(b []byte, limit int) (Datagram, error) {
	if len(b) > limit {
		return nil, ErrTooLong
	}
	if len(b) < rmcpSize {
		return nil, malformed("short RMCP header")
	}
	if b[0] != rmcpVersion {
		return nil, malformed("RMCP version")
	}
	if b[3]&0x80 != 0 {
		return nil, unserved("RMCP acknowledgement")
	}
	body := b[rmcpSize:]
	switch b[3] & 0x1f {
	case classASF:
		return decodeASF(body)
	case classIPMI:
		if len(body) == 0 {
			return nil, malformed("short session header")
		}
		if body[0]&0x0f == formatRMCPPlus {
			return decodePacket(body)
		}
		return decodeLegacy(body)
	}
	return nil, unserved("RMCP class")
}

func decodeASF(b []byte) (Datagram, error) {
	const header = 8 // enterprise, type, tag, reserved, data length
	if len(b) < header || len(b)-header != int(b[7]) {
		return nil, malformed("ASF length")
	}
	// Some firmware writes another enterprise number in a pong's header, which says nothing a console needs.
	if b[4] != asfPong && binary.BigEndian.Uint32(b) != ASFEnterprise {
		return nil, malformed("ASF enterprise")
	}
	tag, data := b[5], b[header:]
	switch b[4] {
	case asfPing:
		if len(data) != 0 {
			return nil, malformed("ping length")
		}
		return Ping{Tag: tag}, nil
	case asfPong:
		if len(data) != 16 {
			return nil, malformed("pong length")
		}
		return Pong{Tag: tag, Enterprise: binary.BigEndian.Uint32(data), OEM: binary.BigEndian.Uint32(data[4:]),
			Entities: data[8], Interactions: data[9]}, nil
	}
	return nil, unserved("ASF message type")
}

// decodeLegacy reads the IPMI 1.5 header of a message outside a session: format, sequence, session id, length.
func decodeLegacy(b []byte) (Datagram, error) {
	if b[0]&0x0f != 0 {
		return nil, unserved("IPMI 1.5 authentication")
	}
	if len(b) < 10 {
		return nil, malformed("short IPMI 1.5 header")
	}
	if binary.LittleEndian.Uint32(b[5:]) != 0 {
		return nil, unserved("IPMI 1.5 session")
	}
	if payload := b[10:]; len(payload) != 0 && len(payload) == int(b[9]) {
		return Legacy{Payload: payload}, nil
	}
	return nil, malformed("payload length")
}

func decodePacket(b []byte) (Datagram, error) {
	if len(b) < headerSize {
		return nil, malformed("short RMCP+ header")
	}
	p := Packet{
		Type:          b[1] & 0x3f,
		Encrypted:     b[1]&0x80 != 0,
		Authenticated: b[1]&0x40 != 0,
		SessionID:     binary.LittleEndian.Uint32(b[2:]),
		Sequence:      binary.LittleEndian.Uint32(b[6:]),
	}
	if !served(p.Type) {
		return nil, unserved("payload type")
	}
	if p.SessionID == 0 {
		p.Sequence = 0
		if p.Encrypted || p.Authenticated {
			return nil, malformed("protection outside a session")
		}
	}
	if !inPlace(p) {
		return nil, malformed("payload type out of place")
	}
	n, rest := int(binary.LittleEndian.Uint16(b[10:])), b[headerSize:]
	if n == 0 || n > len(rest) || n < len(rest) && !p.Authenticated {
		return nil, malformed("payload length")
	}
	p.Payload = rest[:n]
	if p.Authenticated {
		trailer := integrityTrailer(n)
		if !bytes.HasPrefix(rest[n:], trailer) {
			return nil, malformed("integrity padding")
		}
		end := headerSize + n + len(trailer)
		p.Signed, p.Code = b[:end], b[end:]
	}
	return p, nil
}

func served(payloadType uint8) bool {
	return payloadType <= PayloadSOL || PayloadOpenRequest <= payloadType && payloadType <= PayloadRAKP4
}

// inPlace reports whether the packet is of a type that its place, in a session or outside one, allows.
func inPlace(p Packet) bool {
	return p.Type == PayloadIPMI || (p.SessionID != 0) == (p.Type == PayloadSOL)
}

// integrityTrailer is what follows an authenticated payload of n bytes ahead of its code: pad bytes that bring the
// packet to a multiple of four with the pad length and next header, and those two.
func integrityTrailer(n int) []byte {
	pad := -(headerSize + n + 2) & 3
	return append(bytes.Repeat([]byte{0xff}, pad), byte(pad), nextHeader)
}

// appendPacket writes the packet as it is, with its payload as given and no code.
func appendPacket(b []byte, p Packet) []byte {
	kind := p.Type
	if p.Encrypted {
		kind |= 0x80
	}
	if p.Authenticated {
		kind |= 0x40
	}
	b = append(b, rmcpVersion, 0, 0xff, classIPMI, formatRMCPPlus, kind)
	b = binary.LittleEndian.AppendUint32(b, p.SessionID)
	b = binary.LittleEndian.AppendUint32(b, p.Sequence)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(p.Payload)&0xffff))
	return append(b, p.Payload...)
}

// Encode writes a datagram that belongs to no session, of no more than the 65507 bytes that UDP carries over IPv4. A packet
// of a session is written by its Cipher.
func Encode(d Datagram) ([]byte, error) {
	// The enterprise number that follows the RMCP header is ASFEnterprise.
	asf := func(kind, tag, length byte) []byte {
		return []byte{rmcpVersion, 0, 0xff, classASF, 0, 0, 0x11, 0xbe, kind, tag, 0, length}
	}
	switch d := d.(type) {
	case Ping:
		return asf(asfPing, d.Tag, 0), nil
	case Pong:
		b := asf(asfPong, d.Tag, 16)
		b = binary.BigEndian.AppendUint32(b, d.Enterprise)
		b = binary.BigEndian.AppendUint32(b, d.OEM)
		return append(b, d.Entities, d.Interactions, 0, 0, 0, 0, 0, 0), nil
	case Legacy:
		if len(d.Payload) == 0 || len(d.Payload) > 0xff {
			return nil, ipmi.ErrValue
		}
		b := append([]byte{rmcpVersion, 0, 0xff, classIPMI}, make([]byte, 9)...)
		return append(append(b, byte(len(d.Payload)&0xff)), d.Payload...), nil
	case Packet:
		if d.SessionID != 0 || d.Sequence != 0 || d.Encrypted || d.Authenticated || len(d.Signed)+len(d.Code) != 0 ||
			!served(d.Type) || !inPlace(d) || len(d.Payload) == 0 || rmcpSize+headerSize+len(d.Payload) > maxDatagram {
			return nil, ipmi.ErrValue
		}
		return appendPacket(nil, d), nil
	}
	return nil, ipmi.ErrValue
}
