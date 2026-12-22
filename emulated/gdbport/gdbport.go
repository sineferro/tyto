// SPDX-License-Identifier: BSD-3-Clause

// Package gdbport writes an emulated machine's physical memory through its debug port, which speaks the remote protocol of
// gdb.
package gdbport

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Word is a 32-bit value and the physical address it is written at.
type Word struct{ At, Value uint32 }

// ErrReply is an answer that is not the protocol's, or not the one a command has. It quotes nothing of what was answered.
var ErrReply = errors.New("gdbport: the debug port answered other than expected")

// maxReply bounds what is read for one reply: its bytes, and the acknowledgements before it.
const maxReply = 4096

// Poke writes each word on the port at conn, and detaches, which lets the machine run. It waits for each answer with no bound
// of its own: the caller bounds it by closing conn.
func Poke(conn io.ReadWriter, words []Word) error {
	r := bufio.NewReaderSize(conn, 512)
	ask := func(packet string, ok bool) error {
		var sum byte
		for i := range len(packet) {
			sum += packet[i]
		}
		if _, err := fmt.Fprintf(conn, "$%s#%02x", packet, sum); err != nil {
			return err
		}
		got, err := reply(r)
		if err != nil {
			return err
		}
		if _, err := conn.Write([]byte("+")); err != nil {
			return err
		}
		if ok && got != "OK" {
			return ErrReply
		}
		return nil
	}
	if err := ask("?", false); err != nil {
		return err
	}
	if err := ask("Qqemu.PhyMemMode:1", true); err != nil {
		return err
	}
	for _, w := range words {
		b := binary.LittleEndian.AppendUint32(nil, w.Value)
		if err := ask(fmt.Sprintf("M%x,4:%x", w.At, b), true); err != nil {
			return err
		}
	}
	return ask("D", true)
}

// reply reads the next packet of the port, past the acknowledgements before it.
func reply(r *bufio.Reader) (string, error) {
	for n := 0; ; n++ {
		b, err := r.ReadByte()
		switch {
		case err != nil:
			return "", err
		case b == '$':
		case b == '+' && n < maxReply:
			continue
		default:
			return "", ErrReply
		}
		break
	}
	var body []byte
	var sum byte
	for {
		b, err := r.ReadByte()
		switch {
		case err != nil:
			return "", err
		case b == '#':
			digits := make([]byte, 2)
			if _, err := io.ReadFull(r, digits); err != nil {
				return "", err
			}
			if want, err := strconv.ParseUint(string(digits), 16, 8); err != nil || byte(want) != sum {
				return "", ErrReply
			}
			return string(body), nil
		case len(body) == maxReply:
			return "", ErrReply
		}
		body = append(body, b)
		sum += b
	}
}
