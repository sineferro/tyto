// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
)

// Status is a status code of the RMCP+ and RAKP messages.
type Status uint8

// The status codes.
const (
	StatusOK                       Status = 0x00
	StatusNoResources              Status = 0x01
	StatusInvalidSessionID         Status = 0x02
	StatusInvalidPayloadType       Status = 0x03
	StatusInvalidAuthentication    Status = 0x04
	StatusInvalidIntegrity         Status = 0x05
	StatusNoMatchingAuthentication Status = 0x06
	StatusNoMatchingIntegrity      Status = 0x07
	StatusInactiveSessionID        Status = 0x08
	StatusInvalidRole              Status = 0x09
	StatusUnauthorizedRole         Status = 0x0a
	StatusNoResourcesAtRole        Status = 0x0b
	StatusInvalidNameLength        Status = 0x0c
	StatusUnauthorizedName         Status = 0x0d
	StatusUnauthorizedGUID         Status = 0x0e
	StatusInvalidCheckValue        Status = 0x0f
	StatusInvalidConfidentiality   Status = 0x10
	StatusNoSuiteMatch             Status = 0x11
	StatusIllegalParameter         Status = 0x12
)

// Privilege is a privilege level. Zero asks an Open Session Request for the highest its algorithms are offered at.
type Privilege uint8

// The privilege levels.
const (
	PrivilegeCallback      Privilege = 0x01
	PrivilegeUser          Privilege = 0x02
	PrivilegeOperator      Privilege = 0x03
	PrivilegeAdministrator Privilege = 0x04
	PrivilegeOEM           Privilege = 0x05
)

// Role is the whole byte of RAKP Message 1 that asks for a privilege level. It is kept as it came, reserved bits
// included, because the authentication codes cover it.
type Role uint8

// Privilege is the level asked for.
func (r Role) Privilege() Privilege { return Privilege(r & 0x0f) }

// NameOnly reports whether the user is looked up by name alone, and not by name and privilege level.
func (r Role) NameOnly() bool { return r&0x10 != 0 }

// OpenRequest is the RMCP+ Open Session Request.
type OpenRequest struct {
	Tag       uint8
	Privilege Privilege
	ConsoleID uint32
	// The algorithms proposed of each kind. With none, the managed system picks.
	Authentication  []Authentication
	Integrity       []Integrity
	Confidentiality []Confidentiality
}

// ParseOpenRequest reads the payload of a PayloadOpenRequest.
func ParseOpenRequest(b []byte) (OpenRequest, error) {
	if len(b) < 8 {
		return OpenRequest{}, malformed("short request")
	}
	m := OpenRequest{Tag: b[0], Privilege: Privilege(b[1] & 0x0f), ConsoleID: binary.LittleEndian.Uint32(b[4:])}
	rest := b[8:]
	var err error
	if m.Authentication, rest, err = parseProposals[Authentication](rest, payloadAuthentication); err != nil {
		return OpenRequest{}, err
	}
	if m.Integrity, rest, err = parseProposals[Integrity](rest, payloadIntegrity); err != nil {
		return OpenRequest{}, err
	}
	if m.Confidentiality, rest, err = parseProposals[Confidentiality](rest, payloadConfidentiality); err != nil {
		return OpenRequest{}, err
	}
	if len(rest) != 0 {
		return OpenRequest{}, malformed("bytes after the proposals")
	}
	return m, nil
}

// The kinds of algorithm payload, which tell the three apart in a proposal.
const (
	payloadAuthentication = iota
	payloadIntegrity
	payloadConfidentiality
)

const (
	maxName    = 16
	algoRecord = 8 // the bytes of an algorithm payload: kind, reserved, length, algorithm, reserved
)

// parseProposals reads the proposals of one kind from the start of b. A proposal that names no algorithm leaves the choice
// to the managed system, and then it is the only one.
func parseProposals[A ~uint8](b []byte, kind byte) (all []A, rest []byte, err error) {
	n, open := 0, false
	for ; len(b) >= algoRecord && b[0] == kind; n++ {
		switch {
		case open || n > 0 && b[3] == 0:
			return nil, nil, malformed("open proposal beside another")
		case b[3] == 0:
			open = true
		case b[3] == algoRecord:
			all = append(all, A(b[4]&0x3f))
		default:
			return nil, nil, malformed("proposal length")
		}
		b = b[algoRecord:]
	}
	if n == 0 {
		return nil, nil, malformed("missing proposal")
	}
	return all, b, nil
}

