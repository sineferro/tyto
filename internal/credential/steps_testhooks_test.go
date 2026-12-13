// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package credential

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// TestChallengeLinear holds that reading a challenge reads bytes in step with its length: a reader that looked
// ahead from every token for the end of a redaction once read four times as much at twice the length.
func TestChallengeLinear(t *testing.T) {
	cost := func(v string) int64 {
		before := Steps()
		RedactChallenge(v)
		return Steps() - before
	}
	for _, unit := range []string{"a,", "a=b,", "a=\"<\",", "Basic x, "} {
		small, large := strings.Repeat(unit, 4<<10)+">", strings.Repeat(unit, 32<<10)+">"
		s, l := cost(small), cost(large)
		if s < int64(len(small)) || l > 9*s {
			t.Errorf("%q: %d bytes read for %d, %d for %d; want at least one per byte and no more than in step",
				unit, s, len(small), l, len(large))
		}
	}
}

// TestScrubLinear holds that the bytes the Reader's searches read grow in step with the body however small the reads,
// by no more than twice the longest secret a byte, as the read-ahead reads a byte again, with a self-overlapping
// secret as long as a token may be met at every byte: twice the body is twice the work, and a byte at a time no
// more than read whole, give or take a constant. A match read at each byte reads the secret whole.
func TestScrubLinear(t *testing.T) {
	const token = 4 << 10
	var s Scrub
	s.Add("fake-pass")
	s.Add(strings.Repeat("<", token))
	cost := func(r io.Reader) int64 {
		before := Steps()
		if _, err := io.Copy(io.Discard, s.Reader(r)); err != nil {
			t.Fatal(err)
		}
		return Steps() - before
	}
	body := strings.Repeat("<", 256<<10)
	whole, bytewise := cost(strings.NewReader(body)), cost(iotest.OneByteReader(strings.NewReader(body)))
	twice := cost(strings.NewReader(body + body))
	if whole < int64(len(body))*token/2 || bytewise > 2*whole || twice > 2*whole+whole/8 ||
		whole > int64(len(body))*(2*token+64) {
		t.Errorf("a body of %d bytes read %d bytes whole, %d a byte at a time, and twice the body %d; want in step, "+
			"and no more than twice the secret's length a byte", len(body), whole, bytewise, twice)
	}
}

// TestRecallLinear holds that recalling digests costs a bounded number of steps a byte for each length they hold,
// however small the reads.
func TestRecallLinear(t *testing.T) {
	key := NewKey("fake-pass", []byte("salt"))
	var digests []Digest
	for i := range 8 {
		digests = append(digests, key.Digests(strings.Repeat(string(rune('a'+i)), 32))...)
	}
	body := strings.Repeat("abcdefgh", (256<<10)/8)
	cost := func(r io.Reader) int64 {
		var s Scrub
		s.Recall(key, digests)
		before := Steps()
		if _, err := io.Copy(io.Discard, s.Reader(r)); err != nil {
			t.Fatal(err)
		}
		return Steps() - before
	}
	whole, bytewise := cost(strings.NewReader(body)), cost(iotest.OneByteReader(strings.NewReader(body)))
	if whole == 0 || bytewise > 4*whole {
		t.Errorf("read whole it took %d steps, a byte at a time %d; want both counted and in step", whole, bytewise)
	}
}

// TestAgainLinear holds that reading a body again grows in step with it however small the reads, by a bounded
// multiple of the recalled forms' lengths for each redaction, with a body all redactions of one byte each beside a
// byte a self-overlapping recalled form may start or end with: twice the body is twice the work.
func TestAgainLinear(t *testing.T) {
	key := NewKey("fake-pass", []byte("salt"))
	v := strings.Repeat("a", 256)
	var s Scrub
	s.Recall(key, key.Digests(v))
	s.RecallValue(v)
	forms := 0
	for _, k := range s.wild {
		forms += len(s.needles[k])
	}
	cost := func(r io.Reader) int64 {
		before := Steps()
		if _, err := io.Copy(io.Discard, s.Again(r)); err != nil {
			t.Fatal(err)
		}
		return Steps() - before
	}
	const unit = "<redacted:1>a"
	body := strings.Repeat(unit, (64<<10)/len(unit))
	marks := int64(len(body) / len(unit))
	whole, bytewise := cost(strings.NewReader(body)), cost(iotest.OneByteReader(strings.NewReader(body)))
	twice := cost(strings.NewReader(body + body))
	if whole < 2*marks*int64(forms) || bytewise > 2*whole || twice > 2*whole+whole/8 || whole > 5*marks*int64(forms) {
		t.Errorf("%d redactions read again took %d steps whole, %d a byte at a time, and twice the body %d; want in "+
			"step, and from two to five times the recalled forms' %d bytes a redaction", marks, whole, bytewise, twice,
			forms)
	}
}
