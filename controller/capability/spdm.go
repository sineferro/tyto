// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"crypto/sha512"
	"slices"
	"strings"
)

// The SPDM 1.2 exchange a part's signed measurements hold: its codes, and the algorithms the test CA negotiates, SHA-384
// over the transcript and Ed25519 for the signature, as their BaseHashAlgo and BaseAsymAlgo bits.
const (
	spdm10, spdm12      = 0x10, 0x12
	getVersion          = 0x84
	versionCode         = 0x04
	getCapabilities     = 0xe1
	capabilitiesCode    = 0x61
	negotiateAlgorithms = 0xe3
	algorithmsCode      = 0x63
	getMeasurements     = 0xe0
	measurementsCode    = 0x60
	hashSHA384          = 0x02
	asymEd25519         = 0x400
	measDMTF            = 0x01
	nonceSize           = 32
	allIndices          = 255
	// The responder's capabilities: it holds certificates and signs measurements.
	responderCaps = 0x02 | 0x02<<3
	// The largest message either side takes: above the largest response, all 254 blocks of SHA-512 signed.
	maxMessage = 1 << 15
)

// vca is the transcript's opening: GET_VERSION and VERSION at 1.2 alone, GET_CAPABILITIES and CAPABILITIES, and
// NEGOTIATE_ALGORITHMS and ALGORITHMS selecting the DMTF measurement specification, meas as the measurements' hash,
// SHA-384 and Ed25519.
func vca(meas uint32) []byte {
	b := []byte{spdm10, getVersion, 0, 0}
	b = append(b, spdm10, versionCode, 0, 0, 0, 1, 0x00, spdm12)
	b = append(capabilities(append(b, spdm12, getCapabilities, 0, 0), 0), spdm12, capabilitiesCode, 0, 0)
	b = capabilities(b, responderCaps)
	b = le(append(b, spdm12, negotiateAlgorithms, 0, 0), 32, 2)
	b = le(le(append(b, measDMTF, 0), asymEd25519, 4), hashSHA384, 4)
	b = append(b, make([]byte, 16)...)
	b = le(append(b, spdm12, algorithmsCode, 0, 0), 36, 2)
	b = le(le(le(append(b, measDMTF, 0), int(meas), 4), asymEd25519, 4), hashSHA384, 4)
	return append(b, make([]byte, 16)...)
}

// capabilities is b with a capabilities message's body after its header: no timeout, flags, and the largest message.
func capabilities(b []byte, flags int) []byte {
	return le(le(le(append(b, 0, 0, 0, 0), flags, 4), maxMessage, 4), maxMessage, 4)
}

// block is a DMTF measurement block: its index, its value type, and its digest.
type block struct {
	index, kind int
	digest      []byte
}

// signedMeasurements is the SPDM 1.2 transcript of asking for blocks: the opening, then a GET_MEASUREMENTS and its
// MEASUREMENTS for each block in the order given, the last alone signed, or one for all where all is set. Each
// response holds the responder's nonce nonces gives it; the signature is sign's, over L2, the whole transcript but the
// signature.
func signedMeasurements(meas uint32, blocks []block, all bool, nonce []byte, slot int, nonces func(int) []byte,
	sign func([]byte) []byte) []byte {
	b := vca(meas)
	// A response holding several blocks holds them in index order.
	asks := [][]block{slices.SortedFunc(slices.Values(blocks), func(x, y block) int { return x.index - y.index })}
	if !all {
		asks = asks[:0]
		for _, x := range blocks {
			asks = append(asks, []block{x})
		}
	}
	for i, ask := range asks {
		param := allIndices
		if !all {
			param = ask[0].index
		}
		last := i == len(asks)-1
		if !last {
			b = le(append(b, spdm12, getMeasurements, 0), param, 1)
			b = measurementsOf(append(b, spdm12, measurementsCode, 0, 0), ask, nonces(i))
			continue
		}
		b = le(append(b, spdm12, getMeasurements, 1), param, 1)
		b = le(append(b, nonce...), slot, 1)
		b = measurementsOf(le(append(b, spdm12, measurementsCode, 0), slot, 1), ask, nonces(i))
	}
	h := sha512.Sum384(b)
	return append(b, sign(append(spdmPrefix(), h[:]...))...)
}

// measurementsOf is b with a MEASUREMENTS response's body after its header: the blocks, the responder's nonce, and no
// opaque data.
func measurementsOf(b []byte, blocks []block, nonce []byte) []byte {
	var record []byte
	for _, x := range blocks {
		record = append(record, blockOf(x)...)
	}
	b = le(le(b, len(blocks), 1), len(record), 3)
	return le(append(append(b, record...), nonce...), 0, 2)
}

// blockOf is x as a measurement block of the DMTF measurement specification, its value a digest.
func blockOf(x block) []byte {
	b := le(le(nil, x.index, 1), measDMTF, 1)
	b = le(le(le(b, 3+len(x.digest), 2), x.kind, 1), len(x.digest), 2)
	return append(b, x.digest...)
}

// le is b with n appended in width bytes, little-endian: every n here is bounded to its width where it is read.
func le(b []byte, n, width int) []byte {
	for i := range width {
		b = append(b, byte(n>>(8*i))) //nolint:gosec // the low byte is the one meant
	}
	return b
}

// spdmPrefix is the combined prefix an SPDM 1.2 responder signs its measurements under, before the transcript's hash.
func spdmPrefix() []byte {
	const context = "responder-measurements signing"
	p := []byte(strings.Repeat("dmtf-spdm-v1.2.*", 4))
	p = append(p, make([]byte, 36-len(context))...)
	return append(p, context...)
}
