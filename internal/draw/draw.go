// SPDX-License-Identifier: BSD-3-Clause

// Package draw is the node's seeded draws: the same seed and the same words always give the same number.
package draw

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

// Unit is the draw keyed by seed over the words, joined by a zero byte, in [0, 1).
func Unit(seed []byte, words ...string) float64 {
	h := hmac.New(sha256.New, seed)
	h.Write([]byte(strings.Join(words, "\x00")))
	return float64(binary.BigEndian.Uint64(h.Sum(nil))>>11) / (1 << 53)
}
