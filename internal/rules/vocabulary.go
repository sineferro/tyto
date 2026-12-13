// SPDX-License-Identifier: BSD-3-Clause

package rules

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
)

//go:embed files/dmtf-vocabulary.txt
var vocabularyFile []byte

//go:embed files/dmtf-properties.txt
var propertiesFile []byte

const (
	// MaxVocabulary is the most bytes a vocabulary file holds.
	MaxVocabulary = 1 << 20
	// MaxVocabularyName is the most bytes of one name.
	MaxVocabularyName = 256
	// MaxVocabularyNames is the most names a vocabulary holds.
	MaxVocabularyNames = 1 << 16

	releaseHeader = "# DSP8010 "
	sumHeader     = "# sha256 "
)

var errVocabulary = errors.New("rules: not a vocabulary")

// Vocabulary is the member names of a published release of the DMTF schemas, which a displayed pointer may show.
type Vocabulary struct {
	Release string
	names   map[string]struct{}
	folded  map[string]struct{}
}

// Has says whether name is one of the vocabulary's.
func (v *Vocabulary) Has(name string) bool {
	_, ok := v.names[name]
	return ok
}

// HasFold says whether name is one of the vocabulary's, case aside.
func (v *Vocabulary) HasFold(name string) bool {
	_, ok := v.folded[strings.ToLower(name)]
	return ok
}

// ParseVocabulary reads a vocabulary file: a release line, a checksum line holding the SHA-256 of every line after
// it, then one name a line, sorted and apart.
func ParseVocabulary(data []byte) (*Vocabulary, error) {
	if len(data) > MaxVocabulary {
		return nil, errVocabulary
	}
	head, rest, _ := bytes.Cut(data, []byte("\n"))
	second, names, _ := bytes.Cut(rest, []byte("\n"))
	release, ok1 := strings.CutPrefix(string(head), releaseHeader)
	want, ok2 := strings.CutPrefix(string(second), sumHeader)
	if !ok1 || !ok2 || release == "" || len(release) > MaxVocabularyName {
		return nil, errVocabulary
	}
	if got := sha256.Sum256(names); hex.EncodeToString(got[:]) != want {
		return nil, errVocabulary
	}
	v := &Vocabulary{Release: release, names: map[string]struct{}{}, folded: map[string]struct{}{}}
	last := ""
	for len(names) > 0 {
		line, tail, found := bytes.Cut(names, []byte("\n"))
		names = tail
		if !found || len(line) == 0 || len(line) > MaxVocabularyName || len(v.names) >= MaxVocabularyNames ||
			string(line) <= last {
			return nil, errVocabulary
		}
		last = string(line)
		v.names[last] = struct{}{}
		v.folded[strings.ToLower(last)] = struct{}{}
	}
	return v, nil
}

var shipped = sync.OnceValues(func() (*Vocabulary, error) { return ParseVocabulary(vocabularyFile) })

// Shipped is the vocabulary built into the binary, which is the same in every run and every tool.
func Shipped() (*Vocabulary, error) { return shipped() }

var shippedProperties = sync.OnceValues(func() (*Vocabulary, error) { return ParseVocabulary(propertiesFile) })

// ShippedProperties is the property names of the shipped vocabulary's release, with none of its enum values: the
// names a schema gives a member, where the vocabulary also holds the words a member's value may be.
func ShippedProperties() (*Vocabulary, error) { return shippedProperties() }
