// SPDX-License-Identifier: BSD-3-Clause

package identity_test

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/identity"
)

var macForms = []string{
	"02:00:00:A1:B2:C3", "02:00:00:a1:b2:c3",
	"02-00-00-A1-B2-C3", "02-00-00-a1-b2-c3",
	"0200.00A1.B2C3", "0200.00a1.b2c3",
	"020000A1B2C3", "020000a1b2c3",
}

var uuidForms = []string{
	"5F1A6C3E-9B2D-4E7F-8A01-C2D3E4F5A6B7", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7",
	"5F1A6C3E9B2D4E7F8A01C2D3E4F5A6B7", "5f1a6c3e9b2d4e7f8a01c2d3e4f5a6b7",
	"5F1A6C3E_9B2D_4E7F_8A01_C2D3E4F5A6B7", "5f1a6c3e_9b2d_4e7f_8a01_c2d3e4f5a6b7",
}

func TestNotations(t *testing.T) {
	t.Run("a MAC in each notation gives all eight, in order", func(t *testing.T) {
		for _, in := range append(slices.Clone(macForms), "02:00:00:a1:B2:c3", "0200.00A1.b2c3") {
			got, err := identity.Notations(identity.MAC, in)
			if err != nil || !slices.Equal(got, macForms) {
				t.Errorf("Notations(mac, %q) = %q, %v; want %q", in, got, err, macForms)
			}
		}
	})
	t.Run("a UUID in each notation gives all six, in order", func(t *testing.T) {
		mixed := []string{"5f1a6c3e-9B2D-4e7f-8a01-c2d3e4f5a6b7", "5F1a6c3e_9b2d_4e7f_8a01_c2d3e4f5a6b7"}
		for _, in := range append(slices.Clone(uuidForms), mixed...) {
			got, err := identity.Notations(identity.UUID, in)
			if err != nil || !slices.Equal(got, uuidForms) {
				t.Errorf("Notations(uuid, %q) = %q, %v; want %q", in, got, err, uuidForms)
			}
		}
	})
	t.Run("digits alone give every notation, each case in its place", func(t *testing.T) {
		for _, c := range []struct {
			class identity.Class
			value string
			want  []string
		}{
			{identity.UUID, "38947555-7742-3448-3784-823347823834", []string{
				"38947555-7742-3448-3784-823347823834", "38947555-7742-3448-3784-823347823834",
				"38947555774234483784823347823834", "38947555774234483784823347823834",
				"38947555_7742_3448_3784_823347823834", "38947555_7742_3448_3784_823347823834",
			}},
			{identity.MAC, "12:34:56:78:90:12", []string{
				"12:34:56:78:90:12", "12:34:56:78:90:12", "12-34-56-78-90-12", "12-34-56-78-90-12",
				"1234.5678.9012", "1234.5678.9012", "123456789012", "123456789012",
			}},
		} {
			if got, err := identity.Notations(c.class, c.value); err != nil || !slices.Equal(got, c.want) {
				t.Errorf("Notations(%s, %q) = %q, %v; want %q", c.class, c.value, got, err, c.want)
			}
		}
	})
	t.Run("a certificate gives its PEM, then its SHA-256 as colon upper and bare lower hex", func(t *testing.T) {
		block, der := certificate(t)
		sum := sha256.Sum256(der)
		bare := hex.EncodeToString(sum[:])
		var colon []string
		for i := 0; i < len(bare); i += 2 {
			colon = append(colon, strings.ToUpper(bare[i:i+2]))
		}
		want := []string{block, strings.Join(colon, ":"), bare}
		got, err := identity.Notations(identity.Cert, block)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("Notations(cert) = %q, %v; want %q", got, err, want)
		}
	})
	t.Run("every other class gives the value as given", func(t *testing.T) {
		for _, c := range []identity.Class{
			identity.Serial, identity.IP, identity.Name, identity.Account,
			identity.Freetext, identity.Timestamp, identity.Session,
		} {
			for _, v := range []string{"S-PLANTED-0001", "02:00:00:A1:B2:C3", " Mixed Case, spaced "} {
				got, err := identity.Notations(c, v)
				if err != nil || !slices.Equal(got, []string{v}) {
					t.Errorf("Notations(%s, %q) = %q, %v; want just the value", c, v, got, err)
				}
			}
		}
	})
	t.Run("a secret gives itself raw, JSON-escaped, percent-encoded and base64", func(t *testing.T) {
		for _, c := range []struct{ secret, percent, base64 string }{
			{"Pl@nted\"pa/ss+wd\\x\n~", "Pl%40nted%22pa%2Fss%2Bwd%5Cx%0A~", "UGxAbnRlZCJwYS9zcyt3ZFx4Cn4="},
			{"pa55~~~", "pa55~~~", "cGE1NX5+fg=="},
			{"a b-._*\u00e9", "a%20b-._%2A%C3%A9", "YSBiLS5fKsOp"},
			{"<a&b>\t\x01\u00e9\u2028", "%3Ca%26b%3E%09%01%C3%A9%E2%80%A8", "PGEmYj4JAcOp4oCo"},
		} {
			got, err := identity.Notations(identity.Secret, c.secret)
			if err != nil || len(got) != 4 || got[0] != c.secret || got[2] != c.percent || got[3] != c.base64 {
				t.Errorf("Notations(secret, %q) = %q, %v; want it raw, %q and %q", c.secret, got, err, c.percent, c.base64)
				continue
			}
			checkEscaped(t, c.secret, got[1])
		}
	})
	t.Run("the class names", func(t *testing.T) {
		got := []identity.Class{identity.Serial, identity.UUID, identity.MAC, identity.IP, identity.Name, identity.Account,
			identity.Cert, identity.Freetext, identity.Timestamp, identity.Session, identity.Secret}
		want := []identity.Class{
			"serial", "uuid", "mac", "ip", "name", "account", "cert", "freetext", "timestamp", "session", "secret",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("classes %q, want %q", got, want)
		}
	})

	block, der := certificate(t)
	crl := string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}))
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}}))
	junk := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")}))
	// part is what of a value an error must not quote, when not all of it.
	part := map[string]string{"a certificate whose URI name does not parse": badHost}
	badURI := certificateWith(t, func(c *x509.Certificate) { c.URIs = []*url.URL{{Scheme: "https", Host: badHost}} })
	for name, c := range map[string]struct {
		class identity.Class
		value string
	}{
		"a certificate whose URI name does not parse":     {identity.Cert, badURI},
		"a MAC of five bytes":                             {identity.MAC, "02:00:00:A1:B2"},
		"a MAC with a non-hex digit":                      {identity.MAC, "02:00:00:A1:B2:G3"},
		"a MAC with mixed separators":                     {identity.MAC, "02:00-00:A1:B2:C3"},
		"a dotted MAC grouped wrongly":                    {identity.MAC, "02.0000.A1B2.C3"},
		"a MAC with spaces around":                        {identity.MAC, " 02:00:00:A1:B2:C3"},
		"a UUID one digit short":                          {identity.UUID, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b"},
		"a UUID with a non-hex digit":                     {identity.UUID, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6bz"},
		"a UUID hyphenated wrongly":                       {identity.UUID, "5f1a6c3e9-b2d-4e7f-8a01-c2d3e4f5a6b7"},
		"a UUID in braces":                                {identity.UUID, "{5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7}"},
		"a URN UUID":                                      {identity.UUID, "urn:uuid:5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7"},
		"a UUID with dashes and underscores":              {identity.UUID, "5f1a6c3e_9b2d-4e7f-8a01-c2d3e4f5a6b7"},
		"a PEM of another type":                           {identity.Cert, key},
		"a PEM that is not DER":                           {identity.Cert, junk},
		"certificate DER in a CRL PEM":                    {identity.Cert, crl},
		"a stray BEGIN CERTIFICATE line before a CRL PEM": {identity.Cert, "-----BEGIN CERTIFICATE-----\n" + crl},
		"two certificates":                                {identity.Cert, block + block},
		"a certificate with text after":                   {identity.Cert, block + "trailing"},
		"text before a certificate":                       {identity.Cert, "leading\n" + block},
		"no PEM at all":                                   {identity.Cert, "MIIB"},
		"an empty serial":                                 {identity.Serial, ""},
		"an empty secret":                                 {identity.Secret, ""},
		"a secret that is not valid UTF-8":                {identity.Secret, "pw\xff"},
		"an unset class":                                  {identity.Class(""), "S-PLANTED-0001"},
		"an unknown class":                                {identity.Class("serials"), "S-PLANTED-0001"},
		"a class in another case":                         {identity.Class("Serial"), "S-PLANTED-0001"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			got, err := identity.Notations(c.class, c.value)
			if err == nil {
				t.Fatalf("Notations(%q, %q) = %q, nil; want a refusal", c.class, c.value, got)
			}
			unknown := c.class == "serials" || c.class == "Serial"
			text := err.Error()
			q := cmp.Or(part[name], c.value)
			if q != "" && strings.Contains(text, q) || unknown && strings.Contains(text, string(c.class)) {
				t.Fatalf("Notations(%q, %q): an error that quotes its input: %v", c.class, c.value, err)
			}
			if errors.Unwrap(err) != nil {
				t.Fatalf("Notations(%q, %q): an error that wraps another package's: %v", c.class, c.value, err)
			}
		})
	}
}

