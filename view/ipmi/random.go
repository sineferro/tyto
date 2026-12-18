// SPDX-License-Identifier: BSD-3-Clause

package ipmi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"

	"github.com/sineferro/tyto/internal/ipmi"
)

// stream is where every id, random number and initialization vector comes from: the same bytes for the same seed, and the
// system's entropy where there is none.
type stream struct{ ctr cipher.Stream }

func newStream(seed []byte) *stream {
	if len(seed) == 0 {
		return &stream{}
	}
	// Under a label, so that nothing else made of the same seed shares these numbers.
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte("tyto view/ipmi numbers"))
	block, _ := aes.NewCipher(mac.Sum(nil))                           // a 32-byte key is always valid
	return &stream{cipher.NewCTR(block, make([]byte, aes.BlockSize))} //nolint:gosec // one stream for a key, never restarted
}

// fill draws as many bytes as b, which is all zeros, has.
func (s *stream) fill(b []byte) {
	if s.ctr == nil {
		_, _ = rand.Read(b) // which does not fail
		return
	}
	s.ctr.XORKeyStream(b, b)
}

func (s *stream) block() (b [16]byte) {
	s.fill(b[:])
	return b
}

func (s *stream) uint32() uint32 {
	var b [4]byte
	s.fill(b[:])
	return binary.LittleEndian.Uint32(b[:])
}

// key is a password that nobody has, for the code of a user that is not to be told from one whose password is wrong.
func (s *stream) key() ipmi.Key {
	var b [20]byte
	s.fill(b[:])
	k, _ := ipmi.NewKey(b[:]) // which refuses only a longer one
	return k
}
