// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/ipmi"
)

// The example hash that hashcat publishes for its mode 7300, IPMI2 RAKP HMAC-SHA1: what the code of RAKP Message 2 covers,
// and the code, for the password "hashcat".
const (
	hashcatCovered = "b7c2d6f13a43dce2e44ad120a9cd8a13d0ca23f0414275c0bbe1070d2d1299b1" +
		"c04da0f1a0f1e4e2537300263a2200000000000000000000" +
		"140768617368636174"
	hashcatCode = "472bdabe2d5d4bffd6add7b3ba79a291d104a9ef"
)

func TestPublishedRAKP2(t *testing.T) {
	b, code := fromHex(hashcatCovered), fromHex(hashcatCode)
	suite, _ := ipmi.LookupSuite(3)
	h := Handshake{Suite: suite, ConsoleID: binary.LittleEndian.Uint32(b), SystemID: binary.LittleEndian.Uint32(b[4:]),
		ConsoleRandom: [16]byte(b[8:]), SystemRandom: [16]byte(b[24:]), SystemGUID: [16]byte(b[40:]), Role: Role(b[56]),
		User: string(b[58:])}
	key := mustKey(t, []byte("hashcat"))
	if got, err := h.RAKP2Code(key); err != nil || !bytes.Equal(got, code) {
		t.Errorf("code %x, %v, want %x", got, err, code)
	}
	if err := h.VerifyRAKP2(code, key); err != nil {
		t.Error(err)
	}
}

// Each of the codes is refused when any bit, or its length, is not as the keys give it.
func TestVerifyRefuses(t *testing.T) {
	for id := range suites {
		e := login(t, id)
		h, key, other := e.handshake(), mustKey(t, e.Password), mustKey(t, []byte("not-the-password"))
		for _, c := range []struct {
			name   string
			code   func(user Key) ([]byte, error)
			verify func(code []byte, user Key) error
		}{
			{"RAKP Message 2", h.RAKP2Code, h.VerifyRAKP2},
			{"RAKP Message 3", h.RAKP3Code, h.VerifyRAKP3},
			{"RAKP Message 4", func(user Key) ([]byte, error) { return h.RAKP4Code(user, Key{}) },
				func(code []byte, user Key) error { return h.VerifyRAKP4(code, user, Key{}) }},
			{"RAKP Message 4 by the BMC key", func(bmc Key) ([]byte, error) { return h.RAKP4Code(key, bmc) },
				func(code []byte, bmc Key) error { return h.VerifyRAKP4(code, key, bmc) }},
		} {
			t.Run(fmt.Sprintf("suite %d %s", id, c.name), func(t *testing.T) {
				code, err := c.code(key)
				if err != nil {
					t.Fatal(err)
				}
				if err := c.verify(code, key); err != nil {
					t.Errorf("its own code: %v", err)
				}
				wantRefusal(t, c.verify(append(slices.Clone(code), 0), key), ErrIntegrity)
				if h.Suite.Authentication == ipmi.AuthenticationNone {
					if len(code) > 0 {
						t.Errorf("a code of %d bytes under no authentication", len(code))
					}
					return
				}
				wantRefusal(t, c.verify(code, other), ErrIntegrity)
				wantRefusal(t, c.verify(nil, key), ErrIntegrity)
				for i := range code {
					wantRefusal(t, c.verify(code[:i], key), ErrIntegrity)
					bad := slices.Clone(code)
					bad[i] ^= 1
					wantRefusal(t, c.verify(bad, key), ErrIntegrity)
				}
			})
		}
	}
}

func TestKeyLength(t *testing.T) {
	if _, err := NewKey([]byte("of twenty characters")); err != nil {
		t.Errorf("a key of 20 bytes: %v", err)
	}
	wantRefusedAlike(t, ErrKeyLength, func(fill byte) error { return second(NewKey(bytes.Repeat([]byte{fill}, 21))) })
}

// A caller may wipe the password it made a Key of.
func TestKeyIsACopy(t *testing.T) {
	h, secret := login(t, 3).handshake(), []byte("not-a-secret")
	key := mustKey(t, secret)
	want, err := h.RAKP2Code(key)
	if err != nil {
		t.Fatal(err)
	}
	clear(secret)
	if got, err := h.RAKP2Code(key); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the code changed with the caller's bytes: %x, %v, want %x", got, err, want)
	}
}

func TestKeyIsZero(t *testing.T) {
	if !(Key{}).IsZero() {
		t.Error("the zero Key is taken for one that was set")
	}
	if mustKey(t, nil).IsZero() {
		t.Error("the Key of an empty password is taken for one that was never set")
	}
}

