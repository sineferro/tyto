// SPDX-License-Identifier: BSD-3-Clause

package i2c

import (
	"errors"
	"io"
)

// ErrFrame is a request that is none of the six the emulator sends.
var ErrFrame = errors.New("i2c: a request outside the protocol")

// Device is a part as a transfer meets it. Each method answers from what the part holds and returns at once: the emulator is
// held up, with the guest's processor and every timer, until it does.
type Device interface {
	// Start is the start of a transfer, or its repeat, to read or to write; false refuses it.
	Start(read bool) bool
	// Write is a byte the controller writes; false refuses it.
	Write(b byte) bool
	// Read is the byte the controller reads.
	Read() byte
}

// stopper is a part that acts on what a transfer left once it stops.
type stopper interface{ Stop() }

// repeater is a part that acts on what a transfer left at a repeated start too, which ends it as a stop does.
type repeater interface{ Repeat() }

// The requests of the emulator: two bytes, the first the step of the transfer and the second the byte written, or 0.
const (
	startWrite = 'W'
	startRead  = 'R'
	write      = 'w'
	read       = 'r'
	nak        = 'n'
	stop       = 'p'

	ack    = 0
	refuse = 1
	// idle is what a read gives where nothing drives the bus: after a start the part refused.
	idle = 0xff
)

// Serve answers the requests that arrive on conn, a connection of the emulator's socket for one part, until it ends. Each start
// and each byte written is answered by one byte, each byte read by the byte, and the refusal of a byte read and the stop by
// none. The bytes that follow a start the part refused are answered too, since the emulator may still send them. It returns
// io.EOF where the connection ended between two requests.
func Serve(conn io.ReadWriter, d Device) error {
	var req [2]byte
	open := false
	for {
		if _, err := io.ReadFull(conn, req[:]); err != nil {
			return err
		}
		var answer byte
		switch req[0] {
		case startWrite, startRead:
			if r, ok := d.(repeater); ok && open {
				r.Repeat()
			}
			open = d.Start(req[0] == startRead)
			answer = status(open)
		case write:
			answer = status(open && d.Write(req[1]))
		case read:
			answer = idle
			if open {
				answer = d.Read()
			}
		case nak:
			continue
		case stop:
			if s, ok := d.(stopper); ok {
				s.Stop()
			}
			open = false
			continue
		default:
			return ErrFrame
		}
		if _, err := conn.Write([]byte{answer}); err != nil {
			return err
		}
	}
}

func status(ok bool) byte {
	if ok {
		return ack
	}
	return refuse
}
