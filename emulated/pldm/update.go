// SPDX-License-Identifier: BSD-3-Clause

package pldm

import "encoding/binary"

// The firmware update commands. The last four of the first block are those the device sends.
const (
	CmdQueryDeviceIdentifiers uint8 = 0x01
	CmdGetFirmwareParameters  uint8 = 0x02
	CmdRequestUpdate          uint8 = 0x10
	CmdPassComponentTable     uint8 = 0x13
	CmdUpdateComponent        uint8 = 0x14
	CmdRequestFirmwareData    uint8 = 0x15
	CmdTransferComplete       uint8 = 0x16
	CmdVerifyComplete         uint8 = 0x17
	CmdApplyComplete          uint8 = 0x18

	CmdActivateFirmware      uint8 = 0x1a
	CmdGetStatus             uint8 = 0x1b
	CmdCancelUpdateComponent uint8 = 0x1c
	CmdCancelUpdate          uint8 = 0x1d
)

// The completion codes of firmware update.
const (
	NotInUpdateMode           uint8 = 0x80
	AlreadyInUpdateMode       uint8 = 0x81
	InvalidState              uint8 = 0x84
	IncompleteUpdate          uint8 = 0x85
	CancelPending             uint8 = 0x87
	CommandNotExpected        uint8 = 0x88
	RetryData                 uint8 = 0x89
	UnableToInitiate          uint8 = 0x8a
	ActivationNotRequired     uint8 = 0x8b
	SelfContainedNotPermitted uint8 = 0x8c
)

// The types of a string.
const (
	StringASCII uint8 = 1
	stringLast  uint8 = 5 // sixteen bit, big endian
)

const (
	// DescriptorIANA and DescriptorUUID are the kinds of descriptor of a device without a PCI identity.
	DescriptorIANA uint16 = 0x0001
	DescriptorUUID uint16 = 0x0002

	// ClassFirmware is the classification of a firmware component.
	ClassFirmware uint16 = 0x000a
	// ActivateACCycle is the activation method of an AC power cycle; the others are the bits below it.
	ActivateACCycle uint16 = 1 << 5

	// maxVersion is the most bytes of a component's version.
	maxVersion = 64
	// minTransfer is the baseline size of a transfer, which an agent cannot offer less than.
	minTransfer = 32
)

// String is a string of a message: its type and at most 255 bytes.
type String struct {
	Type  uint8
	Bytes []byte
}

// ASCII is s as a string of that type.
func ASCII(s string) String { return String{Type: StringASCII, Bytes: []byte(s)} }

// IsVersion reports whether s is a version a component can have: 1 to 64 printable ASCII bytes.
func (s String) IsVersion() bool {
	if len(s.Bytes) == 0 || len(s.Bytes) > maxVersion {
		return false
	}
	for _, c := range s.Bytes {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// tail is the string that ends data, whose type and length are the two bytes before fixed.
func tail(data []byte, fixed int) (String, error) {
	if len(data) < fixed || len(data) != fixed+int(data[fixed-1]) {
		return String{}, ErrLength
	}
	if data[fixed-2] > stringLast {
		return String{}, ErrData
	}
	return String{Type: data[fixed-2], Bytes: append([]byte{}, data[fixed:]...)}, nil
}

// RequestUpdate is the data of a RequestUpdate request.
type RequestUpdate struct {
	MaxTransfer uint32
	Components  uint16
	Outstanding uint8
	PackageData uint16
	Version     String // of the set of images
}

// DecodeRequestUpdate decodes a RequestUpdate request.
func DecodeRequestUpdate(data []byte) (RequestUpdate, error) {
	v, err := tail(data, 11)
	if err != nil {
		return RequestUpdate{}, err
	}
	r := RequestUpdate{MaxTransfer: binary.LittleEndian.Uint32(data), Components: binary.LittleEndian.Uint16(data[4:]),
		Outstanding: data[6], PackageData: binary.LittleEndian.Uint16(data[7:]), Version: v}
	if r.MaxTransfer < minTransfer || r.Outstanding == 0 {
		return RequestUpdate{}, ErrData
	}
	return r, nil
}

// PassComponent is the data of a PassComponentTable request, one component of the table.
type PassComponent struct {
	Flag           uint8 // 1 the first, 2 a middle one, 4 the last, 5 the only one
	Classification uint16
	Identifier     uint16
	Index          uint8
	Stamp          uint32
	Version        String
}

// DecodePassComponent decodes a PassComponentTable request.
func DecodePassComponent(data []byte) (PassComponent, error) {
	v, err := tail(data, 12)
	if err != nil {
		return PassComponent{}, err
	}
	switch data[0] {
	case 1, 2, 4, 5:
	default:
		return PassComponent{}, ErrData
	}
	return PassComponent{Flag: data[0], Classification: binary.LittleEndian.Uint16(data[1:]),
		Identifier: binary.LittleEndian.Uint16(data[3:]), Index: data[5], Stamp: binary.LittleEndian.Uint32(data[6:]),
		Version: v}, nil
}

// UpdateComponent is the data of an UpdateComponent request.
type UpdateComponent struct {
	Classification uint16
	Identifier     uint16
	Index          uint8
	Stamp          uint32
	Size           uint32
	Options        uint32
	Version        String
}

// DecodeUpdateComponent decodes an UpdateComponent request. Its version may be one that IsVersion refuses, which is answered
// with a code of its own.
func DecodeUpdateComponent(data []byte) (UpdateComponent, error) {
	v, err := tail(data, 19)
	if err != nil {
		return UpdateComponent{}, err
	}
	return UpdateComponent{Classification: binary.LittleEndian.Uint16(data),
		Identifier: binary.LittleEndian.Uint16(data[2:]), Index: data[4], Stamp: binary.LittleEndian.Uint32(data[5:]),
		Size: binary.LittleEndian.Uint32(data[9:]), Options: binary.LittleEndian.Uint32(data[13:]), Version: v}, nil
}

// DecodeActivate is whether an ActivateFirmware request asks for self contained activation.
func DecodeActivate(data []byte) (bool, error) {
	if len(data) != 1 {
		return false, ErrLength
	}
	if data[0] > 1 {
		return false, ErrData
	}
	return data[0] == 1, nil
}

// Descriptor is one of the values that identify the device.
type Descriptor struct {
	Type  uint16
	Value []byte
}

// IdentifiersData is the data of a QueryDeviceIdentifiers response. More than 255 descriptors, or one whose value is over its
// length field, are of a wrong length.
func IdentifiersData(descriptors []Descriptor) ([]byte, error) {
	if len(descriptors) > 0xff {
		return nil, ErrLength
	}
	var list []byte
	for _, d := range descriptors {
		if len(d.Value) > 0xffff {
			return nil, ErrLength
		}
		list = binary.LittleEndian.AppendUint16(list, d.Type)
		list = binary.LittleEndian.AppendUint16(list, uint16(len(d.Value))) //nolint:gosec // bounded above
		list = append(list, d.Value...)
	}
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(list))) //nolint:gosec // at most 255 of 64 KiB
	out = append(out, byte(len(descriptors)))                       //nolint:gosec // bounded above
	return append(out, list...), nil
}

