// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"

	"golang.org/x/crypto/scrypt"
)

// Key is what a resume knows an earlier run's secrets by without holding them: stretched from the password, which
// the operator gives again, and a capture's salt.
type Key struct{ mac func() []byte }

// Digest is a secret's form as a key knows it: its length and a MAC, and nothing a guess at the password could be
// tested against without the form itself.
type Digest struct {
	Len int
	MAC [16]byte
}

// NewKey is the key stretched from password and salt, at a cost that makes each guess at the password dear: paid once,
// by Make or by the key's first use.
func NewKey(password string, salt []byte) Key {
	salt = bytes.Clone(salt)
	return Key{mac: sync.OnceValue(func() []byte {
		stretched()
		k, err := scrypt.Key([]byte(password), salt, scryptCost, 8, 1, 32)
		if err != nil {
			panic(err) // only parameters out of scrypt's range fail, and these are fixed within it
		}
		return k
	})}
}

// Make stretches k now, for a caller about to handle what only k can record.
func (k Key) Make() { k.mac() }

// scryptCost is scrypt's N: a testhooks build lowers it, so each of a test's many runs is not a key's full cost.
var scryptCost = 1 << 15

// Digest is v's digest under k.
func (k Key) Digest(v string) Digest {
	return Digest{Len: len(v), MAC: k.sum(v)}
}

func (k Key) sum(v string) [16]byte {
	m := hmac.New(sha256.New, k.mac())
	m.Write([]byte(v))
	return [16]byte(m.Sum(nil))
}

// Digests are the digests under k of each form Add would replace secret in.
func (k Key) Digests(secret string) []Digest {
	var out []Digest
	seen := map[string]bool{}
	for _, f := range forms(secret) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, k.Digest(f))
		}
	}
	return out
}

// Matches says whether v is the form d is the digest of, under k.
func (k Key) Matches(d Digest, v string) bool {
	sum := k.sum(v)
	return len(v) == d.Len && hmac.Equal(d.MAC[:], sum[:])
}

// Recall makes s replace, from now on, each form ds are the digests of under k, where it meets one whole: as a JSON
// string's value, or as a value RecallValue is given. The form, once met, is replaced as a secret is, wherever it
// is met after: a Reader replaces it from the value's first byte on, however the body is read, and Again, given
// the body after, replaces it before there too. A form met only within a longer string is not recalled.
func (s *Scrub) Recall(k Key, ds []Digest) {
	s.key = k
	if s.recalled == nil {
		s.recalled = map[int][][16]byte{}
	}
	for _, d := range ds {
		if d.Len > 0 {
			k.Make()
			s.recalled[d.Len] = append(s.recalled[d.Len], d.MAC)
			s.longest = max(s.longest, maxEscaped*d.Len+2)
		}
	}
}

// maxEscaped is the most bytes a JSON writer spends on one byte of a string: \u and four hex digits.
const maxEscaped = 6

// RecallValue holds v as a secret when it is whole a form Recall was given the digest of.
func (s *Scrub) RecallValue(v string) {
	if macs := s.recalled[len(v)]; len(macs) > 0 {
		s.match(v, v, macs)
	}
}

// match holds v and raw as secrets when v is whole a form of macs, and says whether it was.
func (s *Scrub) match(v, raw string, macs [][16]byte) bool {
	j := slices.Index(macs, s.key.sum(v))
	if j < 0 {
		return false
	}
	if macs = slices.Delete(macs, j, j+1); len(macs) == 0 {
		delete(s.recalled, len(v))
	} else {
		s.recalled[len(v)] = macs
	}
	had := len(s.needles)
	s.Add(v)
	s.hold(raw)
	for k := had; k < len(s.needles); k++ {
		s.wild = append(s.wild, k)
		s.wildest = max(s.wildest, len(s.needles[k]))
	}
	return true
}

// recall holds as a secret each JSON string in b whose value is whole a form Recall was given the digest of. It
// takes each run of bytes between two quotes no backslash escapes as a string, the gaps between strings too: in
// JSON a gap holds a colon or a comma, so is no form, and elsewhere one taken for a form only redacts more.
func (s *Scrub) recall(b []byte, st *stream) {
	if len(s.recalled) == 0 || st.again {
		return
	}
	step(len(b))
	open := -1
	for i, c := range b {
		if c != '"' {
			continue
		}
		k := i
		for k > 0 && b[k-1] == '\\' {
			k--
		}
		if escapes := i - k; k == 0 && (escapes+st.slashes)%2 == 1 || k > 0 && escapes%2 == 1 {
			continue
		}
		if had := len(s.needles); open >= 0 && s.recallString(b[open+1:i]) {
			if st.from == nil {
				st.from = map[int]int64{}
			}
			for k := had; k < len(s.needles); k++ {
				st.from[k] = st.base + int64(open+1)
			}
		}
		open = i
	}
}

func (s *Scrub) recallString(raw []byte) bool {
	if !slices.Contains(raw, '\\') {
		macs := s.recalled[len(raw)]
		return len(macs) > 0 && s.match(string(raw), string(raw), macs)
	}
	var v string
	if !s.mayRecall(len(raw)) || json.Unmarshal(append(append([]byte{'"'}, raw...), '"'), &v) != nil {
		return false
	}
	macs := s.recalled[len(v)]
	return len(macs) > 0 && s.match(v, string(raw), macs)
}

// mayRecall says whether a string written in n bytes, escapes included, may hold a value of a length recalled.
func (s *Scrub) mayRecall(n int) bool {
	for l := range s.recalled {
		if l <= n && maxEscaped*l >= n {
			return true
		}
	}
	return false
}