// certificate is a self-signed certificate as PEM, and its DER.
func certificate(t testing.TB) (string, []byte) { return certificateOf(t, "bmc-planted.example", 0) }

// badHost is a host a certificate's URI name holds that the certificate parser refuses, quoting it.
const badHost = "planted..example"

// certificateOf is a self-signed certificate with the common name cn, from a key seeded with seed.
func certificateOf(t testing.TB, cn string, seed byte) (string, []byte) {
	t.Helper()
	return certificateEdited(t, cn, seed, nil)
}

// certificateWith is the certificate of certificate, as PEM, with edit applied to its template.
func certificateWith(t testing.TB, edit func(*x509.Certificate)) string {
	t.Helper()
	block, _ := certificateEdited(t, "bmc-planted.example", 0, edit)
	return block
}

func certificateEdited(t testing.TB, cn string, seed byte, edit func(*x509.Certificate)) (string, []byte) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(int64(seed) + 1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if edit != nil {
		edit(tpl)
	}
	der, err := x509.CreateCertificate(nil, tpl, tpl, priv.Public(), priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), der
}

// checkEscaped requires escaped, quoted, to decode to s, and each of its escapes to stand for a
// quote, a backslash or a control character; how an escape is spelt is the encoder's choice.
func checkEscaped(t *testing.T, s, escaped string) {
	t.Helper()
	var back string
	if err := json.Unmarshal([]byte(`"`+escaped+`"`), &back); err != nil || back != s {
		t.Errorf("JSON-escaped %q decodes to %q (%v), want %q", escaped, back, err, s)
		return
	}
	for rest := escaped; ; {
		i := strings.IndexByte(rest, '\\')
		if i < 0 {
			return
		}
		n := 2
		if rest[i+1] == 'u' {
			n = 6
		}
		var r string
		err := json.Unmarshal([]byte(`"`+rest[i:i+n]+`"`), &r)
		if err != nil || r != `"` && r != `\` && (len(r) != 1 || r[0] >= 0x20) {
			t.Errorf("JSON-escaped %q escapes %q", escaped, rest[i:i+n])
		}
		rest = rest[i+n:]
	}
}