func appendProposals[A ~uint8](b []byte, kind byte, all []A) ([]byte, error) {
	if len(all) == 0 {
		return append(b, kind, 0, 0, 0, 0, 0, 0, 0), nil
	}
	for _, a := range all {
		if a > 0x3f {
			return nil, ErrValue
		}
		b = append(b, kind, 0, 0, algoRecord, byte(a), 0, 0, 0)
	}
	return b, nil
}

// MarshalBinary writes the payload.
func (m OpenRequest) MarshalBinary() ([]byte, error) {
	if m.Privilege > 0x0f {
		return nil, ErrValue
	}
	b := binary.LittleEndian.AppendUint32([]byte{m.Tag, byte(m.Privilege), 0, 0}, m.ConsoleID)
	b, err := appendProposals(b, payloadAuthentication, m.Authentication)
	if err != nil {
		return nil, err
	}
	if b, err = appendProposals(b, payloadIntegrity, m.Integrity); err != nil {
		return nil, err
	}
	return appendProposals(b, payloadConfidentiality, m.Confidentiality)
}

// OpenResponse is the RMCP+ Open Session Response. With a Status other than StatusOK it carries the tag, the status and
// ConsoleID alone.
type OpenResponse struct {
	Tag                 uint8
	Status              Status
	Privilege           Privilege
	ConsoleID, SystemID uint32
	Authentication      Authentication
	Integrity           Integrity
	Confidentiality     Confidentiality
}

// ParseOpenResponse reads the payload of a PayloadOpenResponse. What follows the fields of an error status is ignored, since
// some managed systems send a whole body beside one.
func ParseOpenResponse(b []byte) (OpenResponse, error) {
	if len(b) < 8 {
		return OpenResponse{}, malformed("short response")
	}
	m := OpenResponse{Tag: b[0], Status: Status(b[1]), ConsoleID: binary.LittleEndian.Uint32(b[4:])}
	if m.Status != StatusOK {
		return m, nil
	}
	const length = 8 + 4 + 3*algoRecord
	if len(b) != length || b[12] != payloadAuthentication || b[20] != payloadIntegrity || b[28] != payloadConfidentiality ||
		b[15] != algoRecord || b[23] != algoRecord || b[31] != algoRecord {
		return OpenResponse{}, malformed("response algorithms")
	}
	m.Privilege, m.SystemID = Privilege(b[2]&0x0f), binary.LittleEndian.Uint32(b[8:])
	if m.SystemID == 0 {
		return OpenResponse{}, malformed("null session id")
	}
	m.Authentication = Authentication(b[16] & 0x3f)
	m.Integrity = Integrity(b[24] & 0x3f)
	m.Confidentiality = Confidentiality(b[32] & 0x3f)
	return m, nil
}

// head is the start that every RAKP message and the Open Session Response share: tag, status, reserved, and a session id.
func head(tag uint8, s Status, id uint32) []byte {
	return binary.LittleEndian.AppendUint32([]byte{tag, byte(s), 0, 0}, id)
}

// MarshalBinary writes the payload.
func (m OpenResponse) MarshalBinary() ([]byte, error) {
	if m.Status != StatusOK {
		return head(m.Tag, m.Status, m.ConsoleID), nil
	}
	if m.SystemID == 0 || m.Privilege > 0x0f || m.Authentication > 0x3f || m.Integrity > 0x3f || m.Confidentiality > 0x3f {
		return nil, ErrValue
	}
	b := head(m.Tag, m.Status, m.ConsoleID)
	b[2] = byte(m.Privilege)
	b = binary.LittleEndian.AppendUint32(b, m.SystemID)
	b = append(b, payloadAuthentication, 0, 0, algoRecord, byte(m.Authentication), 0, 0, 0)
	b = append(b, payloadIntegrity, 0, 0, algoRecord, byte(m.Integrity), 0, 0, 0)
	return append(b, payloadConfidentiality, 0, 0, algoRecord, byte(m.Confidentiality), 0, 0, 0), nil
}

// RAKP1 is RAKP Message 1.
type RAKP1 struct {
	Tag           uint8
	SystemID      uint32
	ConsoleRandom [16]byte
	Role          Role
	User          string
}

// ParseRAKP1 reads the payload of a PayloadRAKP1. One whose user name is over 16 bytes, is followed by more than its stated
// length, or holds a null, as a name padded out to its length does, is returned without the name beside ErrNameLength, so
// that it can be answered with StatusInvalidNameLength.
func ParseRAKP1(b []byte) (RAKP1, error) {
	const fixed = 28
	if len(b) < fixed || len(b)-fixed < int(b[27]) {
		return RAKP1{}, malformed("RAKP 1 length")
	}
	m := RAKP1{Tag: b[0], SystemID: binary.LittleEndian.Uint32(b[4:]), ConsoleRandom: [16]byte(b[8:]), Role: Role(b[24])}
	if b[27] > maxName || len(b)-fixed > int(b[27]) || bytes.IndexByte(b[fixed:], 0) >= 0 {
		return m, ErrNameLength
	}
	m.User = string(b[fixed:])
	return m, nil
}

