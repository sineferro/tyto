// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

func vocabText(names ...string) []byte {
	body := ""
	for _, n := range names {
		body += n + "\n"
	}
	sum := sha256.Sum256([]byte(body))
	return []byte("# DSP8010 1.0\n# sha256 " + hex.EncodeToString(sum[:]) + "\n" + body)
}

func TestVocabulary(t *testing.T) {
	t.Run("the shipped file parses and holds DMTF names", func(t *testing.T) {
		v, err := rules.Shipped()
		if err != nil || v.Release == "" || !v.Has("Oem") || v.Has("RvExtra") {
			t.Fatalf("shipped vocabulary: %v %+v", err, v)
		}
	})
	t.Run("the shipped property names are the vocabulary's release, member names without enum values", func(t *testing.T) {
		v, err := rules.Shipped()
		if err != nil {
			t.Fatal(err)
		}
		p, err := rules.ShippedProperties()
		if err != nil || p.Release != v.Release {
			t.Fatalf("shipped properties: %v, release %q", err, p.Release)
		}
		for _, n := range []string{"AccessKey", "PasswordExpiration", "CommunityStrings", "Oem"} {
			if !p.Has(n) || !v.Has(n) {
				t.Errorf("%s: a property, not held", n)
			}
		}
		for _, n := range []string{"ProgrammedKey", "KeyValue", "UseLocalKey", "PasswordOnly"} {
			if p.Has(n) || !v.Has(n) {
				t.Errorf("%s: an enum value alone, held as a property %v, in the vocabulary %v", n, p.Has(n), v.Has(n))
			}
		}
	})
	t.Run("a well-formed file is read", func(t *testing.T) {
		v, err := rules.ParseVocabulary(vocabText("A", "B"))
		if err != nil || !v.Has("A") || !v.Has("B") || v.Has("C") || v.Release != "1.0" {
			t.Errorf("got %v %+v", err, v)
		}
	})
	for name, data := range map[string][]byte{
		"a changed name":   []byte(strings.Replace(string(vocabText("A", "B")), "B\n", "C\n", 1)),
		"an unsorted name": vocabText("B", "A"),
		"a repeated name":  vocabText("A", "A"),
		"an empty name":    vocabText("A", "", "B"),
		"a long name":      vocabText(strings.Repeat("x", rules.MaxVocabularyName+1)),
		"no header":        []byte("A\nB\n"),
		"no final newline": []byte(strings.TrimSuffix(string(vocabText("A")), "\n")),
		"too large":        append(vocabText("A"), make([]byte, rules.MaxVocabulary)...),
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if _, err := rules.ParseVocabulary(data); err == nil {
				t.Error("read")
			}
		})
	}
}
