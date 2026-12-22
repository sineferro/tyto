// SPDX-License-Identifier: BSD-3-Clause

package mctp

import "errors"

// MaxFrame is the most bytes of a block write after the destination's address byte: the command, the count, 255 counted bytes
// and the check byte.
const MaxFrame = 258

const (
	command = 0x0f
	version = 0x01
	// framing is the bytes the count leaves out: the command, the count itself and the check byte.
	framing = 3
	// counted is the fewest bytes a count covers: the source address and the transport header.
	counted = 5

	somBit = 0x80
	eomBit = 0x40
	toBit  = 0x08
)

var (
	// ErrFrameSize is a frame shorter than its headers or over MaxFrame.
	ErrFrameSize = errors.New("mctp: a frame has a size no frame has")
	// ErrCommand is a block write of another command.
	ErrCommand = errors.New("mctp: a frame has another command")
	// ErrCount is a byte count that is not the frame's.
	ErrCount = errors.New("mctp: a frame's byte count is wrong")
	// ErrPEC is a check byte that does not match.
	ErrPEC = errors.New("mctp: a frame fails its check")
	// ErrSource is a source address byte without the bit that tells these frames from others.
	ErrSource = errors.New("mctp: a frame's source byte is not marked")
	// ErrVersion is a transport header of another version.
	ErrVersion = errors.New("mctp: a frame has another header version")
)

// Packet is one packet of the transport: its header and its payload.
type Packet struct {
	DestEID, SrcEID uint8
	SOM, EOM        bool
	Seq             uint8
	TagOwner        bool
	Tag             uint8
	Payload         []byte
}

// Frame is one packet on the bus, between two seven bit addresses.
type Frame struct {
	Dest, Src uint8
	Packet    Packet
}

// pec is the SMBus check over b, going on from c: CRC 8 with the polynomial x^8+x^2+x+1, most significant bit first.
func pec(c byte, b []byte) byte {
	for _, x := range b {
		c ^= x
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// DecodeFrame is the frame written to dest, whose bytes after the address are b. Its payload aliases b.
func DecodeFrame(dest uint8, b []byte) (Frame, error) {
	switch {
	case len(b) < framing+counted || len(b) > MaxFrame:
		return Frame{}, ErrFrameSize
	case b[0] != command:
		return Frame{}, ErrCommand
	case int(b[1]) != len(b)-framing:
		return Frame{}, ErrCount
	case pec(pec(0, []byte{dest << 1}), b[:len(b)-1]) != b[len(b)-1]:
		return Frame{}, ErrPEC
	case b[2]&1 == 0:
		return Frame{}, ErrSource
	case b[3]&0x0f != version:
		return Frame{}, ErrVersion
	}
	flags := b[6]
	return Frame{Dest: dest, Src: b[2] >> 1, Packet: Packet{DestEID: b[4], SrcEID: b[5], SOM: flags&somBit != 0,
		EOM: flags&eomBit != 0, Seq: flags >> 4 & 3, TagOwner: flags&toBit != 0, Tag: flags & 7, Payload: b[7 : len(b)-1]}}, nil
}

// Append appends the frame's bytes after the destination's address.
func (f Frame) Append(dst []byte) ([]byte, error) {
	p := f.Packet
	n := counted + len(p.Payload)
	if n+framing > MaxFrame {
		return dst, ErrFrameSize
	}
	flags := p.Seq&3<<4 | p.Tag&7
	if p.SOM {
		flags |= somBit
	}
	if p.EOM {
		flags |= eomBit
	}
	if p.TagOwner {
		flags |= toBit
	}
	at := len(dst)
	dst = append(dst, command, byte(n), f.Src<<1|1, version, p.DestEID, p.SrcEID, flags) //nolint:gosec // at most 255
	dst = append(dst, p.Payload...)
	return append(dst, pec(pec(0, []byte{f.Dest << 1}), dst[at:])), nil
}
