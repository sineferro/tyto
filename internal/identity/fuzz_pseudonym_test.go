// SPDX-License-Identifier: BSD-3-Clause

package identity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/identity"
)

var hexPairRun = regexp.MustCompile(`^[0-9A-Fa-f]{2}(?:[:-][0-9A-Fa-f]{2}){7,}$`)

func FuzzPseudonyms(f *testing.F) {
	for _, v := range []string{"S-PLANTED-0001", "PLANTEDSESSION01", "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4",
		"Ab3-x9Z_q.7", "0000", "plantedhost", "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ==", strings.Repeat("A", 96)} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, value string) {
		alnum := 0
		for _, c := range value {
			if c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
				alnum++
			}
		}
		// A serial under the floor is never collected, so never drawn.
		if alnum < 4 || !utf8.ValidString(value) || len(value) > 1024 {
			return
		}
		h := sha256.Sum256([]byte(value))
		d := hex.EncodeToString(h[:])
		uuid := d[:8] + "-" + d[8:12] + "-4" + d[13:16] + "-8" + d[17:20] + "-" + d[20:32]
		mac := strings.ToUpper(colons(d[32:44]))
		v4 := netip.AddrFrom4([4]byte{h[20], h[21], h[22], h[23]})
		label := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(value))
		values := []identity.Original{{Class: identity.Serial, Value: value}, {Class: identity.UUID, Value: uuid},
			{Class: identity.MAC, Value: mac}, {Class: identity.IP, Value: v4.String()}}
		if label != "" {
			values = append(values, identity.Original{Class: identity.Name, Value: "fz" + label})
		}
		got, err := identity.Pseudonyms(drawKey, values, identity.Options{})
		if err != nil || len(got) != len(values) {
			t.Fatalf("Pseudonyms(%q): %q, %v", value, got, err)
		}
		if again, _ := identity.Pseudonyms(drawKey, values, identity.Options{}); fmt.Sprint(again) != fmt.Sprint(got) {
			t.Fatalf("two draws differ: %q and %q", got, again)
		}
		switch p := got[0]; {
		case hexPairRun.MatchString(value):
			if len(p) != len(value) || !regexp.MustCompile(`(?i)^[g-z][0-9a-f](?:[:-][g-z][0-9a-f])+$`).MatchString(p) {
				t.Errorf("hex pairs %q became %q", value, p)
			}
		case !serialShape(value, p):
			t.Errorf("serial %q became %q, of another shape", value, p)
		case p == value:
			t.Errorf("serial %q was kept", value)
		}
		if d := hexDigits(got[1]); !sameHex(uuid, got[1]) || !strings.EqualFold(d[:8], "5a5a5a5a") || d[12] != '4' ||
			got[1] == uuid {
			t.Errorf("uuid %q became %q", uuid, got[1])
		}
		if !sameHex(mac, got[2]) || !strings.EqualFold(got[2][:12], mac[:9]+"5A:") || got[2] == mac {
			t.Errorf("mac %q became %q", mac, got[2])
		}
		if a, err := netip.ParseAddr(got[3]); err != nil || kept(v4) && got[3] != v4.String() ||
			!kept(v4) && !inPseudonymNets(a) {
			t.Errorf("ip %s became %q", v4, got[3])
		}
		if label != "" && !hostForm.MatchString(got[4]) {
			t.Errorf("name %q became %q", values[4].Value, got[4])
		}
	})
}

// serialShape holds when p renders o as a serial does: each letter, of any script, an ASCII letter of its case
// (lower case for one with none), each digit an ASCII digit, every other rune beyond ASCII a lower-case ASCII
// letter, every other rune kept.
func serialShape(o, p string) bool {
	q := []rune(p)
	k := 0
	for _, r := range o {
		if k == len(q) {
			return false
		}
		c := q[k]
		k++
		switch {
		case unicode.IsUpper(r):
			if c < 'A' || c > 'Z' {
				return false
			}
		case unicode.IsLetter(r) || r >= utf8.RuneSelf && !unicode.IsDigit(r):
			if c < 'a' || c > 'z' {
				return false
			}
		case unicode.IsDigit(r):
			if c < '0' || c > '9' {
				return false
			}
		case c != r:
			return false
		}
	}
	return k == len(q)
}

func colons(bare string) string {
	var pairs []string
	for i := 0; i+1 < len(bare); i += 2 {
		pairs = append(pairs, bare[i:i+2])
	}
	return strings.Join(pairs, ":")
}

// kept is an IPv4 address no one is identified by: the zero address, loopback, broadcast, multicast or a mask.
func kept(a netip.Addr) bool {
	b := a.As4()
	m := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	return a == netip.AddrFrom4([4]byte{}) || a.IsLoopback() || a.IsMulticast() || m == 0xffffffff || m != 0 && ^m&(^m+1) == 0
}
