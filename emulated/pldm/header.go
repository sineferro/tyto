// SPDX-License-Identifier: BSD-3-Clause

package pldm

import "errors"

const (
	requestBit  = 0x80
	datagramBit = 0x40
)

var (
	// ErrHeader is a message whose header is cut short, of another version, or of no kind of message. It is dropped.
	ErrHeader = errors.New("pldm: a message has no header that can be read")
	// ErrLength is data of the wrong length for its command.
	ErrLength = errors.New("pldm: data has a wrong length")
	// ErrData is a value a field cannot have.
	ErrData = errors.New("pldm: data holds an invalid value")
)

// Header is the header of a message.
type Header struct {
	Instance          uint8
	Request, Datagram bool
	Type, Command     uint8
}

// Decode is the header of the message b and what follows it, which aliases b. A response's data begins with its completion code.
func Decode(b []byte) (Header, []byte, error) {
	if len(b) < 3 || b[1]&0xc0 != 0 {
		return Header{}, nil, ErrHeader
	}
	h := Header{Instance: b[0] & 0x1f, Request: b[0]&requestBit != 0, Datagram: b[0]&datagramBit != 0, Type: b[1] & 0x3f,
		Command: b[2]}
	if !h.Request && (h.Datagram || len(b) == 3) {
		return Header{}, nil, ErrHeader
	}
	return h, b[3:], nil
}

// Append appends the header.
func (h Header) Append(dst []byte) []byte {
	first := h.Instance & 0x1f
	if h.Request {
		first |= requestBit
	}
	if h.Datagram {
		first |= datagramBit
	}
	return append(dst, first, h.Type&0x3f, h.Command)
}

// AppendResponse appends the response to the request h: its completion code, and data only where the code is Success.
func (h Header) AppendResponse(dst []byte, code uint8, data []byte) []byte {
	h.Request, h.Datagram = false, false
	dst = append(h.Append(dst), code)
	if code != Success {
		return dst
	}
	return append(dst, data...)
}