// Component is the device's one component as GetFirmwareParameters tells it. It has no comparison stamps and no release dates.
type Component struct {
	Classification, Identifier uint16
	Index                      uint8
	Active, Pending            String
	ActivationMethods          uint16
	Capabilities               uint32
}

// Parameters is what GetFirmwareParameters tells.
type Parameters struct {
	Capabilities          uint32
	ActiveSet, PendingSet String
	Component             Component
}

// Data is the data of a GetFirmwareParameters response. A string over 255 bytes is of a wrong length, and there is no
// response without an active set version.
func (p Parameters) Data() ([]byte, error) {
	c := p.Component
	for _, s := range []String{p.ActiveSet, p.PendingSet, c.Active, c.Pending} {
		if len(s.Bytes) > 0xff {
			return nil, ErrLength
		}
	}
	if len(p.ActiveSet.Bytes) == 0 {
		return nil, ErrData
	}
	head := func(out []byte, s String) []byte {
		if len(s.Bytes) == 0 {
			return append(out, 0, 0) // an agent refuses a type without bytes
		}
		return append(out, s.Type, byte(len(s.Bytes))) //nolint:gosec // bounded above
	}
	var date, stamp = make([]byte, 8), make([]byte, 4)
	out := binary.LittleEndian.AppendUint32(nil, p.Capabilities)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = head(head(out, p.ActiveSet), p.PendingSet)
	out = append(append(out, p.ActiveSet.Bytes...), p.PendingSet.Bytes...)
	out = binary.LittleEndian.AppendUint16(out, c.Classification)
	out = binary.LittleEndian.AppendUint16(out, c.Identifier)
	out = append(out, c.Index)
	for _, s := range []String{c.Active, c.Pending} {
		out = append(head(append(out, stamp...), s), date...)
	}
	out = binary.LittleEndian.AppendUint16(out, c.ActivationMethods)
	out = binary.LittleEndian.AppendUint32(out, c.Capabilities)
	return append(append(out, c.Active.Bytes...), c.Pending.Bytes...), nil
}

// RequestUpdateData is the data of a RequestUpdate response: no metadata, and no package data wanted.
func RequestUpdateData() []byte { return []byte{0, 0, 0} }

// refusal is the response and code pair of a component: a code other than 0 refuses it.
func refusal(code uint8) []byte { return []byte{min(code, 1), code} }

// PassComponentData is the data of a PassComponentTable response with the given response code.
func PassComponentData(code uint8) []byte { return refusal(code) }

// UpdateComponentData is the data of an UpdateComponent response with the given response code: no option enabled, and no wait
// before the first request for data.
func UpdateComponentData(code uint8) []byte { return append(refusal(code), 0, 0, 0, 0, 0, 0) }

// ActivateData is the data of an ActivateFirmware response.
func ActivateData(seconds uint16) []byte { return binary.LittleEndian.AppendUint16(nil, seconds) }

// Status is the data of a GetStatus response.
type Status struct {
	Current, Previous, Aux, AuxStatus, Progress, Reason uint8
	Options                                             uint32
}

// Data encodes the status.
func (s Status) Data() []byte {
	return binary.LittleEndian.AppendUint32([]byte{s.Current, s.Previous, s.Aux, s.AuxStatus, s.Progress, s.Reason}, s.Options)
}

// CancelUpdateData is the data of a CancelUpdate response: whether a component was left not working, and which.
func CancelUpdateData(nonFunctioning bool, components uint64) []byte {
	out := []byte{0}
	if nonFunctioning {
		out[0] = 1
	}
	return binary.LittleEndian.AppendUint64(out, components)
}

// FirmwareDataRequest is the data of a RequestFirmwareData request.
func FirmwareDataRequest(offset, length uint32) []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, offset), length)
}

// ApplyCompleteRequest is the data of an ApplyComplete request: the result, and the activation methods it changed.
func ApplyCompleteRequest(result uint8, methods uint16) []byte {
	return binary.LittleEndian.AppendUint16([]byte{result}, methods)
}
