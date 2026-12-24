// SPDX-License-Identifier: BSD-3-Clause

// Package bmcext is the byte stream of QEMU's external IPMI controller, over which a guest's requests reach a program and its
// answers go back. The stream is frames, each ended by a marker: a message ends in 0xA0 and holds a one-byte id, the IPMI
// message and a checksum that makes the sum of the frame zero; a command of the device itself ends in 0xA1. A byte that is a
// marker or the escape, 0xAA, is sent as the escape and the byte with its fifth bit set.
//
// One decode path reads every frame, bounded as the emulator bounds what it takes: a frame over MaxFrame bytes is dropped whole,
// and the stream goes on after it. Errors are fixed words that quote none of the stream.
package bmcext

import (
	"bufio"
	"errors"
	"io"
)

const (
	endMessage = 0xA0
	endCommand = 0xA1
	escape     = 0xAA
	escaped    = 0x10 // the bit that an escaped byte has set, and the escape's partner has cleared

	// MaxMessage is the most an IPMI message holds, the emulator's own bound.
	MaxMessage = 300
	// MaxFrame is the most bytes of a frame, once unescaped: its id, its message and its checksum.
	MaxFrame   = MaxMessage + 2
	minMessage = 2 // a message holds at least its netfn and its command
)

var (
	// ErrFrame is a frame that ends inside an escape.
	ErrFrame = errors.New("bmcext: a frame ends inside an escape")
	// ErrTooLong is a frame over the bound, dropped whole.
	ErrTooLong = errors.New("bmcext: a frame is over the bound")
	// ErrChecksum is a message whose bytes do not sum to zero.
	ErrChecksum = errors.New("bmcext: a message does not sum to zero")
	// ErrShort is a message too short to hold an id, a netfn, a command and a checksum.
	ErrShort = errors.New("bmcext: a message is too short")
)

// Frame is what one marker ended: the bytes before it, unescaped, and which marker it was.
type Frame struct {
	Command bool
	Data    []byte
}

// Reader reads frames from a stream.
type Reader struct {
	r *bufio.Reader
}

// NewReader is a Reader of r.
func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 4096)} }

// Next reads the next frame. A frame that is malformed or over the bound is an error that leaves the stream at the start of
// the next: ErrFrame or ErrTooLong, and the caller may read on. Any other error is the stream's, and ends it.
func (r *Reader) Next() (Frame, error) {
	var data []byte
	inEscape, over := false, false
	for {
		b, err := r.r.ReadByte()
		if err != nil {
			return Frame{}, err
		}
		switch b {
		case endMessage, endCommand:
			switch {
			case over:
				return Frame{}, ErrTooLong
			case inEscape:
				return Frame{}, ErrFrame
			}
			return Frame{Command: b == endCommand, Data: data}, nil
		case escape:
			inEscape = true
		default:
			if inEscape {
				b &^= escaped
				inEscape = false
			}
			if len(data) >= MaxFrame {
				over = true
				continue
			}
			data = append(data, b)
		}
	}
}

// Append is the frame f as the stream carries it, added to dst.
func Append(dst []byte, f Frame) []byte {
	for _, b := range f.Data {
		if b == endMessage || b == endCommand || b == escape {
			dst = append(dst, escape)
			b |= escaped
		}
		dst = append(dst, b)
	}
	if f.Command {
		return append(dst, endCommand)
	}
	return append(dst, endMessage)
}

// Message is an IPMI message with the id that the emulator numbered it by, which its answer carries. A request's Body is the
// netfn and LUN byte, the command and the data; an answer's is the netfn and LUN byte, the command, the completion code and
// the data.
type Message struct {
	ID   byte
	Body []byte
}

func sum(id byte, body []byte) byte {
	s := id
	for _, b := range body {
		s += b
	}
	return s
}

// Parse is the message a message frame holds.
func Parse(data []byte) (Message, error) {
	if len(data) < 2+minMessage {
		return Message{}, ErrShort
	}
	if sum(0, data) != 0 {
		return Message{}, ErrChecksum
	}
	return Message{ID: data[0], Body: data[1 : len(data)-1]}, nil
}

// Frame is the message as a frame, with the checksum that makes it sum to zero.
func (m Message) Frame() Frame {
	data := make([]byte, 0, len(m.Body)+2)
	data = append(append(data, m.ID), m.Body...)
	return Frame{Data: append(data, -sum(0, data))}
}
