// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"encoding"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/ipmi"
)

// parsed reads the payload of a session setup message, of the payload type kind.
func parsed(kind uint8, b []byte) (encoding.BinaryMarshaler, error) {
	switch kind {
	case PayloadOpenRequest:
		return ParseOpenRequest(b)
	case PayloadOpenResponse:
		return ParseOpenResponse(b)
	case PayloadRAKP1:
		return ParseRAKP1(b)
	case PayloadRAKP2:
		return ParseRAKP2(b)
	case PayloadRAKP3:
		return ParseRAKP3(b)
	default:
		return ParseRAKP4(b)
	}
}

const (
	random1 = "000102030405060708090a0b0c0d0e0f"
	random2 = "101112131415161718191a1b1c1d1e1f"
	guid    = "202122232425262728292a2b2c2d2e2f"
	code12  = "303132333435363738393a3b"
	code16  = code12 + "3c3d3e3f"
	code20  = code16 + "40414243"
	code32  = code20 + "4445464748494a4b4c4d4e4f"
	sha1Set = "00000008 01000000  01000008 01000000  02000008 01000000"
)

// The session setup messages, laid out by hand from the specification's tables.
var setupMessages = []struct {
	name string
	kind uint8
	wire string
	want encoding.BinaryMarshaler
}{
	{"an Open Session Request", PayloadOpenRequest, "5a 04 0000 04030201 " + sha1Set,
		OpenRequest{Tag: 0x5a, Privilege: ipmi.PrivilegeAdministrator, ConsoleID: 0x01020304,
			Authentication:  []ipmi.Authentication{ipmi.AuthenticationHMACSHA1},
			Integrity:       []ipmi.Integrity{ipmi.IntegrityHMACSHA1},
			Confidentiality: []ipmi.Confidentiality{ipmi.ConfidentialityAESCBC128}}},
	{"an Open Session Request of several proposals, some not served", PayloadOpenRequest,
		"00 00 0000 00000000  00000008 03000000 00000008 3f000000  01000008 04000000 01000008 03000000 01000008 00000000  " +
			"02000008 02000000",
		OpenRequest{Authentication: []ipmi.Authentication{ipmi.AuthenticationHMACSHA256, 0x3f},
			Integrity:       []ipmi.Integrity{ipmi.IntegrityHMACSHA256, 0x03, ipmi.IntegrityNone},
			Confidentiality: []ipmi.Confidentiality{0x02}}},
	{"an Open Session Request that leaves the algorithms open", PayloadOpenRequest,
		"01 02 0000 04030201  00000000 00000000  01000000 00000000  02000000 00000000",
		OpenRequest{Tag: 1, Privilege: ipmi.PrivilegeUser, ConsoleID: 0x01020304}},
	{"an Open Session Response", PayloadOpenResponse,
		"5a 00 03 00 04030201 d4c3b2a1  00000008 03000000  01000008 04000000  02000008 01000000",
		OpenResponse{Tag: 0x5a, Privilege: ipmi.PrivilegeOperator, ConsoleID: 0x01020304, SystemID: 0xa1b2c3d4,
			Authentication: ipmi.AuthenticationHMACSHA256, Integrity: ipmi.IntegrityHMACSHA256,
			Confidentiality: ipmi.ConfidentialityAESCBC128}},
	{"an Open Session Request at a level that is reserved", PayloadOpenRequest, "5a 0f 0000 04030201 " + sha1Set,
		OpenRequest{Tag: 0x5a, Privilege: 0x0f, ConsoleID: 0x01020304,
			Authentication:  []ipmi.Authentication{ipmi.AuthenticationHMACSHA1},
			Integrity:       []ipmi.Integrity{ipmi.IntegrityHMACSHA1},
			Confidentiality: []ipmi.Confidentiality{ipmi.ConfidentialityAESCBC128}}},
	{"an Open Session Response at a level that is reserved", PayloadOpenResponse,
		"5a 00 0f 00 04030201 d4c3b2a1 " + sha1Set,
		OpenResponse{Tag: 0x5a, Privilege: 0x0f, ConsoleID: 0x01020304, SystemID: 0xa1b2c3d4,
			Authentication: ipmi.AuthenticationHMACSHA1, Integrity: ipmi.IntegrityHMACSHA1,
			Confidentiality: ipmi.ConfidentialityAESCBC128}},
	{"an Open Session Response that refuses", PayloadOpenResponse, "5a 11 00 00 04030201",
		OpenResponse{Tag: 0x5a, Status: StatusNoSuiteMatch, ConsoleID: 0x01020304}},
	{"a RAKP Message 1", PayloadRAKP1, "5b 000000 d4c3b2a1 " + random1 + " 14 0000 04 726f6f74",
		RAKP1{Tag: 0x5b, SystemID: 0xa1b2c3d4, ConsoleRandom: [16]byte(fromHex(random1)), Role: 0x14, User: "root"}},
	{"a RAKP Message 1 of the null user", PayloadRAKP1, "5b 000000 d4c3b2a1 " + random1 + " 02 0000 00",
		RAKP1{Tag: 0x5b, SystemID: 0xa1b2c3d4, ConsoleRandom: [16]byte(fromHex(random1)), Role: 0x02}},
	{"a RAKP Message 1 of the longest name", PayloadRAKP1,
		"5b 000000 d4c3b2a1 " + random1 + " 02 0000 10 30313233343536373839616263646566",
		RAKP1{Tag: 0x5b, SystemID: 0xa1b2c3d4, ConsoleRandom: [16]byte(fromHex(random1)), Role: 0x02, User: "0123456789abcdef"}},
	{"a RAKP Message 2", PayloadRAKP2, "5b 00 0000 04030201 " + random2 + guid + code20, rakp2(code20)},
	{"a RAKP Message 2 with no code", PayloadRAKP2, "5b 00 0000 04030201 " + random2 + guid, rakp2("")},
	{"a RAKP Message 2 that refuses", PayloadRAKP2, "5b 0d 0000 04030201",
		RAKP2{Tag: 0x5b, Status: StatusUnauthorizedName, ConsoleID: 0x01020304}},
	{"a RAKP Message 3", PayloadRAKP3, "5c 00 0000 d4c3b2a1 " + code32, rakp3(code32)},
	{"a RAKP Message 3 with no code", PayloadRAKP3, "5c 00 0000 d4c3b2a1", rakp3("")},
	{"a RAKP Message 3 that refuses", PayloadRAKP3, "5c 0f 0000 d4c3b2a1",
		RAKP3{Tag: 0x5c, Status: StatusInvalidCheckValue, SystemID: 0xa1b2c3d4}},
	{"a RAKP Message 4", PayloadRAKP4, "5c 00 0000 04030201 " + code12, rakp4(code12)},
	{"a RAKP Message 4 with no code", PayloadRAKP4, "5c 00 0000 04030201", rakp4("")},
	{"a RAKP Message 4 that refuses", PayloadRAKP4, "5c 0f 0000 04030201",
		RAKP4{Tag: 0x5c, Status: StatusInvalidCheckValue, ConsoleID: 0x01020304}},
}

