// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"fmt"
	"io"
	"slices"

	"github.com/sineferro/tyto/internal/ipmi"
)

// Cipher protects the packets of one session, in both directions, as its cipher suite says. Like a Key, it prints as a
// fixed word. A Handshake makes it; the zero Cipher refuses every packet with ErrProtection.
type Cipher struct {
	keys func() *sessionKeys // a func for the reason a Key holds its bytes in one
}

type sessionKeys struct {
	suite                      ipmi.Suite
	integrity, confidentiality []byte // K1 and K2
}

// Format writes the fixed word under every verb.
func (Cipher) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "ipmi.Cipher") }

// code is the authentication code of the signed bytes, cut to the length the integrity algorithm keeps.
func (k *sessionKeys) code(signed []byte) []byte {
	newHash, size := integrityHash(k.suite.Integrity)
	m := hmac.New(newHash, k.integrity)
	m.Write(signed)
	return m.Sum(nil)[:size]
}

func (k *sessionKeys) block() cipher.Block {
	b, err := aes.NewCipher(k.confidentiality[:16])
	if err != nil {
		panic(err) // unreachable: the key is 16 bytes or more
	}
	return b
}

func (k *sessionKeys) encrypted() bool     { return k.suite.Confidentiality != ipmi.ConfidentialityNone }
func (k *sessionKeys) authenticated() bool { return k.suite.Integrity != ipmi.IntegrityNone }

// Protects says whether the packets of the session are encrypted and authenticated. The zero Cipher has no packets.
func (c Cipher) Protects() (encrypted, authenticated bool) {
	if c.keys == nil {
		return false, false
	}
	keys := c.keys()
	return keys.encrypted(), keys.authenticated()
}

// Seal writes the datagram of a packet of the session, of no more than the 65507 bytes that UDP carries over IPv4. The
// packet must have a session id, a sequence number and a payload, and no protection of its own. iv is the initialization
// vector of an encrypted packet, which no two may share; a suite without encryption ignores it.
func (c Cipher) Seal(p Packet, iv [16]byte) ([]byte, error) {
	if c.keys == nil {
		return nil, ErrProtection
	}
	keys := c.keys()
	if p.Encrypted || p.Authenticated || len(p.Signed)+len(p.Code) != 0 || p.SessionID == 0 || p.Sequence == 0 ||
		len(p.Payload) == 0 || !served(p.Type) || !inPlace(p) {
		return nil, ipmi.ErrValue
	}
	p.Encrypted, p.Authenticated = keys.encrypted(), keys.authenticated()
	if p.Encrypted {
		// The padding runs 1, 2, 3 and so on, then its own length, to a whole number of blocks.
		plain := slices.Clone(p.Payload)
		pad := -(len(plain) + 1) & (aes.BlockSize - 1)
		for i := 1; i <= pad; i++ {
			plain = append(plain, byte(i))
		}
		plain = append(plain, byte(pad))
		cipher.NewCBCEncrypter(keys.block(), iv[:]).CryptBlocks(plain, plain)
		p.Payload = append(iv[:], plain...)
	}
	if rmcpSize+headerSize+len(p.Payload) > maxDatagram {
		return nil, ipmi.ErrValue
	}
	b := appendPacket(nil, p)
	if p.Authenticated {
		b = append(b, integrityTrailer(len(p.Payload))...)
		b = append(b, keys.code(b[rmcpSize:])...)
	}
	if len(b) > maxDatagram {
		return nil, ipmi.ErrValue
	}
	return b, nil
}

// Open returns the payload of a packet that Decode read, once its protection, its sequence number, its authentication
// code and its padding hold, in that order. The payload is a copy, and p's memory is left as it was. The window takes the
// sequence number only when nothing is refused, so that a forged packet cannot use up a number. A nil window has no
// number left: it refuses with ErrSequence. The caller finds the Cipher and the Window of the packet by its session id.
func (c Cipher) Open(p Packet, w *Window) ([]byte, error) {
	if c.keys == nil {
		return nil, ErrProtection
	}
	keys := c.keys()
	if p.Encrypted != keys.encrypted() || p.Authenticated != keys.authenticated() {
		return nil, ErrProtection
	}
	if !w.accepts(p.Sequence) {
		return nil, ErrSequence
	}
	if p.Authenticated && !hmac.Equal(p.Code, keys.code(p.Signed)) {
		return nil, ErrIntegrity
	}
	var payload []byte
	if p.Encrypted {
		var err error
		if payload, err = decrypt(keys.block(), p.Payload); err != nil {
			return nil, err
		}
	} else {
		payload = slices.Clone(p.Payload)
	}
	w.take(p.Sequence)
	return payload, nil
}

// decrypt reads an initialization vector and the ciphertext that follows it, and strips the padding.
func decrypt(block cipher.Block, b []byte) ([]byte, error) {
	if len(b) < 2*aes.BlockSize || len(b)%aes.BlockSize != 0 {
		return nil, malformed("encrypted length")
	}
	plain := make([]byte, len(b)-aes.BlockSize)
	cipher.NewCBCDecrypter(block, b[:aes.BlockSize]).CryptBlocks(plain, b[aes.BlockSize:])
	last := len(plain) - 1
	pad := int(plain[last])
	// A whole block of padding is taken too, as some firmware pads a payload that already fills its last block.
	if pad > aes.BlockSize || pad >= last {
		return nil, malformed("confidentiality pad length")
	}
	for i, c := range plain[last-pad : last] {
		if int(c) != i+1 {
			return nil, malformed("confidentiality padding")
		}
	}
	return plain[:last-pad], nil
}

// Window is the sequence numbers one end of a session has received. The zero Window is that of a new session: the first
// packet opened starts it, whatever its number, since some consoles count the datagrams they sent before the session too.
// From then on a number is taken once, and only within 15 above or 16 below the highest so far. Numbers wrap past zero,
// which is never one. A Window is not safe for concurrent use.
type Window struct {
	started bool
	highest uint32
	// missing has bit i set while the number i+1 below the highest has not come.
	missing uint16
}

// accepts reports whether the number may be taken.
func (w *Window) accepts(n uint32) bool {
	if w == nil || n == 0 {
		return false
	}
	if !w.started {
		return true
	}
	// The differences are taken modulo 2^32, so that numbers wrap past zero.
	switch ahead, behind := n-w.highest, w.highest-n; {
	case ahead == 0:
		return false
	case ahead <= 15:
		return true
	default:
		return behind <= 16 && w.missing&(1<<(behind-1)) != 0
	}
}

// take records a number that accepts allowed.
func (w *Window) take(n uint32) {
	if !w.started {
		*w = Window{started: true, highest: n, missing: 0xffff}
		return
	}
	ahead, behind := n-w.highest, w.highest-n
	if ahead > 15 {
		w.missing &^= 1 << (behind - 1)
		return
	}
	// The old highest is now ahead below it, and the numbers between are still to come.
	w.missing = w.missing<<ahead | (1<<(ahead-1) - 1)
	w.highest = n
}
