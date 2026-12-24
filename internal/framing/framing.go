// SPDX-License-Identifier: BSD-3-Clause

// Package framing writes the words that the simulator takes a keyed hash of, so that no two lists of words are hashed as
// one message. Its bytes are part of what a seed means: change them, and every draw from a given seed changes. The
// pseudonyms of package identity frame theirs alike, with a function of their own.
package framing

import (
	"crypto/hmac"
	"crypto/sha256"
	"strconv"
)

// Message is fields one after another, each as its length in decimal, a colon and its bytes.
func Message(fields ...string) []byte {
	var m []byte
	for _, f := range fields {
		m = strconv.AppendInt(m, int64(len(f)), 10)
		m = append(append(m, ':'), f...)
	}
	return m
}

// Seed is the seed for the draws that words name, taken from seed.
func Seed(seed []byte, words ...string) []byte {
	h := hmac.New(sha256.New, seed)
	h.Write(Message(words...))
	return h.Sum(nil)
}