func rakp2(code string) RAKP2 {
	return RAKP2{Tag: 0x5b, ConsoleID: 0x01020304, SystemRandom: [16]byte(fromHex(random2)), SystemGUID: [16]byte(fromHex(guid)),
		Code: codeOf(code)}
}
func rakp3(code string) RAKP3 { return RAKP3{Tag: 0x5c, SystemID: 0xa1b2c3d4, Code: codeOf(code)} }
func rakp4(code string) RAKP4 { return RAKP4{Tag: 0x5c, ConsoleID: 0x01020304, Code: codeOf(code)} }

// codeOf is the code that s spells, nil where there is none.
func codeOf(s string) []byte {
	if s == "" {
		return nil
	}
	return fromHex(s)
}

// sameMessage reports whether two messages are equal, an empty code being none.
func sameMessage(a, b any) bool {
	bare := func(m any) any {
		switch m := m.(type) {
		case RAKP2:
			m.Code = codeOrNil(m.Code)
			return m
		case RAKP3:
			m.Code = codeOrNil(m.Code)
			return m
		case RAKP4:
			m.Code = codeOrNil(m.Code)
			return m
		}
		return m
	}
	return reflect.DeepEqual(bare(a), bare(b))
}

func codeOrNil(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

// codeAt is where the code starts in each message that has one.
var codeAt = map[uint8]int{PayloadRAKP2: 40, PayloadRAKP3: 8, PayloadRAKP4: 8}

func TestSetupMessages(t *testing.T) {
	for _, c := range setupMessages {
		t.Run(c.name, func(t *testing.T) {
			b := fromHex(c.wire)
			if m, err := parsed(c.kind, b); err != nil || !sameMessage(m, c.want) {
				t.Errorf("read %+v, %v, want %+v", m, err, c.want)
			}
			if got, err := c.want.MarshalBinary(); err != nil || !bytes.Equal(got, b) {
				t.Errorf("wrote %x, %v, want %x", got, err, b)
			}
			short := len(b)
			if at, ok := codeAt[c.kind]; ok {
				short = min(short, at) // what follows is the code, of any length
			}
			for n := range short {
				wantRefusal(t, second(parsed(c.kind, b[:n])), ipmi.ErrMalformed)
			}
		})
	}
}

// What the specification reserves, or says a receiver passes over, does not change what is read.
func TestSetupReservedIgnored(t *testing.T) {
	for _, c := range []struct {
		name      string
		kind      uint8
		wire, set string
	}{
		{"of an Open Session Request", PayloadOpenRequest, "5a 04 0000 04030201 " + sha1Set,
			"5a f4 a5a5 04030201  00a5a508 c1a5a5a5  01a5a508 41a5a5a5  02a5a508 81a5a5a5"},
		{"the algorithm of an open proposal", PayloadOpenRequest,
			"01 02 0000 04030201  00000000 00000000  01000000 00000000  02000000 00000000",
			"01 02 0000 04030201  00000000 02000000  01000000 02000000  02000000 01000000"},
		{"of an Open Session Response", PayloadOpenResponse, "5a 00 03 00 04030201 d4c3b2a1 " + sha1Set,
			"5a 00 f3 a5 04030201 d4c3b2a1  00a5a508 c1a5a5a5  01a5a508 41a5a5a5  02a5a508 81a5a5a5"},
		{"of a RAKP Message 1", PayloadRAKP1, "5b 000000 d4c3b2a1 " + random1 + " 14 0000 01 72",
			"5b a5a5a5 d4c3b2a1 " + random1 + " 14 a5a5 01 72"},
		{"of a RAKP Message 2", PayloadRAKP2, "5b 00 0000 04030201 " + random2 + guid + code20,
			"5b 00 a5a5 04030201 " + random2 + guid + code20},
		{"of a RAKP Message 2 that refuses", PayloadRAKP2, "5b 0d 0000 04030201", "5b 0d a5a5 04030201"},
		{"of a RAKP Message 3", PayloadRAKP3, "5c 00 0000 d4c3b2a1 " + code20, "5c 00 a5a5 d4c3b2a1 " + code20},
		{"the code beside the error of a RAKP Message 3", PayloadRAKP3, "5c 0f 0000 d4c3b2a1", "5c 0f 0000 d4c3b2a1 " + code20},
		{"of a RAKP Message 4", PayloadRAKP4, "5c 00 0000 04030201 " + code12, "5c 00 a5a5 04030201 " + code12},
	} {
		t.Run(c.name, func(t *testing.T) {
			want, err := parsed(c.kind, fromHex(c.wire))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := parsed(c.kind, fromHex(c.set)); err != nil || !sameMessage(got, want) {
				t.Errorf("read %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

func TestSetupRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		kind uint8
		wire string
		want error
	}{
		{"a request with no proposals", PayloadOpenRequest, ".. 04 0000 ......01", ipmi.ErrMalformed},
		{"a request with no integrity proposal", PayloadOpenRequest,
			".. 04 0000 ......01 00000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a request with no confidentiality proposal", PayloadOpenRequest,
			".. 04 0000 ......01 00000008 01000000 01000008 01000000", ipmi.ErrMalformed},
		{"proposals out of order", PayloadOpenRequest,
			".. 04 0000 ......01 01000008 01000000 00000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a proposal after its kind has ended", PayloadOpenRequest,
			".. 04 0000 ......01 " + sha1Set + "00000008 01000000", ipmi.ErrMalformed},
		{"a proposal of an unknown kind", PayloadOpenRequest, ".. 04 0000 ......01 " + sha1Set + "03000008 01000000",
			ipmi.ErrMalformed},
		{"a proposal of another length", PayloadOpenRequest,
			".. 04 0000 ......01 00000009 01000000 01000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"an open proposal beside another", PayloadOpenRequest,
			".. 04 0000 ......01 00000008 01000000 00000000 00000000 01000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"another beside an open proposal", PayloadOpenRequest,
			".. 04 0000 ......01 00000000 00000000 00000008 01000000 01000008 01000000 02000008 01000000", ipmi.ErrMalformed},

		{"a response of two algorithms of a kind", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 00000008 01000000 01000008 01000000 01000008 02000000", ipmi.ErrMalformed},
		{"a response with no integrity algorithm", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 00000008 01000000 02000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a response with no authentication algorithm", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 01000008 01000000 01000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a response that leaves the integrity algorithm open", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 00000008 01000000 01000000 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a response that leaves the confidentiality algorithm open", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 00000008 01000000 01000008 01000000 02000000 01000000", ipmi.ErrMalformed},
		{"a response that leaves the authentication algorithm open", PayloadOpenResponse,
			".. 00 03 00 ......01 d4c3b2a1 00000000 01000000 01000008 01000000 02000008 01000000", ipmi.ErrMalformed},
		{"a response with a null session id", PayloadOpenResponse, ".. 00 03 00 ......01 00000000 " + sha1Set, ipmi.ErrMalformed},

		{"a request and a byte", PayloadOpenRequest, ".. 04 0000 ......01 " + sha1Set + "00", ipmi.ErrMalformed},
		{"a response and a byte", PayloadOpenResponse, ".. 00 03 00 ......01 d4c3b2a1 " + sha1Set + "00", ipmi.ErrMalformed},

		{"a name shorter than its length", PayloadRAKP1,
			".. 000000 d4c3b2a1 " + random1 + " 14 0000 05 ........", ipmi.ErrMalformed},
		{"an over-long name that is not all there", PayloadRAKP1,
			".. 000000 d4c3b2a1 " + random1 + " 14 0000 11 ................................", ipmi.ErrMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusedAlike(t, c.want, func(fill byte) error { return second(parsed(c.kind, filled(c.wire, fill))) })
		})
	}
}

// A managed system answers a name of a wrong length with a status, so it needs what else the message says.
func TestNameLength(t *testing.T) {
	for _, c := range []struct {
		name         string
		stated, sent int
	}{
		{"a byte too long", 17, 17},
		{"the longest that can be stated", 0xff, 0xff},
		{"padded past its length", 4, 16},
		{"a byte past its length", 16, 17},
		{"a byte after the null user", 0, 1},
		{"too long and padded", 17, 32},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusedAlike(t, ErrNameLength, func(fill byte) error {
				b := append(fromHex("5b 000000 d4c3b2a1 "+random1+" 14 0000"), byte(c.stated))
				m, err := ParseRAKP1(append(b, bytes.Repeat([]byte{fill}, c.sent)...))
				want := RAKP1{Tag: 0x5b, SystemID: 0xa1b2c3d4, ConsoleRandom: [16]byte(fromHex(random1)), Role: 0x14}
				if m != want {
					t.Errorf("read %+v, want %+v", m, want)
				}
				return err
			})
		})
	}
}

// A managed system that refuses a setup may still send the whole body, with whatever is in it, as OpenBMC does.
func TestFullBodyAfterAnError(t *testing.T) {
	for _, c := range []struct {
		name string
		kind uint8
		wire string
		want any
	}{
		{"an Open Session Response", PayloadOpenResponse, "5a 11 00 00 04030201 d4c3b2a1 " + sha1Set,
			OpenResponse{Tag: 0x5a, Status: StatusNoSuiteMatch, ConsoleID: 0x01020304}},
		{"a RAKP Message 2", PayloadRAKP2, "5b 0d 0000 04030201 " + random2 + guid + code20,
			RAKP2{Tag: 0x5b, Status: StatusUnauthorizedName, ConsoleID: 0x01020304}},
		{"a RAKP Message 4", PayloadRAKP4, "5c 0f 0000 04030201 " + code12,
			RAKP4{Tag: 0x5c, Status: StatusInvalidCheckValue, ConsoleID: 0x01020304}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := parsed(c.kind, fromHex(c.wire))
			if err != nil || !sameMessage(got, c.want) {
				t.Errorf("read %+v, %v, want %+v", got, err, c.want)
			}
		})
	}
}

// A user name that the console padded with nulls to its stated length is a name of the wrong length like any other.
func TestNullPaddedName(t *testing.T) {
	m, err := ParseRAKP1(fromHex("5b 000000 d4c3b2a1 " + random1 + " 14 0000 10 61646d696e 0000000000000000000000"))
	want := RAKP1{Tag: 0x5b, SystemID: 0xa1b2c3d4, ConsoleRandom: [16]byte(fromHex(random1)), Role: 0x14}
	if !errors.Is(err, ErrNameLength) || m != want {
		t.Errorf("read %+v, %v, want %+v beside %v", m, err, want, ErrNameLength)
	}
}

// The role keeps the bits that the codes cover though they mean nothing.
func TestRole(t *testing.T) {
	for _, c := range []struct {
		role      Role
		privilege ipmi.Privilege
		nameOnly  bool
	}{
		{0x14, ipmi.PrivilegeAdministrator, true},
		{0x03, ipmi.PrivilegeOperator, false},
		{0xf5, ipmi.PrivilegeOEM, true},
		{0xe1, ipmi.PrivilegeCallback, false},
	} {
		b := fromHex("5b 000000 d4c3b2a1 " + random1 + " 00 0000 00")
		b[24] = byte(c.role)
		m, err := ParseRAKP1(b)
		if err != nil || m.Role != c.role || m.Role.Privilege() != c.privilege || m.Role.NameOnly() != c.nameOnly {
			t.Errorf("role %#x is %#x at %d, by name only %v, %v", c.role, m.Role, m.Role.Privilege(), m.Role.NameOnly(), err)
		}
	}
}

// The status codes, in the order the specification numbers them.
func TestStatus(t *testing.T) {
	for i, s := range []Status{StatusOK, StatusNoResources, StatusInvalidSessionID, StatusInvalidPayloadType,
		StatusInvalidAuthentication, StatusInvalidIntegrity, StatusNoMatchingAuthentication, StatusNoMatchingIntegrity,
		StatusInactiveSessionID, StatusInvalidRole, StatusUnauthorizedRole, StatusNoResourcesAtRole, StatusInvalidNameLength,
		StatusUnauthorizedName, StatusUnauthorizedGUID, StatusInvalidCheckValue, StatusInvalidConfidentiality,
		StatusNoSuiteMatch, StatusIllegalParameter} {
		b, err := RAKP3{Status: s}.MarshalBinary()
		if want := []byte{0, byte(i), 0, 0, 0, 0, 0, 0}; err != nil || !bytes.Equal(b, want) {
			t.Errorf("status %d wrote %x, %v, want %x", i, b, err, want)
		}
	}
}

func TestSetupNotWritten(t *testing.T) {
	open := OpenResponse{SystemID: 1}
	if _, err := open.MarshalBinary(); err != nil {
		t.Errorf("an Open Session Response: %v", err)
	}
	for _, c := range []struct {
		name string
		m    encoding.BinaryMarshaler
		want error
	}{
		{"a request over the privilege's bits", OpenRequest{Privilege: 0x10}, ipmi.ErrValue},
		{"an authentication algorithm over its bits", OpenRequest{Authentication: []ipmi.Authentication{0x40}}, ipmi.ErrValue},
		{"an integrity algorithm over its bits", OpenRequest{Integrity: []ipmi.Integrity{0x40}}, ipmi.ErrValue},
		{"a confidentiality algorithm over its bits", OpenRequest{Confidentiality: []ipmi.Confidentiality{0x40}}, ipmi.ErrValue},
		{"a response with a null session id", OpenResponse{}, ipmi.ErrValue},
		{"a response over the privilege's bits", OpenResponse{SystemID: 1, Privilege: 0x10}, ipmi.ErrValue},
		{"a response over the authentication algorithm's bits", OpenResponse{SystemID: 1, Authentication: 0x40}, ipmi.ErrValue},
		{"a response over the integrity algorithm's bits", OpenResponse{SystemID: 1, Integrity: 0x40}, ipmi.ErrValue},
		{"a response over the confidentiality algorithm's bits", OpenResponse{SystemID: 1, Confidentiality: 0x40}, ipmi.ErrValue},
		{"a name of 17 bytes", RAKP1{User: strings.Repeat("a", 17)}, ErrNameLength},
		{"a name with a null in it", RAKP1{User: "a\x00"}, ipmi.ErrValue},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusedAlike(t, c.want, func(fill byte) error {
				switch m := c.m.(type) {
				case OpenRequest:
					m.Tag, m.ConsoleID = fill, uint32(fill)
					return second(m.MarshalBinary())
				case OpenResponse:
					m.Tag, m.ConsoleID = fill, uint32(fill)
					return second(m.MarshalBinary())
				case RAKP1:
					m.Tag, m.User = fill, strings.ReplaceAll(m.User, "a", string(rune(fill)))
					return second(m.MarshalBinary())
				}
				t.Fatalf("a %T is not varied", c.m)
				return nil
			})
		})
	}
}