// A BMC key of zeros is the null key, which the user's takes the place of.
func TestNullBMCKey(t *testing.T) {
	h, user := login(t, 3).handshake(), mustKey(t, []byte("not-a-secret"))
	codeUnder := func(bmc Key) []byte {
		t.Helper()
		code, err := h.RAKP4Code(user, bmc)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	one := codeUnder(Key{})
	if !bytes.Equal(codeUnder(user), one) {
		t.Error("with no BMC key, the user's does not make the session's keys")
	}
	if !bytes.Equal(codeUnder(mustKey(t, make([]byte, 20))), one) {
		t.Error("a BMC key of zeros makes keys of its own")
	}
	for _, key := range []string{"a-bmc-key", "\x00\x01", strings.Repeat("\x00", 19) + "\x01"} {
		if bytes.Equal(codeUnder(mustKey(t, []byte(key))), one) {
			t.Errorf("the BMC key %q changes nothing", key)
		}
	}
}

func TestServes(t *testing.T) {
	var got []uint8
	for id := range uint8(20) {
		if s, ok := ipmi.LookupSuite(id); ok && Serves(s) {
			got = append(got, id)
		}
	}
	if want := []uint8{0, 1, 2, 3, 6, 7, 8, 15, 16, 17}; !slices.Equal(got, want) {
		t.Errorf("the suites served are %d, want %d", got, want)
	}
	if Serves(ipmi.Suite{Authentication: 0x3f}) {
		t.Error("an authentication that IPMI does not define is served")
	}
}

func TestHandshakeRefuses(t *testing.T) {
	good := login(t, 3).handshake()
	for _, c := range []struct {
		name   string
		change func(h *Handshake, fill byte)
		want   error
	}{
		{"a suite with an algorithm not served",
			func(h *Handshake, _ byte) { h.Suite, _ = ipmi.LookupSuite(4) }, ipmi.ErrUnserved},
		{"algorithms of two suites", func(h *Handshake, _ byte) { h.Suite.Integrity = ipmi.IntegrityHMACSHA256 },
			ipmi.ErrUnserved},
		{"another suite's id", func(h *Handshake, _ byte) { h.Suite.ID = 17 }, ipmi.ErrUnserved},
		{"a name of 17 bytes", func(h *Handshake, fill byte) { h.User = strings.Repeat(string(rune(fill)), 17) }, ErrNameLength},
	} {
		t.Run(c.name, func(t *testing.T) {
			for i, call := range []func(h Handshake, key Key) error{
				func(h Handshake, key Key) error { return second(h.RAKP2Code(key)) },
				func(h Handshake, key Key) error { return h.VerifyRAKP2(nil, key) },
				func(h Handshake, key Key) error { return second(h.RAKP3Code(key)) },
				func(h Handshake, key Key) error { return h.VerifyRAKP3(nil, key) },
				func(h Handshake, key Key) error { return second(h.RAKP4Code(key, key)) },
				func(h Handshake, key Key) error { return h.VerifyRAKP4(nil, key, key) },
				func(h Handshake, key Key) error { return second(h.Cipher(key, key)) },
			} {
				wantRefusedAlike(t, c.want, func(fill byte) error {
					h := good
					h.User = strings.Repeat(string(rune(fill)), 8)
					c.change(&h, fill)
					return call(h, mustKey(t, []byte{fill}))
				})
				if t.Failed() {
					t.Fatalf("method %d", i)
				}
			}
		})
	}
}

// A code that does not match says nothing of the user, the key or the code that would.
func TestVerifyTellsNothing(t *testing.T) {
	for i, verify := range []func(h Handshake, code []byte, key Key) error{
		Handshake.VerifyRAKP2, Handshake.VerifyRAKP3,
		func(h Handshake, code []byte, key Key) error { return h.VerifyRAKP4(code, key, Key{}) },
	} {
		wantRefusedAlike(t, ErrIntegrity, func(fill byte) error {
			h := login(t, 3).handshake()
			h.User = strings.Repeat(string(rune(fill)), 8)
			return verify(h, bytes.Repeat([]byte{fill}, []int{20, 20, 12}[i]), mustKey(t, []byte{fill}))
		})
	}
}

// The codes and the session's keys cover the role as it came, the bits that mean nothing included.
func TestRoleIsCovered(t *testing.T) {
	for _, id := range []uint8{3, 8, 17} {
		e := login(t, id)
		e.Role = 0xb4
		h, key := e.handshake(), mustKey(t, e.Password)
		console, system := binary.LittleEndian.AppendUint32(nil, e.ConsoleID), binary.LittleEndian.AppendUint32(nil, e.SystemID)
		identity := append([]byte{e.Role, byte(len(e.User))}, e.User...)
		sik, _, _ := keysOf(e)
		for _, c := range []struct {
			name string
			code func() ([]byte, error)
			want []byte
		}{
			{"RAKP Message 2", func() ([]byte, error) { return h.RAKP2Code(key) },
				macOf(e, e.Password, console, system, e.ConsoleRandom, e.SystemRandom, e.SystemGUID, identity)},
			{"RAKP Message 3", func() ([]byte, error) { return h.RAKP3Code(key) },
				macOf(e, e.Password, e.SystemRandom, console, identity)},
			{"RAKP Message 4", func() ([]byte, error) { return h.RAKP4Code(key, Key{}) },
				macOf(e, sik, e.ConsoleRandom, system, e.SystemGUID)[:map[uint8]int{3: 12, 8: 16, 17: 16}[id]]},
		} {
			if got, err := c.code(); err != nil || !bytes.Equal(got, c.want) {
				t.Errorf("suite %d %s: code %x, %v, want %x", id, c.name, got, err, c.want)
			}
		}
		b := forged(e, Packet{SessionID: 1, Sequence: 1, Encrypted: true, Authenticated: true, Payload: encrypted(e, iv1, whole)})
		wantOpened(t, e.cipher(t), b, new(Window), sample)
	}
}

// keysOf makes the keys of an exchange's session as the specification says, apart from the code under test.
func keysOf(e exchange) (sik, k1, k2 []byte) {
	if e.Algorithms[0] == 0 {
		return nil, nil, nil
	}
	kg := e.BMCKey
	if len(kg) == 0 {
		kg = e.Password
	}
	sik = macOf(e, kg, e.ConsoleRandom, e.SystemRandom, []byte{e.Role, byte(len(e.User))}, []byte(e.User))
	return sik, macOf(e, sik, bytes.Repeat([]byte{1}, 20)), macOf(e, sik, bytes.Repeat([]byte{2}, 20))
}

// macOf is the code of parts under the hash of an exchange's authentication algorithm, which every suite's integrity
// algorithm shares.
func macOf(e exchange, key []byte, parts ...[]byte) []byte {
	m := hmac.New(map[uint8]func() hash.Hash{1: sha1.New, 2: md5.New, 3: sha256.New}[e.Algorithms[0]], key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// shows reports whether text holds the start of a secret, in any form that a value is printed in.
func shows(text string, secret []byte) bool {
	b := secret[:4]
	return slices.ContainsFunc([]string{string(b), fmt.Sprintf("%x", b), fmt.Sprintf("%X", b), fmt.Sprintf("% x", b),
		fmt.Sprintf("%d %d %d %d", b[0], b[1], b[2], b[3]), fmt.Sprintf("%d,%d,%d,%d", b[0], b[1], b[2], b[3]),
		fmt.Sprintf("%#x, %#x, %#x, %#x", b[0], b[1], b[2], b[3]), fmt.Sprintf("%#x %#x %#x %#x", b[0], b[1], b[2], b[3]),
		fmt.Sprint(binary.BigEndian.Uint32(b)), fmt.Sprint(binary.LittleEndian.Uint32(b)),
		fmt.Sprintf("%x", binary.LittleEndian.Uint32(b)), fmt.Sprintf("%X", binary.LittleEndian.Uint32(b))},
		func(form string) bool { return strings.Contains(text, form) })
}

// No way of printing a key, or a value that holds one, shows it: a field that fmt cannot call a method of included.
func TestSecretsDoNotPrint(t *testing.T) {
	for _, id := range []uint8{3, 8, 17} {
		e := login(t, id)
		user, bmc := mustKey(t, e.Password), mustKey(t, []byte("a-bmc-key"))
		sik, k1, k2 := keysOf(e)
		secrets := [][]byte{e.Password, []byte("a-bmc-key"), sik, k1, k2}
		c := e.cipher(t)
		type holder struct {
			Key    Key
			key    Key
			keys   []Key
			Cipher Cipher
			cipher Cipher
			p      *Cipher
		}
		h := holder{Key: user, key: bmc, keys: []Key{user, bmc}, Cipher: c, cipher: c, p: &c}
		texts := []string{}
		for _, verb := range []string{"%v", "%#v", "%s", "%d"} {
			for _, v := range []any{user, &user, c, &c, h, &h, []Key{user}, map[string]Cipher{"c": c}} {
				texts = append(texts, fmt.Sprintf(verb, v))
			}
			if a, b := fmt.Sprintf(verb, user), fmt.Sprintf(verb, bmc); a != b {
				t.Errorf("two keys print apart under %s: %q and %q", verb, a, b)
			}
		}
		for _, v := range []any{user, c, h} {
			b, err := json.Marshal(v)
			if err != nil {
				b = []byte(err.Error())
			}
			texts = append(texts, string(b))
		}
		for _, text := range texts {
			for i, secret := range secrets {
				if shows(text, secret) {
					t.Errorf("suite %d: secret %d of %d bytes shows in a printed value of %d", id, i, len(secret), len(text))
				}
			}
		}
	}
}
