// SPDX-License-Identifier: BSD-3-Clause

package pldm

import (
	"encoding/binary"
	"hash/crc32"
)

// The types of message, and their versions as this device reports them.
const (
	TypeBase   uint8 = 0
	TypeUpdate uint8 = 5

	VersionBase   uint32 = 0xf1f2f100
	VersionUpdate uint32 = 0xf1f0f000
)

// The base commands.
const (
	CmdSetTID      uint8 = 0x01
	CmdGetTID      uint8 = 0x02
	CmdGetVersion  uint8 = 0x03
	CmdGetTypes    uint8 = 0x04
	CmdGetCommands uint8 = 0x05
)

// The completion codes every type shares, and those of the base commands.
const (
	Success            uint8 = 0x00
	InvalidData        uint8 = 0x02
	InvalidLength      uint8 = 0x03
	UnsupportedCommand uint8 = 0x05
	InvalidType        uint8 = 0x20

	InvalidHandle       uint8 = 0x80 // of GetPLDMVersion
	InvalidOperation    uint8 = 0x81 // of GetPLDMVersion
	InvalidTypeQuery    uint8 = 0x83 // of GetPLDMVersion and GetPLDMCommands
	InvalidVersionQuery uint8 = 0x84 // of GetPLDMCommands
)

// flagStartAndEnd marks the one part of an answer that has no more.
const flagStartAndEnd = 0x05

// DecodeSetTID is the terminus ID of a SetTID request, neither of the two that mean none.
func DecodeSetTID(data []byte) (uint8, error) {
	if len(data) != 1 {
		return 0, ErrLength
	}
	if data[0] == 0 || data[0] == 0xff {
		return 0, ErrData
	}
	return data[0], nil
}

// VersionRequest is the data of a GetPLDMVersion request.
type VersionRequest struct {
	Handle          uint32
	Operation, Type uint8
}

// DecodeGetVersion decodes a GetPLDMVersion request.
func DecodeGetVersion(data []byte) (VersionRequest, error) {
	if len(data) != 6 {
		return VersionRequest{}, ErrLength
	}
	return VersionRequest{Handle: binary.LittleEndian.Uint32(data), Operation: data[4], Type: data[5]}, nil
}

// DecodeGetCommands is the type and version a GetPLDMCommands request asks about.
func DecodeGetCommands(data []byte) (typ uint8, version uint32, err error) {
	if len(data) != 5 {
		return 0, 0, ErrLength
	}
	return data[0], binary.LittleEndian.Uint32(data[1:]), nil
}

// VersionData is the data of a GetPLDMVersion response that gives the one version, with the check over it.
func VersionData(version uint32) []byte {
	v := binary.LittleEndian.AppendUint32(nil, version)
	out := append([]byte{0, 0, 0, 0, flagStartAndEnd}, v...)
	return binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(v))
}

// bitmap sets bit n of byte n/8 for each n, in size bytes.
func bitmap(size int, n []uint8) []byte {
	out := make([]byte, size)
	for _, v := range n {
		if int(v/8) < size {
			out[v/8] |= 1 << (v % 8)
		}
	}
	return out
}

// TypesData is the data of a GetPLDMTypes response.
func TypesData(types ...uint8) []byte { return bitmap(8, types) }

// CommandsData is the data of a GetPLDMCommands response.
func CommandsData(commands ...uint8) []byte { return bitmap(32, commands) }
