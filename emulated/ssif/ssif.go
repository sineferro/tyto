// SPDX-License-Identifier: BSD-3-Clause

// Package ssif holds the blocks of IPMI over SMBus, as a host sends a request to a controller and reads its answer: the
// blocks a request is cut into, and the one decode path that puts an answer's blocks together.
//
// A request of up to 32 bytes is one block; a longer one is a first block of 32, middle blocks of 32 and a last of 1 to 32. An
// answer of up to 32 bytes is one block. A longer one comes in blocks of 32 bytes that a read of the first kind starts, which
// has the marker 0x00 0x01 and 30 bytes of the message, and reads of the second kind go on with: each has a block number from 0
// and 31 bytes, and the last has the number 0xFF and 0 to 31 bytes. No message holds more than MaxMessage bytes. Errors are
// fixed words that quote none of the blocks.
package ssif

import "errors"

// The SMBus commands of the blocks.
const (
	Write      byte = 2 // a request of one block
	WriteStart byte = 6 // the first of several
	WriteMid   byte = 7 // a middle one
	WriteEnd   byte = 8 // the last
	Read       byte = 3 // an answer's first, or only, block
	ReadMore   byte = 9 // a later block of an answer
)

const (
	// Block is the most bytes of a block.
	Block = 32
	// MaxMessage is the most bytes of a request or an answer.
	MaxMessage = 255
	lastBlock  = 0xff
)

var (
	// ErrLength is a request that is shorter than a netfn and a command, or longer than MaxMessage.
	ErrLength = errors.New("ssif: a request has a length no message has")
	// ErrEmpty is an answer's block of no bytes: the controller has none to give.
	ErrEmpty = errors.New("ssif: the answer is empty")
	// ErrBlock is a block of an answer that no answer has there: of the wrong size, out of order, or after the last.
	ErrBlock = errors.New("ssif: a block of the answer is out of place")
	// ErrTooLong is an answer over MaxMessage.
	ErrTooLong = errors.New("ssif: the answer is over the bound")
)

// Part is one write: the SMBus command and the block's data, at most Block bytes.
type Part struct {
	Cmd  byte
	Data []byte
}

// Parts is the writes that send msg: its netfn and LUN byte, its command and its data.
func Parts(msg []byte) ([]Part, error) {
	if len(msg) < 2 || len(msg) > MaxMessage {
		return nil, ErrLength
	}
	if len(msg) <= Block {
		return []Part{{Write, msg}}, nil
	}
	var out []Part
	for len(msg) > 0 {
		n := min(len(msg), Block)
		cmd := WriteMid
		switch {
		case len(out) == 0:
			cmd = WriteStart
		case len(msg) == n:
			cmd = WriteEnd
		}
		out = append(out, Part{cmd, msg[:n]})
		msg = msg[n:]
	}
	return out, nil
}

// Answer puts the blocks of an answer together.
type Answer struct {
	msg   []byte
	more  bool // the answer goes on with reads of the second kind
	next  byte // the number the next block has
	ended bool
}

// Start takes the answer's first block, as a read of the first kind gave it. It says whether the answer is whole.
func (a *Answer) Start(block []byte) (bool, error) {
	*a = Answer{}
	switch {
	case len(block) == 0:
		return false, ErrEmpty
	case len(block) > Block:
		return false, ErrBlock
	case len(block) == Block && block[0] == 0 && block[1] == 1:
		a.msg, a.more = append(a.msg, block[2:]...), true
		return false, nil
	case len(block) < 3: // a netfn, a command and a completion code
		return false, ErrBlock
	}
	a.msg, a.ended = append(a.msg, block...), true
	return true, nil
}

// Next takes a later block of the answer, as a read of the second kind gave it. It says whether the answer is whole.
func (a *Answer) Next(block []byte) (bool, error) {
	switch {
	case !a.more || a.ended || len(block) == 0 || len(block) > Block:
		return false, ErrBlock
	case block[0] == lastBlock:
	case block[0] != a.next || len(block) != Block:
		return false, ErrBlock
	}
	if len(a.msg)+len(block)-1 > MaxMessage {
		return false, ErrTooLong
	}
	a.msg = append(a.msg, block[1:]...)
	if block[0] == lastBlock {
		a.ended = true
		return true, nil
	}
	a.next++
	return false, nil
}

// Message is the answer once it is whole: its netfn and LUN byte, its command, its completion code and its data.
func (a *Answer) Message() []byte { return a.msg }
