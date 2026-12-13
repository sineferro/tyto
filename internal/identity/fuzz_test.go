// SPDX-License-Identifier: BSD-3-Clause

package identity_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/identity"
)

var fuzzClasses = []identity.Class{
	identity.Serial, identity.UUID, identity.MAC, identity.IP, identity.Name, identity.Account,
	identity.Cert, identity.Freetext, identity.Timestamp, identity.Session, identity.Secret,
	"", "serials",
}

func FuzzNotations(f *testing.F) {
	block, _ := certificate(f)
	for i := range fuzzClasses {
		for _, v := range []string{
			"S-PLANTED-0001", macForms[4], uuidForms[3], "Pl@nted\"pa/ss+wd\\x\n~", "", block, block + "x",
		} {
			f.Add(uint8(i), v)
		}
	}
	f.Fuzz(func(t *testing.T, at uint8, value string) {
		c := fuzzClasses[int(at)%len(fuzzClasses)]
		got, err := identity.Notations(c, value)
		if err != nil {
			if got != nil {
				t.Fatalf("Notations(%s, %q) refused but returned %q", c, value, got)
			}
			return
		}
		if value == "" || !slices.Contains(fuzzClasses[:len(fuzzClasses)-2], c) {
			t.Fatalf("Notations(%q, %q) = %q; an empty value and an unknown class are refused", c, value, got)
		}
		count := map[identity.Class]int{identity.MAC: 8, identity.UUID: 6, identity.Cert: 3, identity.Secret: 4}[c]
		if count == 0 {
			count = 1
		}
		if len(got) != count {
			t.Fatalf("Notations(%s, %q) gave %d notations, want %d", c, value, len(got), count)
		}
		switch c {
		case identity.MAC, identity.UUID:
			for _, n := range got {
				if again, err := identity.Notations(c, n); err != nil || !slices.Equal(again, got) {
					t.Fatalf("Notations(%s, %q) = %q, %v; want the same %q from each notation", c, n, again, err, got)
				}
			}
		case identity.Cert:
			b, _ := pem.Decode([]byte(value))
			sum := sha256.Sum256(b.Bytes)
			bare := hex.EncodeToString(sum[:])
			if got[0] != value || got[2] != bare || strings.ReplaceAll(strings.ToLower(got[1]), ":", "") != bare {
				t.Fatalf("Notations(cert) = %q; want the PEM and its SHA-256 %s", got, bare)
			}
		case identity.Secret:
			raw, err := base64.StdEncoding.DecodeString(got[3])
			if got[0] != value || err != nil || string(raw) != value {
				t.Fatalf("secret %q: raw %q, base64 %q", value, got[0], got[3])
			}
			if s, err := url.PathUnescape(got[2]); err != nil || s != value || strings.ContainsFunc(got[2], func(r rune) bool {
				return !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~%", r)
			}) {
				t.Fatalf("secret %q: percent-encoded %q", value, got[2])
			}
			var s string
			if utf8.ValidString(value) {
				if err := json.Unmarshal([]byte(`"`+got[1]+`"`), &s); err != nil || s != value {
					t.Fatalf("secret %q: JSON-escaped %q decodes to %q, %v", value, got[1], s, err)
				}
			}
		default:
			if got[0] != value {
				t.Fatalf("Notations(%s, %q) = %q, want the value as given", c, value, got)
			}
		}
	})
}
