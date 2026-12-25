// SPDX-License-Identifier: BSD-3-Clause

package rmcp

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/ipmi"
)

// limit is the size the tests read datagrams under.
const limit = 1024

// fromHex is the bytes that s spells in hexadecimal, spaces aside.
func fromHex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// filled is the bytes that s spells in hexadecimal, each ".." in it being fill: what a message says where that decides
// nothing.
func filled(s string, fill byte) []byte {
	if !strings.Contains(s, "..") {
		panic("nothing to fill in " + s)
	}
	return fromHex(strings.ReplaceAll(s, "..", hex.EncodeToString([]byte{fill})))
}

// hexText is bytes that JSON holds in hexadecimal.
type hexText []byte

func (h *hexText) UnmarshalText(b []byte) (err error) {
	*h, err = hex.DecodeString(string(b))
	return err
}

// exchange is a session as go-ipmi, an implementation that shares no code with this one, writes it: the six datagrams that
// open it and some packets of it. testing/clients/goipmi makes them.
type exchange struct {
	Suite         uint8
	Algorithms    [3]uint8
	User          string
	Password      hexText
	BMCKey        hexText `json:"bmc_key"`
	Role          uint8
	ConsoleID     uint32  `json:"console_id"`
	SystemID      uint32  `json:"system_id"`
	ConsoleRandom hexText `json:"console_random"`
	SystemRandom  hexText `json:"system_random"`
	SystemGUID    hexText `json:"system_guid"`
	Setup         []hexText
	Packets       []struct {
		FromConsole           bool `json:"from_console"`
		Type                  uint8
		Sequence              uint32
		IV, Payload, Datagram hexText
	}
}

func goIPMIExchanges(t testing.TB) []exchange {
	t.Helper()
	b, err := os.ReadFile("testdata/goipmi.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var all []exchange
	for d := json.NewDecoder(bytes.NewReader(b)); d.More(); {
		var e exchange
		if err := d.Decode(&e); err != nil {
			t.Fatal(err)
		}
		all = append(all, e)
	}
	if len(all) == 0 {
		t.Fatal("no exchanges")
	}
	return all
}

func (e exchange) suite() ipmi.Suite {
	return ipmi.Suite{ID: e.Suite, Authentication: ipmi.Authentication(e.Algorithms[0]),
		Integrity: ipmi.Integrity(e.Algorithms[1]), Confidentiality: ipmi.Confidentiality(e.Algorithms[2])}
}

func (e exchange) handshake() Handshake {
	return Handshake{Suite: e.suite(), ConsoleID: e.ConsoleID, SystemID: e.SystemID,
		ConsoleRandom: [16]byte(e.ConsoleRandom), SystemRandom: [16]byte(e.SystemRandom),
		SystemGUID: [16]byte(e.SystemGUID), Role: Role(e.Role), User: e.User}
}

func mustKey(t testing.TB, secret []byte) Key {
	t.Helper()
	k, err := NewKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (e exchange) cipher(t testing.TB) Cipher {
	t.Helper()
	c, err := e.handshake().Cipher(mustKey(t, e.Password), mustKey(t, e.BMCKey))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// login is the one-key exchange of a cipher suite.
func login(t testing.TB, suite uint8) exchange {
	t.Helper()
	all := goIPMIExchanges(t)
	i := slices.IndexFunc(all, func(e exchange) bool { return e.Suite == suite && e.User != "" && len(e.BMCKey) == 0 })
	if i < 0 {
		t.Fatalf("no exchange under suite %d", suite)
	}
	return all[i]
}

// suites is every suite that is served, by its id. What each holds is pinned where they are told.
var suites = func() map[uint8]ipmi.Suite {
	all := map[uint8]ipmi.Suite{}
	for id := range 0x100 {
		if s, ok := ipmi.LookupSuite(uint8(id)); ok && Serves(s) {
			all[uint8(id)] = s
		}
	}
	return all
}()

var refusals = []error{ErrTooLong, ipmi.ErrMalformed, ipmi.ErrUnserved, ErrNameLength, ErrKeyLength, ErrProtection, ErrIntegrity,
	ErrSequence, ipmi.ErrValue}

var properNames = regexp.MustCompile(`RAKP Message [1-4]|RAKP [1-4]|IPMI 1\.5|RMCP\+|AES-CBC-128`)

// fixedWords reports whether an error's text holds nothing that could be taken from the input: no number, no quotation and
// nothing unprintable. The numbers in the specification's own names are let through.
func fixedWords(err error) bool {
	text := properNames.ReplaceAllString(err.Error(), "")
	return !strings.ContainsFunc(text, func(r rune) bool {
		return r < ' ' || r > '~' || strings.ContainsRune("0123456789\"`[", r)
	})
}

// wantRefusal checks that err is the refusal want, and no other, in fixed words.
func wantRefusal(t testing.TB, err, want error) {
	t.Helper()
	if err == nil {
		t.Errorf("not refused, want %v", want)
		return
	}
	for _, r := range refusals {
		if errors.Is(err, r) != (r == want) {
			t.Errorf("error %v, want %v alone", err, want)
			return
		}
	}
	if !fixedWords(err) {
		t.Errorf("error %q is not in fixed words", err)
	}
}

// wantRefusedAlike checks that the refusal want says the same of two inputs that differ only in fill, which refuse puts where
// an input's content is: a refusal that quotes its input, in whatever form, says two things.
func wantRefusedAlike(t testing.TB, want error, refuse func(fill byte) error) {
	t.Helper()
	one, other := refuse('A'), refuse('z')
	wantRefusal(t, one, want)
	wantRefusal(t, other, want)
	if one != nil && other != nil && one.Error() != other.Error() {
		t.Errorf("the error tells the input: %q, then %q", one, other)
	}
}

// second is the error of a call that returns a value too.
func second[T any](_ T, err error) error { return err }
