// SPDX-License-Identifier: BSD-3-Clause

package identity

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Notations returns each form value is written in for its class.
func Notations(c Class, value string) ([]string, error) {
	if value == "" {
		return nil, errors.New("identity: empty value")
	}
	if !c.Known() {
		return nil, errUnknownClass
	}
	if f := c.info().notations; f != nil {
		return f(value)
	}
	return []string{value}, nil
}

// errUnknownClass is the refusal of a class name no value has: it may come from a file, so it is not quoted.
var errUnknownClass = errors.New("identity: an unknown class")

// form is a way to group a run of hex digits: widths of digits between separators.
type form struct {
	sep    string
	widths []int
}

var (
	macForms = []form{
		{":", []int{2, 2, 2, 2, 2, 2}}, {"-", []int{2, 2, 2, 2, 2, 2}}, {".", []int{4, 4, 4}}, {"", []int{12}},
	}
	uuidForms = []form{{"-", []int{8, 4, 4, 4, 12}}, {"", []int{32}}, {"_", []int{8, 4, 4, 4, 12}}}
)

func (f form) digits() int {
	n := 0
	for _, w := range f.widths {
		n += w
	}
	return n
}

func (f form) write(digits string) string {
	groups := make([]string, len(f.widths))
	for i, w := range f.widths {
		groups[i], digits = digits[:w], digits[w:]
	}
	return strings.Join(groups, f.sep)
}

// hexNotations reads value in any of forms, with either case of digit, and writes it in each, upper
// case then lower.
func hexNotations(c Class, value string, forms []form) ([]string, error) {
	for _, f := range forms {
		digits := strings.ReplaceAll(value, f.sep, "")
		_, err := hex.DecodeString(digits)
		if err != nil || len(digits) != f.digits() || !strings.EqualFold(f.write(digits), value) {
			continue
		}
		var out []string
		for _, g := range forms {
			out = append(out, g.write(strings.ToUpper(digits)), g.write(strings.ToLower(digits)))
		}
		return out, nil
	}
	return nil, fmt.Errorf("identity: not a %s", c)
}

func certNotations(value string) ([]string, error) {
	block, rest := pem.Decode([]byte(value))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 || !strings.HasPrefix(value, "-----BEGIN ") {
		return nil, errors.New("identity: not one PEM certificate")
	}
	// The parser's errors may quote a name the certificate holds.
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return nil, errNotOfClass
	}
	sum := sha256.Sum256(block.Bytes)
	bare := hex.EncodeToString(sum[:])
	pairs := make([]string, len(sum))
	for i := range pairs {
		pairs[i] = bare[2*i : 2*i+2]
	}
	return []string{value, strings.ToUpper(strings.Join(pairs, ":")), bare}, nil
}

func secretNotations(value string) ([]string, error) {
	quoted, err := jsontext.AppendQuote(nil, value)
	if err != nil {
		return nil, errNotOfClass
	}
	var percent strings.Builder
	for _, b := range []byte(value) {
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || strings.IndexByte("-._~", b) >= 0 {
			percent.WriteByte(b)
		} else {
			fmt.Fprintf(&percent, "%%%02X", b)
		}
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(value))
	return []string{value, string(quoted[1 : len(quoted)-1]), percent.String(), encoded}, nil
}

// Unpad is a dotted quad of decimal octets, each of one to three digits, with the zeros that pad them removed.
func Unpad(t string) (string, bool) {
	parts := strings.Split(t, ".")
	if len(parts) != 4 {
		return "", false
	}
	for i, p := range parts {
		if p == "" || len(p) > 3 || strings.Trim(p, "0123456789") != "" {
			return "", false
		}
		n, _ := strconv.Atoi(p)
		if n > 255 {
			return "", false
		}
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, "."), true
}
