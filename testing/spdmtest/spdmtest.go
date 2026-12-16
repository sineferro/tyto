// SPDX-License-Identifier: BSD-3-Clause

// Package spdmtest reads signed measurements as a requester does: an SPDM 1.2 measurement log, VCA then
// GET_MEASUREMENTS requests and their MEASUREMENTS responses, the last alone signed. It holds its own literal for every
// field it checks, taken from the SPDM specification, so that a test reads what tyto writes without tyto's encoder.
package spdmtest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/binary"
	"errors"
)

// ErrTranscript is a transcript that is not an SPDM 1.2 measurement log this reader takes, or whose signature fails.
var ErrTranscript = errors.New("spdmtest: no measurement log this requester takes")

// Block is one DMTF measurement block: its index, its value type, and its digest.
type Block struct {
	Index, Type int
	Digest      []byte
}

// Evidence is what the requester read: the measurement hash the responder selected, the index each request asked for,
// the blocks of every response in order, the nonce and slot of the signed request, each response's responder nonce,
// and the largest message the responder said it takes.
type Evidence struct {
	MeasurementHash uint32
	Asked           []int
	Blocks          []Block
	Nonce           []byte
	Slot            int
	Responder       [][]byte
	MaxMessage      int
}

// The negotiation a requester tyto's test CA answers holds: SPDM 1.2 alone, the DMTF measurement specification,
// Ed25519 (BaseAsymAlgo byte 1 bit 2) and SHA-384 (BaseHashAlgo bit 1), with no extended algorithms.
var (
	getVersion = []byte{0x10, 0x84, 0x00, 0x00}
	version    = []byte{0x10, 0x04, 0x00, 0x00, 0x00, 0x01, 0x00, 0x12}
	negotiate  = []byte{0x12, 0xe3, 0x00, 0x00, 0x20, 0x00, 0x01, 0x00, 0x00, 0x04, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00,
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	algorithmsHead = []byte{0x12, 0x63, 0x00, 0x00, 0x24, 0x00, 0x01, 0x00}
	algorithmsTail = []byte{0x00, 0x04, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	// The digest length of each MeasurementHashAlgo a responder may select: SHA-256, SHA-384, SHA-512.
	digestLengths = map[uint32]int{0x02: 32, 0x04: 48, 0x08: 64}
)

// signingPrefix is the 100-byte combined prefix an SPDM 1.2 responder signs its measurements under: the version text
// four times, a zero byte and zero padding, then the responder's context.
var signingPrefix = []byte("dmtf-spdm-v1.2.*dmtf-spdm-v1.2.*dmtf-spdm-v1.2.*dmtf-spdm-v1.2.*" +
	"\x00\x00\x00\x00\x00\x00responder-measurements signing")

type cursor struct {
	b   []byte
	at  int
	bad bool
}

func (c *cursor) next(n int) []byte {
	if c.bad || n < 0 || len(c.b)-c.at < n {
		c.bad = true
		return make([]byte, max(n, 0))
	}
	c.at += n
	return c.b[c.at-n : c.at]
}

func (c *cursor) is(want []byte) { c.bad = c.bad || !bytes.Equal(c.next(len(want)), want) }

// capabilities reads a capabilities message of code with flags, and gives its DataTransferSize, which must equal its
// MaxSPDMmsgSize and be at least the smallest SPDM 1.2 allows.
func (c *cursor) capabilities(code byte, flags uint32) int {
	m := c.next(20)
	size := binary.LittleEndian.Uint32(m[12:])
	c.bad = c.bad || !bytes.Equal(m[:8], []byte{0x12, code, 0, 0, 0, 0, 0, 0}) ||
		binary.LittleEndian.Uint32(m[8:]) != flags || size < 42 || binary.LittleEndian.Uint32(m[16:]) != size
	return int(size)
}

// Read reads raw as a requester that trusts pub, and fails on any message out of its form, any message larger than
// its receiver said it takes, and a signature pub did not make over the log.
func Read(raw []byte, pub ed25519.PublicKey) (Evidence, error) {
	c := &cursor{b: raw}
	var e Evidence
	c.is(getVersion)
	c.is(version)
	requester := c.capabilities(0xe1, 0)
	// The responder holds certificates (CERT_CAP) and signs measurements (MEAS_CAP 10b).
	e.MaxMessage = c.capabilities(0x61, 0x02|0x10)
	c.is(negotiate)
	c.is(algorithmsHead)
	e.MeasurementHash = binary.LittleEndian.Uint32(c.next(4))
	c.is(algorithmsTail)
	size, ok := digestLengths[e.MeasurementHash]
	if c.bad || !ok {
		return e, ErrTranscript
	}
	for signed := false; !signed; {
		start := c.at
		head := c.next(4)
		if c.bad || head[0] != 0x12 || head[1] != 0xe0 || head[2] > 1 || head[3] == 0 {
			return e, ErrTranscript
		}
		signed = head[2] == 1
		e.Asked = append(e.Asked, int(head[3]))
		slot := 0
		if signed {
			e.Nonce = c.next(32)
			if slot = int(c.next(1)[0]); slot > 7 {
				return e, ErrTranscript
			}
			e.Slot = slot
		}
		if c.at-start > requester {
			return e, ErrTranscript
		}
		start = c.at
		resp := c.next(8)
		n, length := int(resp[4]), int(resp[5])|int(resp[6])<<8|int(resp[7])<<16
		if c.bad || !bytes.Equal(resp[:4], []byte{0x12, 0x60, 0x00, byte(slot)}) {
			return e, ErrTranscript
		}
		record := &cursor{b: c.next(length)}
		last := 0
		for range n {
			bh := record.next(4)
			value := record.next(int(binary.LittleEndian.Uint16(bh[2:])))
			index := int(bh[0])
			if record.bad || index <= last || index == 0xff || bh[1] != 0x01 || len(value) != 3+size || value[0]&0x80 != 0 ||
				value[0] > 7 || int(binary.LittleEndian.Uint16(value[1:])) != size ||
				head[3] != 0xff && (n != 1 || index != int(head[3])) {
				return e, ErrTranscript
			}
			last = index
			e.Blocks = append(e.Blocks, Block{Index: index, Type: int(value[0]), Digest: value[3:]})
		}
		e.Responder = append(e.Responder, c.next(32))
		c.is([]byte{0x00, 0x00})
		if signed {
			c.next(ed25519.SignatureSize)
		}
		if c.bad || n == 0 || record.at != len(record.b) || c.at-start > e.MaxMessage {
			return e, ErrTranscript
		}
	}
	if c.at != len(raw) {
		return e, ErrTranscript
	}
	l2 := raw[:len(raw)-ed25519.SignatureSize]
	sum := sha512.Sum384(l2)
	if !ed25519.Verify(pub, append(bytes.Clone(signingPrefix), sum[:]...), raw[len(l2):]) {
		return e, ErrTranscript
	}
	return e, nil
}
