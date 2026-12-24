// SPDX-License-Identifier: BSD-3-Clause

package mctp

import (
	"encoding/binary"
	"errors"
)

// The message types.
const (
	TypeControl uint8 = 0
	TypePLDM    uint8 = 1
)

// The control commands an endpoint answers.
const (
	CmdSetEID          uint8 = 0x01
	CmdGetEID          uint8 = 0x02
	CmdGetUUID         uint8 = 0x03
	CmdGetVersions     uint8 = 0x04
	CmdGetMessageTypes uint8 = 0x05
)

// The completion codes of a control response.
const (
	Success         uint8 = 0x00
	InvalidData     uint8 = 0x02
	InvalidLength   uint8 = 0x03
	Unsupported     uint8 = 0x05
	TypeUnsupported uint8 = 0x80 // of Get MCTP Version Support
)

var (
	// ErrFlags is a control message that is not a request, which is discarded.
	ErrFlags = errors.New("mctp: a control message is not a request")
	// ErrLength is a control message, or a request's data, of the wrong length.
	ErrLength = errors.New("mctp: a control message has a wrong length")
	// ErrData is a value a request cannot have.
	ErrData = errors.New("mctp: a control request holds an invalid value")
)

// ControlRequest is a control request: the instance that its response repeats, the command and its data.
type ControlRequest struct {
	Instance, Command uint8
	Data              []byte
}

// DecodeControl is the control request whose bytes after the type byte are b. Its data aliases b.
func DecodeControl(b []byte) (ControlRequest, error) {
	if len(b) < 2 {
		return ControlRequest{}, ErrLength
	}
	if b[0]&0xc0 != 0x80 {
		return ControlRequest{}, ErrFlags
	}
	return ControlRequest{Instance: b[0] & 0x1f, Command: b[1], Data: b[2:]}, nil
}

// DecodeSetEID is the EID a Set Endpoint ID request sets or forces. The other operations, and the null and broadcast EIDs,
// are invalid data.
func DecodeSetEID(data []byte) (uint8, error) {
	if len(data) != 2 {
		return 0, ErrLength
	}
	if data[0]&3 > 1 || data[1] == 0 || data[1] == 0xff {
		return 0, ErrData
	}
	return data[1], nil
}

// DecodeGetVersions is the message type a Get MCTP Version Support request asks about.
func DecodeGetVersions(data []byte) (uint8, error) {
	if len(data) != 1 {
		return 0, ErrLength
	}
	return data[0], nil
}

// AppendControlResponse appends the response to req: its completion code, and data only where the code is Success.
func AppendControlResponse(dst []byte, req ControlRequest, code uint8, data []byte) []byte {
	dst = append(dst, req.Instance&0x1f, req.Command, code)
	if code != Success {
		return dst
	}
	return append(dst, data...)
}

// SetEIDData is the data of a Set Endpoint ID response: accepted, the EID now set, and no pool.
func SetEIDData(eid uint8) []byte { return []byte{0, eid, 0} }

// GetEIDData is the data of a Get Endpoint ID response: the EID, 0 while none is set, of a simple endpoint with a dynamic one.
func GetEIDData(eid uint8) []byte { return []byte{eid, 0, 0} }

// VersionsData is the data of a Get MCTP Version Support response, the versions lowest first.
func VersionsData(versions ...uint32) []byte {
	out := []byte{byte(len(versions))} //nolint:gosec // the endpoint's own short list
	for _, v := range versions {
		out = binary.BigEndian.AppendUint32(out, v)
	}
	return out
}

// MessageTypesData is the data of a Get Message Type Support response, the types besides control.
func MessageTypesData(types ...uint8) []byte {
	return append([]byte{byte(len(types))}, types...) //nolint:gosec // the endpoint's own short list
}
