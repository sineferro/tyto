// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
)

// selfSigned is a certificate in PEM, from a fixed key.
func selfSigned(t *testing.T) string {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "rvcert.example.test"},
		NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(nil, tpl, tpl, priv.Public(), priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// props is a rule file of the rules given, one flow mapping each.
func props(rs ...string) string {
	return fileHead + "properties:\n  - " + strings.Join(rs, "\n  - ") + "\n"
}

const keepA = "{property: A, action: keep}"

// tweak is a good file with the first old replaced by new.
func tweak(old, new string) string { return strings.Replace(props(keepA), old, new, 1) }

const everything = fileHead + `properties:
  - {property: A1, action: replace, class: serial, prefix: "SN-"}
  - {property: A2, action: replace, class: uuid}
  - {property: A3, action: replace, class: mac}
  - {property: A4, action: replace, class: ip}
  - {property: A5, action: replace, class: name, domain: true, image: true}
  - {property: A6, action: replace, class: account}
  - {property: A7, action: replace, class: cert}
  - {property: A8, action: replace, class: timestamp}
  - {property: A9, action: replace, class: session}
  - {property: B1, action: replace, class: secret, suffix: true}
  - {property: B2, type: Chassis, action: keep, members: [X, Y]}
  - {property: B3, action: review}
  - {property: B4, action: vocabulary}
credentialHeaders: [X-Acme-Session]
placeholders: [Nothing Here]
`

func TestFormat(t *testing.T) {
	t.Run("T-SAN-259", func(t *testing.T) {
		t.Run("a file of every action and class loads, with its name, version and the digest of its bytes", func(t *testing.T) {
			f := shipped(t, "acme", everything)
			if f.Count() != 13 {
				t.Errorf("%d rules, want 13", f.Count())
			}
			s := setOf(t, f)
			want := rules.Info{Name: "acme", Version: 1, SHA256: sum(everything)}
			if got := s.Files(); !slices.Equal(got, []rules.Info{want}) {
				t.Errorf("Files() = %+v, want %+v", got, want)
			}
			if got := s.CredentialHeaders(); !slices.Equal(got, []string{"X-Acme-Session"}) {
				t.Errorf("credential headers %q", got)
			}
		})
		for name, c := range map[string]struct {
			text string
			want error
		}{
			"a v1 JSON file":        {`{"rules": 1, "name": "v", "version": 1, "properties": []}`, yamlread.ErrVersion},
			"another version":       {tweak("tyto/v1\n", "tyto/v2\n"), yamlread.ErrVersion},
			"the old key version":   {tweak("revision: 1", "version: 1"), yamlread.ErrUnknownField},
			"the v1alpha1 version":  {tweak("tyto/v1\n", "tyto/v1alpha1\n"), yamlread.ErrVersion},
			"another kind":          {tweak("SanitizerRules", "Family"), yamlread.ErrKind},
			"a pattern":             {props("{property: A, action: keep, pattern: x}"), yamlread.ErrUnknownField},
			"a secret flag":         {props("{property: A, action: replace, class: name, secret: 1}"), yamlread.ErrUnknownField},
			"a rules number":        {props(keepA) + "rules: 1\n", yamlread.ErrUnknownField},
			"a name":                {props(keepA) + "name: v\n", yamlread.ErrUnknownField},
			"a key in upper":        {props("{Property: A, action: keep}"), yamlread.ErrUnknownField},
			"a top key in case":     {tweak("revision", "Revision"), yamlread.ErrUnknownField},
			"a key twice":           {props("{property: A, action: keep, action: keep}"), yamlread.ErrDuplicate},
			"an anchor":             {props("&a {property: A, action: keep}"), yamlread.ErrAnchor},
			"an alias":              {props("&a "+keepA, "*a"), yamlread.ErrAlias},
			"a tag":                 {props("!custom {property: A, action: keep}"), yamlread.ErrTag},
			"two documents":         {props(keepA) + "---\nx: 1\n", yamlread.ErrDocuments},
			"no document":           {"", yamlread.ErrEmpty},
			"not YAML":              {"a: [", yamlread.ErrSyntax},
			"a revision of text":    {tweak("revision: 1", "revision: one"), yamlread.ErrType},
			"no revision":           {tweak("revision: 1\n", ""), rules.ErrValue},
			"revision zero":         {tweak("revision: 1", "revision: 0"), rules.ErrValue},
			"no action":             {props("{property: A, class: serial}"), rules.ErrAction},
			"an unknown action":     {props("{property: A, action: delete}"), rules.ErrAction},
			"an unknown class":      {props("{property: A, action: replace, class: colour}"), rules.ErrClass},
			"freetext":              {props("{property: A, action: replace, class: freetext}"), rules.ErrClass},
			"a class on keep":       {props("{property: A, action: keep, class: serial}"), rules.ErrClass},
			"a class on review":     {props("{property: A, action: review, class: name}"), rules.ErrClass},
			"a class on vocabulary": {props("{property: A, action: vocabulary, class: name}"), rules.ErrClass},
			"keep with secret":      {props("{property: A, action: keep, class: secret}"), rules.ErrClass},
			"prefix on a name":      {props("{property: A, action: replace, class: name, prefix: x}"), rules.ErrOption},
			"prefix on keep":        {props("{property: A, action: keep, prefix: x}"), rules.ErrOption},
			"domain on serial":      {props("{property: A, action: replace, class: serial, domain: true}"), rules.ErrOption},
			"image on serial":       {props("{property: A, action: replace, class: serial, image: true}"), rules.ErrOption},
			"image on review":       {props("{property: A, action: review, image: true}"), rules.ErrOption},
			"members on replace":    {props("{property: A, action: replace, class: serial, members: [B]}"), rules.ErrOption},
			"members on review":     {props("{property: A, action: review, members: [B]}"), rules.ErrOption},
			"no property":           {props("{action: keep}"), rules.ErrValue},
		} {
			t.Run("refused: "+name, func(t *testing.T) {
				_, err := rules.Parse("v", []byte(c.text), rules.Bundled)
				if !errors.Is(err, c.want) {
					t.Errorf("error %v, want %v", err, c.want)
				}
			})
		}
		t.Run("a file name outside the pattern is refused, and one inside it is read", func(t *testing.T) {
			text := []byte(props(keepA))
			for _, n := range []string{"", "Acme", "-acme", "_acme", "a b", "a.b", "a/b", "\u00e9", strings.Repeat("a", 65)} {
				if _, err := rules.Parse(n, text, rules.Bundled); !errors.Is(err, rules.ErrName) {
					t.Errorf("name %q: %v", n, err)
				}
			}
			for _, n := range []string{"a", "0", "acme-2_x", strings.Repeat("a", 64)} {
				if _, err := rules.Parse(n, text, rules.Bundled); err != nil {
					t.Errorf("name %q: %v", n, err)
				}
			}
		})
	})

	t.Run("T-SAN-261", func(t *testing.T) {
		const body = `{"BoardKey": "k3y-planted", "BoardFirmware": "10.4.2.17", "BoardNote": "see manual",
			"BoardName": "Aardvark"}`
		f := shipped(t, "split", props("{property: BoardKey, action: replace, class: secret}",
			"{property: BoardFirmware, action: keep}", "{property: BoardNote, action: review}",
			"{property: BoardName, action: vocabulary}"))
		var got []string
		if _, err := setOf(t, f).Scan([]byte(body), true, func(h rules.Hit) {
			got = append(got, fmt.Sprintf("%d %s %s", h.Kind, h.Original.Class, h.Value))
		}, nil); err != nil {
			t.Fatal(err)
		}
		want := []string{fmt.Sprintf("%d secret ", rules.Identify), fmt.Sprintf("%d  ", rules.Keep),
			fmt.Sprintf("%d  ", rules.Review), fmt.Sprintf("%d  Aardvark", rules.Plain)}
		if !slices.Equal(got, want) {
			t.Errorf("hits %q, want %q: replace identifies, keep keeps, review lists, vocabulary is plain", got, want)
		}
		t.Run("a replace rule names its class", func(t *testing.T) {
			_, err := rules.Parse("v", []byte(props("{property: A, action: replace}")), rules.Bundled)
			if !errors.Is(err, rules.ErrClass) {
				t.Errorf("a replace with no class: %v", err)
			}
		})
	})

	t.Run("T-SAN-262", func(t *testing.T) {
		const allowed = `properties:
  - {property: R1, action: replace, class: serial}
  - {property: R2, action: replace, class: uuid}
  - {property: R3, action: replace, class: mac}
  - {property: R4, action: replace, class: ip}
  - {property: R5, action: replace, class: name, domain: true, image: true}
  - {property: R6, action: replace, class: account}
  - {property: R7, action: replace, class: cert}
  - {property: R8, action: replace, class: session}
  - {property: R9, action: replace, class: secret, suffix: true}
credentialHeaders: [X-Acme-Session]
`
		t.Run("a roost file of replace rules and credential headers loads and applies", func(t *testing.T) {
			f, err := rules.Parse("acme", []byte(fileHead+allowed), rules.Roost)
			if err != nil {
				t.Fatal(err)
			}
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			s := setOf(t, base, f)
			const uuid = "5b3e0001-1c2d-4e5f-8a9b-0c1d2e3f4a5b"
			cert := selfSigned(t)
			got := classesOf(t, s, `{"R1": "rvserial-1", "R2": "`+uuid+`", "R3": "02:aa:bb:cc:dd:ee",`+
				` "R4": "198.51.100.7", "R5": "rvhost.example.test", "R6": "rvaccount", "R7": `+strconv.Quote(cert)+`,`+
				` "R8": "rvsession1", "XR9": "rvsecret-1"}`)
			want := map[string]identity.Class{"rvserial-1": identity.Serial, uuid: identity.UUID,
				"02:aa:bb:cc:dd:ee": identity.MAC, "198.51.100.7": identity.IP, "rvhost.example.test": identity.Name,
				"rvaccount": identity.Account, cert: identity.Cert, "rvsession1": identity.Session,
				"rvsecret-1": identity.Secret}
			if !maps.Equal(got, want) {
				t.Errorf("collected %v, want %v", got, want)
			}
			if got := s.CredentialHeaders(); !slices.Equal(got, []string{"X-Acme-Session"}) {
				t.Errorf("credential headers %q", got)
			}
		})
		for name, c := range map[string]struct {
			rule string
			want error
		}{
			"keep":        {"{property: X, action: keep}", rules.ErrAction},
			"review":      {"{property: X, action: review}", rules.ErrAction},
			"vocabulary":  {"{property: X, action: vocabulary}", rules.ErrAction},
			"members":     {"{property: X, action: keep, members: [A]}", yamlread.ErrUnknownField},
			"prefix":      {"{property: X, action: replace, class: serial, prefix: SN-}", yamlread.ErrUnknownField},
			"a timestamp": {"{property: X, action: replace, class: timestamp}", rules.ErrClass},
		} {
			t.Run("refused from a roost, loaded from the binary: "+name, func(t *testing.T) {
				text := []byte(props(c.rule))
				if _, err := rules.Parse("acme", text, rules.Bundled); err != nil {
					t.Fatalf("the same text shipped: %v", err)
				}
				if _, err := rules.Parse("acme", text, rules.Roost); !errors.Is(err, c.want) {
					t.Errorf("from a roost: %v, want %v", err, c.want)
				}
			})
		}
		t.Run("refused from a roost, loaded from the binary: placeholders", func(t *testing.T) {
			text := []byte(props("{property: X, action: replace, class: serial}") + "placeholders: []\n")
			if _, err := rules.Parse("acme", text, rules.Bundled); err != nil {
				t.Fatalf("shipped: %v", err)
			}
			if _, err := rules.Parse("acme", text, rules.Roost); !errors.Is(err, yamlread.ErrUnknownField) {
				t.Errorf("from a roost: %v", err)
			}
		})
	})
}

// sum is the SHA-256 of s in hex.
func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