// MarshalBinary writes the payload.
func (m RAKP1) MarshalBinary() ([]byte, error) {
	if len(m.User) > maxName {
		return nil, ErrNameLength
	}
	if strings.Contains(m.User, "\x00") {
		return nil, ErrValue
	}
	b := append(head(m.Tag, StatusOK, m.SystemID), m.ConsoleRandom[:]...)
	return append(append(b, byte(m.Role), 0, 0, byte(len(m.User)&0xff)), m.User...), nil
}

// RAKP2 is RAKP Message 2. With a Status other than StatusOK it carries the tag, the status and ConsoleID alone.
type RAKP2 struct {
	Tag                      uint8
	Status                   Status
	ConsoleID                uint32
	SystemRandom, SystemGUID [16]byte
	Code                     []byte
}

// ParseRAKP2 reads the payload of a PayloadRAKP2. Code is all that follows the fixed fields, and may share b's memory: the
// session id of the message says which setup it belongs to, and VerifyRAKP2 judges the code's length by its algorithm.
// What follows the head of an error status is ignored.
func ParseRAKP2(b []byte) (RAKP2, error) {
	tag, status, id, rest, err := parseHead(b)
	if err != nil {
		return RAKP2{}, err
	}
	m := RAKP2{Tag: tag, Status: status, ConsoleID: id}
	if status != StatusOK {
		return m, nil
	}
	if len(rest) < 32 {
		return RAKP2{}, malformed("RAKP 2 length")
	}
	m.SystemRandom, m.SystemGUID, m.Code = [16]byte(rest), [16]byte(rest[16:]), rest[32:]
	return m, nil
}

func parseHead(b []byte) (tag uint8, s Status, id uint32, rest []byte, err error) {
	if len(b) < 8 {
		return 0, 0, 0, nil, malformed("short RAKP message")
	}
	return b[0], Status(b[1]), binary.LittleEndian.Uint32(b[4:]), b[8:], nil
}

// MarshalBinary writes the payload.
func (m RAKP2) MarshalBinary() ([]byte, error) {
	b := head(m.Tag, m.Status, m.ConsoleID)
	if m.Status != StatusOK {
		return b, nil
	}
	return slices.Concat(b, m.SystemRandom[:], m.SystemGUID[:], m.Code), nil
}

// RAKP3 is RAKP Message 3. With a Status other than StatusOK it carries the tag, the status and SystemID alone.
type RAKP3 struct {
	Tag      uint8
	Status   Status
	SystemID uint32
	Code     []byte
}

// ParseRAKP3 reads the payload of a PayloadRAKP3, as ParseRAKP2 does. A console may send a code beside an error, which
// is passed over: the error ends the setup whatever the code is.
func ParseRAKP3(b []byte) (RAKP3, error) {
	tag, status, id, rest, err := parseHead(b)
	if err != nil {
		return RAKP3{}, err
	}
	m := RAKP3{Tag: tag, Status: status, SystemID: id}
	if status == StatusOK {
		m.Code = rest
	}
	return m, nil
}

// MarshalBinary writes the payload.
func (m RAKP3) MarshalBinary() ([]byte, error) {
	b := head(m.Tag, m.Status, m.SystemID)
	if m.Status != StatusOK {
		return b, nil
	}
	return append(b, m.Code...), nil
}

// RAKP4 is RAKP Message 4. With a Status other than StatusOK it carries the tag, the status and ConsoleID alone.
type RAKP4 struct {
	Tag       uint8
	Status    Status
	ConsoleID uint32
	Code      []byte
}

// ParseRAKP4 reads the payload of a PayloadRAKP4, as ParseRAKP3 does.
func ParseRAKP4(b []byte) (RAKP4, error) {
	tag, status, id, rest, err := parseHead(b)
	if err != nil {
		return RAKP4{}, err
	}
	m := RAKP4{Tag: tag, Status: status, ConsoleID: id}
	if status == StatusOK {
		m.Code = rest
	}
	return m, nil
}

// MarshalBinary writes the payload.
func (m RAKP4) MarshalBinary() ([]byte, error) {
	b := head(m.Tag, m.Status, m.ConsoleID)
	if m.Status != StatusOK {
		return b, nil
	}
	return append(b, m.Code...), nil
}
