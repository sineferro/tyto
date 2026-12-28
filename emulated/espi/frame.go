// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"encoding/binary"
	"errors"
	"io"
)

// The version of the protocol, and the types of its messages.
const (
	version = 1

	typeHello  = 'H'
	typeState  = 'S'
	typeReset  = 'R'
	typeConfig = 'C'
	typeWires  = 'V'
	typeOOB    = 'O'
	typeFlash  = 'F'
	typeTaken  = 'K'
)

const (
	headerSize = 4
	helloSize  = 28
	stateSize  = 32
	takenSize  = 6
	maxWires   = 128
	// An OOB message is a number and a packet of a header of 3 bytes and 3 to 265 more.
	minOOB, maxOOB = 10, 272
	// A flash message is a number, the number of the request it completes, and a packet of a header of 3 bytes and up to a
	// page.
	minFlash, maxFlash = 11, 11 + 4096
	maxPayload         = maxFlash
)

// errWrong is a message that breaks the protocol, which ends the connection.
var errWrong = errors.New("espi: a message that the protocol does not allow")

// errVersion is the hello of an end that speaks another version of the protocol, which ends the connection too.
var errVersion = errors.New("espi: another version of the protocol")

// frame is one message: its type and its payload.
type frame struct {
	kind byte
	body []byte
}

func (f frame) append(b []byte) []byte {
	b = append(b, f.kind, 0)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(f.body))) //nolint:gosec // at most maxPayload
	return append(b, f.body...)
}

// readFrame is the next message of r that the emulator may send, its size held to what its type has before it is read.
func readFrame(r io.Reader) (frame, error) {
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	n := int(binary.LittleEndian.Uint16(h[2:]))
	if h[1] != 0 || !sized(h[0], n) {
		return frame{}, errWrong
	}
	f := frame{h[0], make([]byte, n)}
	if _, err := io.ReadFull(r, f.body); err != nil {
		return frame{}, err
	}
	return f, nil
}

func sized(kind byte, n int) bool {
	switch kind {
	case typeHello:
		return n >= 4 && n <= maxPayload // that of another version may have another length, but begins with the version
	case typeState:
		return n == stateSize
	case typeWires:
		return n >= 2 && n <= maxWires && n%2 == 0
	case typeOOB:
		return n >= minOOB && n <= maxOOB
	case typeFlash:
		return n >= minFlash && n <= maxFlash
	case typeTaken:
		return n == takenSize
	}
	return false
}

// hello is the first message of either end: who it is, whom it knows the other end as from an earlier connection, and the
// number of the last message it took of each channel.
type hello struct {
	version uint32
	id      uint64
	knows   uint64
	taken   [channels]uint32
}

func (h hello) frame() frame {
	b := binary.LittleEndian.AppendUint32(nil, h.version)
	b = binary.LittleEndian.AppendUint64(b, h.id)
	b = binary.LittleEndian.AppendUint64(b, h.knows)
	for _, n := range h.taken {
		b = binary.LittleEndian.AppendUint32(b, n)
	}
	return frame{typeHello, b}
}

func parseHello(b []byte) (hello, error) {
	switch {
	case binary.LittleEndian.Uint32(b) != version:
		return hello{}, errVersion
	case len(b) != helloSize:
		return hello{}, errWrong
	}
	h := hello{version: binary.LittleEndian.Uint32(b), id: binary.LittleEndian.Uint64(b[4:]),
		knows: binary.LittleEndian.Uint64(b[12:])}
	for i := range h.taken {
		h.taken[i] = binary.LittleEndian.Uint32(b[20+4*i:])
	}
	if h.id == 0 {
		return hello{}, errWrong
	}
	return h, nil
}

// state is the emulator's word of the link: whether the bus is out of reset, the configuration registers, and a counter that
// moves as the firmware restarts or resets the controller.
type state struct {
	released    bool
	peripheral  uint32
	wires       uint32
	oob         uint32
	flash       uint32
	controllers uint32
}

func parseState(b []byte) state {
	at := func(i int) uint32 { return binary.LittleEndian.Uint32(b[4*i:]) }
	return state{released: at(0)&1 != 0, peripheral: at(2), wires: at(3), oob: at(4), flash: at(5), controllers: at(7)}
}

func configure(offset uint16, value uint32) frame {
	b := binary.LittleEndian.AppendUint16(nil, offset)
	return frame{typeConfig, binary.LittleEndian.AppendUint32(b, value)}
}

// taken answers message number of channel c.
func taken(c channel, number uint32) frame {
	return frame{typeTaken, binary.LittleEndian.AppendUint32([]byte{c.code(), 0}, number)}
}
