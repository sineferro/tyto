// SPDX-License-Identifier: BSD-3-Clause

// Package vfiouser serves the least PCI device that a vfio-user client takes: one with a configuration space and no more than one
// range of memory, which reads as zero and keeps nothing that is written. It has no interrupt and reaches no memory of the guest.
package vfiouser

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
)

// The commands of the protocol that are answered with something, and those that are only agreed to, which a client would else
// complain of. It goes on without a word where the rest are refused, as those of interrupts and an unmap are.
const (
	cmdVersion     = 1
	cmdMap         = 2
	cmdInfo        = 4
	cmdRegionInfo  = 5
	cmdRegionRead  = 9
	cmdRegionWrite = 10
	cmdReset       = 13
)

const (
	headSize   = 16
	maxMessage = 1<<20 + 4<<10 // the most data that a client sends at once where it is told of no bound, and what is before it
	accessSize = 16            // of what is before the data of a read or a write

	flagReply   = 1 << 0
	flagNoReply = 1 << 4
	flagError   = 1 << 5
	notSupplied = 95 // EOPNOTSUPP

	regions      = 9 // six ranges, the ROM, the configuration space and the VGA ranges, as every PCI device's are numbered
	configRegion = 7
	interrupts   = 3 // INTx, MSI and MSI-X, and so neither of errors nor of a request to let the device go
)

// ErrMessage is a message that no client sends.
var ErrMessage = errors.New("vfiouser: malformed message")

// ConfigSize is the size of a PCI Express function's configuration space.
const ConfigSize = 4096

// Device is the device: its configuration space, whose bytes stay as they are, and the size of its first range of memory, or 0.
type Device struct {
	Config [ConfigSize]byte
	Memory uint64
}

// Endpoint is a device that is a PCI Express endpoint of the numbers given, the class with its programming interface.
func Endpoint(vendor, device uint16, class uint32) *Device {
	const express = 0x40
	d := new(Device)
	le := binary.LittleEndian
	le.PutUint16(d.Config[0x00:], vendor)
	le.PutUint16(d.Config[0x02:], device)
	le.PutUint16(d.Config[0x06:], 1<<4) // it has a list of capabilities
	le.PutUint32(d.Config[0x08:], class<<8)
	d.Config[0x34] = express
	d.Config[express] = 0x10
	le.PutUint16(d.Config[express+0x02:], 2)    // the capability's version
	le.PutUint32(d.Config[express+0x0c:], 0x11) // a link of one lane at 2.5 GT/s
	le.PutUint16(d.Config[express+0x12:], 0x11)
	return d
}

// Serve answers the client at c until it leaves, which is no error.
func (d *Device) Serve(c net.Conn) error {
	le := binary.LittleEndian
	var head [headSize]byte
	for {
		if _, err := io.ReadFull(c, head[:]); err != nil {
			if err == io.EOF { //nolint:errorlint // as ReadFull gives it
				return nil
			}
			return err
		}
		size, flags := le.Uint32(head[4:]), le.Uint32(head[8:])
		if size < headSize || size > maxMessage {
			return ErrMessage
		}
		body := make([]byte, size-headSize)
		if _, err := io.ReadFull(c, body); err != nil {
			return errors.Join(io.ErrUnexpectedEOF, err)
		}
		reply, ok := d.answer(le.Uint16(head[2:]), body)
		if flags&flagNoReply != 0 {
			continue
		}
		flags, fault := uint32(flagReply), uint32(0)
		if !ok {
			flags, fault = flagReply|flagError, notSupplied
		}
		le.PutUint32(head[4:], uint32(headSize+len(reply))) //nolint:gosec // at most a message's size
		le.PutUint32(head[8:], flags)
		le.PutUint32(head[12:], fault)
		if _, err := c.Write(append(head[:], reply...)); err != nil {
			return err
		}
	}
}

// answer is what the command is answered with, and whether the device takes it.
func (d *Device) answer(command uint16, body []byte) ([]byte, bool) {
	le := binary.LittleEndian
	switch command {
	case cmdVersion:
		return append(make([]byte, 4), "{}\x00"...), true // version 0.0, with the bounds that the protocol has by itself
	case cmdMap, cmdReset:
		return nil, true
	case cmdInfo:
		const resets, pci = 1 << 0, 1 << 1
		return words(16, resets|pci, regions, interrupts), true
	case cmdRegionInfo:
		if len(body) < 32 || le.Uint32(body[8:]) >= regions {
			return nil, false
		}
		index := le.Uint32(body[8:])
		size := d.size(index)
		flags := uint32(0)
		if size != 0 {
			flags = 1<<0 | 1<<1 // it is read and written
		}
		return le.AppendUint64(le.AppendUint64(words(32, flags, index, 0), size), 0), true
	case cmdRegionRead, cmdRegionWrite:
		if len(body) < accessSize {
			return nil, false
		}
		offset, region, count := le.Uint64(body), le.Uint32(body[8:]), uint64(le.Uint32(body[12:]))
		if size := d.size(region); count > maxMessage-headSize-accessSize || offset > size || count > size-offset {
			return nil, false
		}
		out := body[:accessSize:accessSize]
		if command == cmdRegionRead {
			data := make([]byte, count)
			if region == configRegion {
				copy(data, d.Config[offset:])
			}
			out = append(out, data...)
		}
		return out, true
	}
	return nil, false
}

// size is that of a region, 0 for one that the device lacks.
func (d *Device) size(region uint32) uint64 {
	switch region {
	case 0:
		return d.Memory
	case configRegion:
		return ConfigSize
	}
	return 0
}

func words(vs ...uint32) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}
