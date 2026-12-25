// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"

	"github.com/sineferro/roost/ipmi"
)

const keySize = 20

// authenticationHash is the hash of each authentication algorithm, which is also the one of the session's keys, and the
// size that the integrity check value of RAKP Message 4 keeps of it.
func authenticationHash(a ipmi.Authentication) (newHash func() hash.Hash, size int) {
	switch a {
	case ipmi.AuthenticationHMACSHA1:
		return sha1.New, 12
	case ipmi.AuthenticationHMACMD5:
		return md5.New, 16
	case ipmi.AuthenticationHMACSHA256:
		return sha256.New, 16
	}
	return nil, 0
}

func integrityHash(i ipmi.Integrity) (newHash func() hash.Hash, size int) {
	switch i {
	case ipmi.IntegrityHMACSHA1:
		return sha1.New, 12
	case ipmi.IntegrityHMACMD5:
		return md5.New, 16
	case ipmi.IntegrityHMACSHA256:
		return sha256.New, 16
	}
	return nil, 0
}

// Serves says whether every algorithm of a suite is one that a Handshake and its Cipher compute.
func Serves(s ipmi.Suite) bool {
	authentication, _ := authenticationHash(s.Authentication)
	integrity, _ := integrityHash(s.Integrity)
	return (authentication != nil || s.Authentication == ipmi.AuthenticationNone) &&
		(integrity != nil || s.Integrity == ipmi.IntegrityNone) &&
		(s.Confidentiality == ipmi.ConfidentialityNone || s.Confidentiality == ipmi.ConfidentialityAESCBC128)
}

// Key is a user's password or a BMC key. It prints as a fixed word, wherever it is held. The zero Key is the null
// password, and the null BMC key, which stands for none.
type Key struct {
	// A func, since fmt prints the unexported fields of whatever holds a Key without calling a method on them, and
	// follows a pointer under a verb that is not for one.
	get func() *[keySize]byte
}

// Format writes the fixed word under every verb.
func (Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "ipmi.Key") }

// NewKey makes a Key of at most 20 bytes, which it copies. A longer one is refused rather than cut.
func NewKey(secret []byte) (Key, error) {
	if len(secret) > keySize {
		return Key{}, ErrKeyLength
	}
	k := new([keySize]byte)
	copy(k[:], secret)
	return Key{func() *[keySize]byte { return k }}, nil
}

// bytes is the key padded with zeros to 20 bytes, as the specification pads a short one.
func (k Key) bytes() []byte {
	if k.get == nil {
		return make([]byte, keySize)
	}
	return k.get()[:]
}

// IsZero says that the Key was never set, where one made of an empty password was.
func (k Key) IsZero() bool { return k.get == nil }

func (k Key) null() bool { return k.get == nil || *k.get() == [keySize]byte{} }

// Handshake is what both ends of a session setup know once RAKP Message 1 is answered. Its methods refuse a Suite that
// ipmi.LookupSuite does not give or that Serves does not take, and a User over 16 bytes. A Suite that was never set is
// suite 0, under which every code is empty, and only the empty code verifies.
type Handshake struct {
	Suite                                   ipmi.Suite
	ConsoleID, SystemID                     uint32
	ConsoleRandom, SystemRandom, SystemGUID [16]byte
	Role                                    Role // as RAKP Message 1 carried it, reserved bits included
	User                                    string
}

func (h Handshake) check() error {
	if s, ok := ipmi.LookupSuite(h.Suite.ID); !ok || s != h.Suite || !Serves(s) {
		return unserved("cipher suite")
	}
	if len(h.User) > maxName {
		return ErrNameLength
	}
	return nil
}

// mac is the authentication algorithm's HMAC of the parts, which is empty under ipmi.AuthenticationNone.
func (h Handshake) mac(key []byte, parts ...[]byte) []byte {
	newHash, _ := authenticationHash(h.Suite.Authentication)
	if newHash == nil {
		return nil
	}
	m := hmac.New(newHash, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

func le32(n uint32) []byte { return binary.LittleEndian.AppendUint32(nil, n) }

// nameField is the role and user name, as the codes of messages 2 and 3 and the session integrity key cover them.
func (h Handshake) nameField() []byte {
	return append([]byte{byte(h.Role), byte(len(h.User) & 0xff)}, h.User...)
}

// sik is the session integrity key, which the BMC key makes unless it is null, and then the user's key.
func (h Handshake) sik(user, bmc Key) []byte {
	if bmc.null() {
		bmc = user
	}
	return h.mac(bmc.bytes(), h.ConsoleRandom[:], h.SystemRandom[:], h.nameField())
}

// RAKP2Code is the code of RAKP Message 2, by which the managed system shows that it holds the user's key. It is empty
// under ipmi.AuthenticationNone, as the codes of the other messages are.
func (h Handshake) RAKP2Code(user Key) ([]byte, error) {
	if err := h.check(); err != nil {
		return nil, err
	}
	return h.mac(user.bytes(), le32(h.ConsoleID), le32(h.SystemID), h.ConsoleRandom[:], h.SystemRandom[:], h.SystemGUID[:],
		h.nameField()), nil
}

// RAKP3Code is the code of RAKP Message 3, by which the console shows that it holds the user's key.
func (h Handshake) RAKP3Code(user Key) ([]byte, error) {
	if err := h.check(); err != nil {
		return nil, err
	}
	return h.mac(user.bytes(), h.SystemRandom[:], le32(h.ConsoleID), h.nameField()), nil
}

// RAKP4Code is the integrity check value of RAKP Message 4, by which the managed system shows that it made the same
// session keys. A null bmc key leaves the user's key to make them.
func (h Handshake) RAKP4Code(user, bmc Key) ([]byte, error) {
	if err := h.check(); err != nil {
		return nil, err
	}
	_, size := authenticationHash(h.Suite.Authentication)
	return h.mac(h.sik(user, bmc), h.ConsoleRandom[:], le32(h.SystemID), h.SystemGUID[:])[:size], nil
}

func verify(code, want []byte, err error) error {
	if err != nil {
		return err
	}
	if !hmac.Equal(code, want) {
		return ErrIntegrity
	}
	return nil
}

// VerifyRAKP2 refuses with ErrIntegrity a code that is not the RAKP2Code, comparing in constant time.
func (h Handshake) VerifyRAKP2(code []byte, user Key) error {
	want, err := h.RAKP2Code(user)
	return verify(code, want, err)
}

// VerifyRAKP3 refuses with ErrIntegrity a code that is not the RAKP3Code, comparing in constant time.
func (h Handshake) VerifyRAKP3(code []byte, user Key) error {
	want, err := h.RAKP3Code(user)
	return verify(code, want, err)
}

// VerifyRAKP4 refuses with ErrIntegrity a code that is not the RAKP4Code, comparing in constant time.
func (h Handshake) VerifyRAKP4(code []byte, user, bmc Key) error {
	want, err := h.RAKP4Code(user, bmc)
	return verify(code, want, err)
}

// Cipher makes the session's keys.
func (h Handshake) Cipher(user, bmc Key) (Cipher, error) {
	if err := h.check(); err != nil {
		return Cipher{}, err
	}
	s := &sessionKeys{suite: h.Suite}
	if sik := h.sik(user, bmc); sik != nil {
		s.integrity = h.mac(sik, bytes.Repeat([]byte{1}, 20))
		s.confidentiality = h.mac(sik, bytes.Repeat([]byte{2}, 20))
	}
	return Cipher{func() *sessionKeys { return s }}, nil
}
