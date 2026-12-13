// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"encoding/base64"
	"encoding/hex"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

// TestRecall pins that a scrub recalls a form of an earlier token where it meets it whole, as a JSON string's value,
// escaped or not, or as a value it is given, and from then on wherever it meets it, the same however a body is
// read, a Reader from there on alone; and never a form met only within a longer string, under another key, or
// whose MAC does not agree.
func TestRecall(t *testing.T) {
	const token = "tokEarlier7f3aQZ"
	b64 := base64.StdEncoding.EncodeToString([]byte(token))
	salt := []byte("a capture's salt, thirty-two b!!")
	key := NewKey("fake-pass", salt)
	recalling := func(k Key, ds []Digest) *Scrub {
		var s Scrub
		s.Recall(k, ds)
		return &s
	}
	hexed := hex.EncodeToString([]byte(token))
	body := `{"A":"x` + token + `","B":"` + token + `","C":"` + b64 + `","D":"` + token + `y","E":"x` + hexed + `"}`
	want := `{"A":"x` + token + `","B":"` + Redaction(len(token)) + `","C":"` + Redaction(len(b64)) +
		`","D":"` + Redaction(len(token)) + `y","E":"x` + Redaction(len(hexed)) + `"}`
	t.Run("from where it is met whole on, however much of a long body each read gives", func(t *testing.T) {
		long := strings.Repeat("0", 142) + `"00"` + strings.Repeat("0", 3) // "00" is the hex form of a NUL
		want := strings.Repeat("0", 142) + `"` + Redaction(2) + `"` + Redaction(3)
		for _, step := range []int{1, 2, 7, 64, 145, 1000} {
			got, err := io.ReadAll(recalling(key, key.Digests("\x00")).Reader(&chunked{b: []byte(long), step: step}))
			if err != nil || string(got) != want {
				t.Errorf("read %d bytes at a time: %q (%v), want %q", step, got, err, want)
			}
		}
	})
	t.Run("not a quote a run of backslashes a read cut through escapes", func(t *testing.T) {
		// Reads here end at offsets 39 and 78. Seven, 101 (past a whole read) or one backslash escapes the quote
		// after it, whatever ran up to the read before; "0" there is within a longer string.
		for _, body := range []string{
			strings.Repeat("a", 31) + `"` + strings.Repeat(`\`, 7) + `"0"` + strings.Repeat("0", 40),
			strings.Repeat("a", 31) + `"` + strings.Repeat(`\`, 101) + `"0"` + strings.Repeat("0", 40),
			strings.Repeat("a", 31) + `"` + strings.Repeat(`\`, 7) + strings.Repeat("a", 38) + `\"0"` + strings.Repeat("0", 40),
		} {
			for step := range 40 {
				got, err := io.ReadAll(recalling(key, key.Digests("0")).Reader(&chunked{b: []byte(body), step: step + 1}))
				if err != nil || string(got) != body {
					t.Errorf("%q read %d bytes at a time: %q (%v), want it as it was", body, step+1, got, err)
					break
				}
			}
		}
	})
	t.Run("from the value's first byte, not its quote", func(t *testing.T) {
		const quoting = `"\` // its own form starts at the quote that opens its escaped value
		body := `{"A":"\"\\"}`
		got, err := io.ReadAll(recalling(key, key.Digests(quoting)).Reader(strings.NewReader(body)))
		if err != nil || string(got) != `{"A":"`+Redaction(4)+`"}` {
			t.Errorf("read %s: %s (%v)", body, got, err)
		}
		// Read again, the quote before the redaction is the form's first byte, the redaction standing for the rest.
		if got := recalling(key, key.Digests(quoting)).String(body); got != `{"A":`+Redaction(5)+`"}` {
			t.Errorf("String(%s) = %s", body, got)
		}
	})
	t.Run("a form met whole, then wherever met, read whole or a byte at a time", func(t *testing.T) {
		for _, r := range []func(string) io.Reader{
			func(v string) io.Reader { return strings.NewReader(v) },
			func(v string) io.Reader { return iotest.OneByteReader(strings.NewReader(v)) },
		} {
			got, err := io.ReadAll(recalling(key, key.Digests(token)).Reader(r(body)))
			if err != nil || string(got) != want {
				t.Errorf("read %q (%v), want %q", got, err, want)
			}
		}
	})
	t.Run("a value written with escapes", func(t *testing.T) {
		escaped := `"` + `\u0074\u006f` + token[2:] + `"` // of a length no form has
		if got := recalling(key, key.Digests(token)).String(escaped); got != `"`+Redaction(len(escaped)-2)+`"` {
			t.Errorf("String(%s) = %s", escaped, got)
		}
	})
	t.Run("a value given whole", func(t *testing.T) {
		s := recalling(key, key.Digests(token))
		s.RecallValue("/Sessions/" + token)
		if got := s.String(token); got != token {
			t.Errorf("a longer value recalled the token: %q", got)
		}
		s.RecallValue(token)
		if got := s.String("/Sessions/" + token); got != "/Sessions/"+Redaction(len(token)) {
			t.Errorf("String = %q", got)
		}
	})
	t.Run("not a form met only within a longer string", func(t *testing.T) {
		within := `{"A":"x\"` + token + `","D":"` + token + `y"}`
		if got := recalling(key, key.Digests(token)).String(within); got != within {
			t.Errorf("String = %q, want it as it was", got)
		}
	})
	t.Run("nothing under another key, of another secret, or whose MAC does not agree", func(t *testing.T) {
		flipped := key.Digest(token)
		flipped.MAC[0] ^= 1
		for _, s := range []*Scrub{recalling(NewKey("other-pass", salt), key.Digests(token)),
			recalling(NewKey("fake-pass", []byte("another salt")), key.Digests(token)),
			recalling(key, key.Digests("zzzUnrelated0000")), recalling(key, []Digest{flipped})} {
			if got := s.String(body); got != body {
				t.Errorf("String = %q, want it as it was", got)
			}
		}
	})
	t.Run("matching only the digest's form", func(t *testing.T) {
		d := key.Digest(token)
		if !key.Matches(d, token) || key.Matches(d, token[1:]+"x") || NewKey("other", salt).Matches(d, token) {
			t.Error("Matches confirms another value, or not the one")
		}
	})
}

// TestAgain pins that a body a form was recalled in, read again, has the form replaced from its start too, the same
// however either reading reads; that the second reading keeps each redaction whole, a marker-shaped text that is
// none taken as text, and recalls nothing; and that a secret a redaction took part of keeps the rest.
func TestAgain(t *testing.T) {
	key := NewKey("fake-pass", []byte("a capture's salt, thirty-two b!!"))
	const token = "tok-0123456789abcdef"
	twice := func(s *Scrub, body string, step int) (string, bool) {
		r := s.Reader(&chunked{b: []byte(body), step: step})
		once, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		again, err := io.ReadAll(s.Again(&chunked{b: once, step: step}))
		if err != nil {
			t.Fatal(err)
		}
		return string(again), Recalled(r)
	}
	t.Run("a link before the value recalled, however read", func(t *testing.T) {
		body := `{"Next":{"@odata.id":"/redfish/v1/Echo/` + token + `"},"Description":"` + token + `"}`
		want := `{"Next":{"@odata.id":"/redfish/v1/Echo/` + Redaction(len(token)) + `"},"Description":"` +
			Redaction(len(token)) + `"}`
		for step := range 120 {
			var s Scrub
			s.Recall(key, key.Digests(token))
			if got, recalled := twice(&s, body, step+1); got != want || !recalled {
				t.Errorf("read %d bytes at a time: %q, recalled %t; want %q", step+1, got, recalled, want)
			}
		}
	})
	t.Run("redactions kept whole, a text shaped like one is none, however read", func(t *testing.T) {
		var s Scrub
		s.Add("act")
		body := "a <redacted:9> <redacted:x> act"
		want := "a <redacted:9> <red" + Redaction(3) + "ed:x> " + Redaction(3)
		for step := range 20 {
			if got, _ := io.ReadAll(s.Again(&chunked{b: []byte(body), step: step + 1})); string(got) != want {
				t.Errorf("read %d bytes at a time: %q, want %q", step+1, got, want)
			}
		}
	})
	t.Run("redactions kept whole across reads, a long one's union ending at one", func(t *testing.T) {
		var s Scrub
		s.Add("act")
		body := strings.Repeat("x ", 40) + strings.Repeat("<redacted:9> act ", 12)
		want := strings.ReplaceAll(body, " act ", " "+Redaction(3)+" ")
		for step := range 40 {
			if got, _ := io.ReadAll(s.Again(&chunked{b: []byte(body), step: step + 1})); string(got) != want {
				t.Errorf("read %d bytes at a time: %q, want %q", step+1, got, want)
				break
			}
		}
		// A union past a span's bound is redacted in parts, held over reads; what follows a redaction is its own.
		var a Scrub
		a.Add("aa")
		long := strings.Repeat("a", 128004) + "<redacted:1>aaab"
		got, _ := io.ReadAll(a.Again(&chunked{b: []byte(long), step: 1000}))
		if !strings.HasSuffix(string(got), "<redacted:1>"+Redaction(3)+"b") {
			t.Errorf("a union past its span's bound before a redaction: ...%q", got[max(0, len(got)-60):])
		}
	})
	t.Run("recalling nothing", func(t *testing.T) {
		var s Scrub
		s.Recall(key, key.Digests(token))
		body := `{"A":"` + token + `"}`
		if got, _ := io.ReadAll(s.Again(strings.NewReader(body))); string(got) != body || s.String(body) == body {
			t.Errorf("read again: %q, want it as it was, and still recalled after", got)
		}
	})
	t.Run("the rest of a secret a redaction took part of, however read", func(t *testing.T) {
		const other = "bcXYZ0123456789ab"
		body := "abc" + other[2:] + ` "` + other + `"`
		want := Redaction(3+len(other)-2) + ` "` + Redaction(len(other)) + `"`
		for step := range 60 {
			var s Scrub
			s.Add("abc")
			s.Recall(key, key.Digests(other))
			if got, _ := twice(&s, body, step+1); got != want {
				t.Errorf("read %d bytes at a time: %q, want %q", step+1, got, want)
			}
		}
		var s Scrub
		s.Add("abc")
		s.Recall(key, key.Digests(other))
		if got := s.String(body); got != want {
			t.Errorf("String = %q, want %q", got, want)
		}
	})
	t.Run("a redaction stands for as many bytes as it says, of any value, and takes what it touches", func(t *testing.T) {
		const form = "abcdefghijklmnopq"
		big := strconv.Itoa(math.MaxInt)
		for _, c := range []struct{ name, body, want string }{
			{"its head in one", "<redacted:2>cdefghijklmnopq.", Redaction(17) + "."},
			{"its head longer than one", "<redacted:1>cdefghijklmnopq.", "<redacted:1>cdefghijklmnopq."},
			{"its head in a longer one", "<redacted:9>cdefghijklmnopq.", Redaction(24) + "."},
			{"either side of one", ".abc<redacted:3>ghijklmnopq.", "." + Redaction(17) + "."},
			{"either side of one too long", ".abc<redacted:4>ghijklmnopq.", ".abc<redacted:4>ghijklmnopq."},
			{"across two", ".ab<redacted:2>ef<redacted:3>jklmnopq.", "." + Redaction(17) + "."},
			{"its tail in one at the end", ".abcdefghijklmn<redacted:5>", "." + Redaction(19)},
			{"its tail filling one", ".abcdefghijklmn<redacted:3>.", "." + Redaction(17) + "."},
			{"one of none standing for one", ".abcdefgh<redacted:0>jklmnopq.", "." + Redaction(17) + "."},
			{"two of the most", "<redacted:" + big + "><redacted:" + big + ">bcdefghijklmnopq.",
				"<redacted:" + big + "><redacted:" + big + ">."},
			{"its rest touching another secret", "<redacted:2>cdefghijklmnopqWXYZ", Redaction(17) + Redaction(4)},
			{"its rest overlapping another secret", "<redacted:2>cdefghijklmnopqrs", Redaction(19)},
			{"two apart, each its own", "<redacted:2>cdefghijklmnopq<redacted:2>cdefghijklmnopq",
				Redaction(17) + Redaction(17)},
		} {
			for step := range 40 {
				var s Scrub
				s.Add("WXYZ")
				s.Add("pqrs")
				s.Recall(key, key.Digests(form))
				s.RecallValue(form)
				if got, _ := io.ReadAll(s.Again(&chunked{b: []byte(c.body), step: step + 1})); string(got) != c.want {
					t.Errorf("%s, read %d bytes at a time: %q, want %q", c.name, step+1, got, c.want)
					break
				}
			}
		}
	})
	t.Run("a redaction's fragments wherever the reads fall", func(t *testing.T) {
		form := strings.Repeat("abcdefghij", 6)
		var s Scrub
		s.Recall(key, key.Digests(form))
		s.RecallValue(form)
		for pad := 4150; pad < 4350; pad++ { // about where the first read-ahead, twice the longest it may hold, ends
			body := strings.Repeat("x", pad) + "." + form[:3] + "<redacted:3>" + form[6:] + "." + strings.Repeat("y", pad)
			want := strings.Repeat("x", pad) + "." + Redaction(len(form)) + "." + strings.Repeat("y", pad)
			for _, step := range []int{1, 64} {
				if got, _ := io.ReadAll(s.Again(&chunked{b: []byte(body), step: step})); string(got) != want {
					t.Fatalf("after %d bytes, read %d at a time: ...%q", pad, step, got[pad-4:min(len(got), pad+80)])
				}
			}
		}
	})
	t.Run("a cut within a form met whole after it keeps none of it, and all but what a form could be", func(t *testing.T) {
		body := `{"D":"` + strings.Repeat("x", 400) + `","Next":{"@odata.id":"/redfish/v1/Echo/` + token +
			`"},"Description":"` + token + `"}`
		var s Scrub
		s.Recall(key, key.Digests(token))
		once, _ := io.ReadAll(s.Reader(strings.NewReader(body)))
		want := strings.ReplaceAll(body, token, Redaction(len(token)))
		at := strings.Index(string(once), token)
		for _, cut := range []int{at + 1, at + 6, at + len(token) - 1} {
			for step := range 20 {
				got, _ := io.ReadAll(s.AgainCut(&chunked{b: once[:cut], step: step + 1}))
				// What the cut leaves undecided is no more than a form could stand for, as escaped as it may be.
				if !strings.HasPrefix(want, string(got)) || len(got) < cut-s.longest-maxMarker {
					t.Errorf("cut %d bytes in, read %d at a time: %q", cut-at, step+1, got)
					break
				}
			}
			// Again takes the cut for the body's end, so the form's start before it is no form.
			got, _ := io.ReadAll(s.Again(strings.NewReader(string(once[:cut]))))
			if !strings.Contains(string(got), token[:cut-at]) {
				t.Errorf("cut %d bytes in, Again kept %q, want the start it cannot tell", cut-at, got)
			}
		}
	})
	t.Run("a secret held from the start takes no redaction's bytes", func(t *testing.T) {
		var s Scrub
		s.Add("abcdefghijklmnopq")
		body := "<redacted:2>cdefghijklmnopq."
		if got, _ := io.ReadAll(s.Again(strings.NewReader(body))); string(got) != body {
			t.Errorf("read again: %q, want it as it was", got)
		}
	})
}
