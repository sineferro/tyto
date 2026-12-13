// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func FuzzRedactChallenge(f *testing.F) {
	for _, s := range []string{`Basic realm="RvRealm1"`, `Digest realm="r", nonce="n0nceVal7", opaque=0paque1, qop="auth"`,
		`Bearer realm="a\"b", error="invalid_token", Basic realm="x"`, `Negotiate YIIGtoken68==`, `NTLM, Negotiate`,
		`Negotiate <redacted:13>, Basic realm="x"`, `realm="open`, `=`, `Basic realm = x`, `Bearer s3cretTok x`,
		`Negotiate s3cret== x`, `Bearer <redacted:3>s3cr`, `Digest realm=r s3cr==`, `s3cr, nextnonce="n3xt"`,
		`0=`, `s3cr3t==`, `0= 0`, `0" 0`} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, v string, info bool) {
		name := "WWW-Authenticate"
		if info {
			name = "Authentication-Info"
		}
		out, n, secrets := RedactChallengeOf(name, v)
		again, more, still := RedactChallengeOf(name, out)
		if again != out || more != 0 || len(still) != 0 {
			t.Fatalf("redacting %q again gave %q, %d and %q", out, again, more, still)
		}
		for _, x := range secrets {
			if len(x) > len(v) {
				t.Fatalf("a value %q longer than the header %q", x, v)
			}
		}
		if len(secrets) > n || strings.Count(out, "<redacted:") < n {
			t.Fatalf("%q marks fewer than the %d redacted, or of them %d are secrets", out, n, len(secrets))
		}
		if strings.Contains(v, "\x01") {
			return // the shape's own stand-in for a redaction
		}
		grammar := challengeShape
		if info {
			grammar = infoShape
		}
		for part := range strings.SplitSeq(shapeOf(out), ",") {
			if !grammar.MatchString(part) {
				t.Fatalf("%s: %q became %q, whose part %q keeps a word that is neither a scheme nor a name", name, v, out, part)
			}
		}
	})
}

// What may survive a redaction, each redaction standing as \x01: in each comma-separated part, a scheme at its start,
// then parameter names each before its equals sign, redactions, and blanks.
var (
	shapeWord      = "[!#$%&'*+.^_`|~0-9A-Za-z-]+"
	shapeItems     = `(?:` + shapeWord + `[ \t]*=[ \t]*(?:"\x01"?|\x01)|\x01|[ \t])*`
	challengeShape = regexp.MustCompile(`^[ \t]*(?:` + shapeWord + `(?:[ \t]|$))?` + shapeItems + `$`)
	infoShape      = regexp.MustCompile(`^` + shapeItems + `$`)
)

// shapeOf is out with each redaction replaced by \x01.
func shapeOf(out string) string {
	var b strings.Builder
	for i := 0; i < len(out); {
		if m := MarkedAt(out[i:]); m > 0 {
			b.WriteByte(1)
			i += m
			continue
		}
		b.WriteByte(out[i])
		i++
	}
	return b.String()
}

// FuzzMarked holds the two readings of a redaction to one: a value is one redaction just when one runs to its end.
func FuzzMarked(f *testing.F) {
	for _, s := range []string{"<redacted:0>", "<redacted:12>", "<redacted:012>", "<redacted:" + strings.Repeat("0", 20) + ">",
		"<redacted:9223372036854775807>", "<redacted:9223372036854775808>", "<redacted:5>x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if Marked(v) != (MarkedAt(v) == len(v) && v != "") {
			t.Fatalf("Marked(%q) = %v, MarkedAt = %d", v, Marked(v), MarkedAt(v))
		}
	})
}

// FuzzScrub holds the streaming scrub to the whole-value one however its input is split, and the whole-value one to
// a naive reading of what it replaces.
func FuzzScrub(f *testing.F) {
	f.Add("fake-pass", "stub-session-token-1", []byte(`{"D":"fake-pass","T":"stub-session-token-1","B":"ZmFrZS1wYXNz"}`),
		uint8(3))
	f.Add("ab", "abab", []byte("abababab"), uint8(1))
	f.Add(`p"/<`, "", []byte(`p\"\/< p%22%2F%3C`), uint8(0))
	f.Add("\x8f", "", []byte("\xcb\x8f"), uint8(0))
	f.Add("ab", "", []byte("abab"), uint8(2))
	f.Fuzz(func(t *testing.T, one, two string, body []byte, step uint8) {
		var s Scrub
		s.Add(one)
		s.Add(two)
		want := s.String(string(body))
		got, err := io.ReadAll(s.Reader(&chunked{b: body, step: int(step) + 1}))
		if err != nil || string(got) != want {
			t.Fatalf("read %q (%v), want %q", got, err, want)
		}
		needles := map[string]int{}
		for _, secret := range []string{one, two} {
			if secret != "" {
				for _, f := range forms(secret) {
					needles[f] = 0
				}
			}
		}
		if naive := naiveScrub(needles, string(body)); want != naive {
			t.Fatalf("%q became %q, naively %q", body, want, naive)
		}
	})
}

// FuzzRecall holds that a scrub recalling a token's digests reads a body, read again when it recalled a form, as
// String gives it, whatever the reads, as a naive reading gives it; that a further reading changes nothing, nor
// does one of a body nothing was recalled in; that a reading cut short, read again as cut, is a start of the body
// String gives; and that digests under another key change nothing.
func FuzzRecall(f *testing.F) {
	f.Add("stub-session-token-1", "", []byte(`{"T":"stub-session-token-1","U":"/S/stub-session-token-1"}`), uint8(3), uint16(3))
	f.Add("abab", "", []byte("abababab"), uint8(0), uint16(0))
	f.Add("x", "", []byte(""), uint8(1), uint16(1))
	f.Add("QpXyZ-kw", "", []byte(`{"T":"QpXyZ-kw","U":"/S/QpXyZ-kw"}`), uint8(2), uint16(2))
	f.Add("t1", "", []byte(`{"A":"t\u0031","B":"\"t1","C":"dDE="}`), uint8(4), uint16(4))
	f.Add("t1", "", []byte(`{"A":"t1","B":"xdDE="}`), uint8(5), uint16(5))
	f.Add("\x00", "", []byte(strings.Repeat("0", 142)+`"00"`), uint8(0x90), uint16(0x90))
	f.Add("0", "", []byte("0"+strings.Repeat(`\"`, 17)+`0\"\"0`+"1"+strings.Repeat("0", 33)), uint8(104), uint16(104))
	f.Add("0", "", []byte(strings.Repeat("a", 31)+`"`+strings.Repeat(`\`, 7)+`"0"`+strings.Repeat("0", 40)), uint8(0),
		uint16(0))
	f.Add("bcXYZ0123456789ab", "abc", []byte(`abcXYZ0123456789ab "bcXYZ0123456789ab"`), uint8(2), uint16(2))
	f.Add("abcdefghijklmnopq", "cd", []byte(`ab<redacted:1>ef`+"gh"+`<redacted:0>jklmnopq "abcdefghijklmnopq"`), uint8(6),
		uint16(6))
	f.Add("abcdefghijklmnopq", "hij", []byte(`abcdefg<redacted:2>hijklmnopq "abcdefghijklmnopq" <redacted:0>pq`), uint8(1),
		uint16(1))
	key, other := NewKey("fake-pass", []byte("salt")), NewKey("fake-pass", []byte("other salt"))
	f.Fuzz(func(t *testing.T, token, pw string, body []byte, step uint8, at uint16) {
		recalling := func(k Key) *Scrub {
			var s Scrub
			s.Add(pw)
			s.Recall(k, key.Digests(token))
			return &s
		}
		want := recalling(key).String(string(body))
		s := recalling(key)
		r := s.Reader(&chunked{b: body, step: int(step) + 1})
		once, err := io.ReadAll(r)
		got, aerr := io.ReadAll(s.Again(&chunked{b: once, step: int(step)/2 + 1}))
		if !Recalled(r) && string(got) != string(once) {
			t.Fatalf("nothing recalled, %q read again became %q", once, got)
		}
		if err != nil || aerr != nil || string(got) != want {
			t.Fatalf("read %q (%v, %v), want %q", got, err, aerr, want)
		}
		cut := once[:int(at)%(len(once)+1)]
		if kept, err := io.ReadAll(s.AgainCut(&chunked{b: cut, step: int(step)/3 + 1})); err != nil ||
			!strings.HasPrefix(want, string(kept)) {
			t.Fatalf("%q cut to %d bytes, read again as cut: %q (%v), want a start of %q", once, len(cut), kept, err, want)
		}
		if a, b, ok := stands(once), stands(got), !bytes.Contains(body, []byte(markerPrefix)); ok && a != b {
			t.Fatalf("%q, standing for %d bytes, read again became %q, for %d", once, a, got, b)
		}
		if naive := naiveRecall(token, pw, string(body)); want != naive {
			t.Fatalf("%q became %q, naively %q", body, want, naive)
		}
		if got := recalling(other).String(string(body)); got != naiveScrub(map[string]int{pw: 0}, string(body)) &&
			pw == "" {
			t.Fatalf("digests under another key made %q of %q", got, body)
		}
	})
}

// stands is how many bytes v stands for: its text, and each redaction's count.
func stands(v []byte) int {
	n := 0
	for i := 0; i < len(v); i++ {
		if m := MarkedAt(string(v[i:min(len(v), i+maxMarker)])); m > 0 {
			c, _ := strconv.Atoi(string(v[i+len(markerPrefix) : i+m-1]))
			n, i = n+max(c, 1), i+m-1
			continue
		}
		n++
	}
	return n
}

// naiveScrub is body with each run of overlapping occurrences of needles, each from the offset it maps to on,
// replaced by one redaction.
func naiveScrub(needles map[string]int, body string) string {
	type span struct{ start, end int }
	var spans []span
	for i := range len(body) {
		for n, from := range needles {
			if n != "" && i >= from && strings.HasPrefix(body[i:], n) {
				spans = append(spans, span{i, i + len(n)})
			}
		}
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var out strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		u := spans[i]
		for i++; i < len(spans) && spans[i].start < u.end; i++ {
			u.end = max(u.end, spans[i].end)
		}
		out.WriteString(body[at:u.start] + Redaction(u.end-u.start))
		at = u.end
	}
	return out.String() + body[at:]
}

// naiveRecall is body scrubbed of pw's forms, and of each form of token met whole between two quotes no backslash
// escapes, as written or as JSON decodes one written with escapes, in all its own forms and as written, from where
// it was first met; then, when one was, again from the start, each redaction standing for its count of any bytes,
// at least one, so a recalled form is met through it and joined to it.
func naiveRecall(token, pw, body string) string {
	var quotes []int
	for i := range len(body) {
		if body[i] == '"' && (i-len(strings.TrimRight(body[:i], `\`)))%2 == 0 {
			quotes = append(quotes, i)
		}
	}
	needles, met, recalled := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, n := range forms(pw) {
		if pw != "" {
			needles[n] = 0
		}
	}
	for i := 1; i < len(quotes); i++ {
		raw, v := body[quotes[i-1]+1:quotes[i]], ""
		if !strings.Contains(raw, `\`) {
			v = raw
		} else if json.Unmarshal([]byte(`"`+raw+`"`), &v) != nil {
			continue
		}
		if token == "" || met[v] || !slices.Contains(forms(token), v) {
			continue
		}
		met[v] = true
		for _, n := range append(forms(v), raw) {
			if _, ok := needles[n]; !ok {
				needles[n], recalled[n] = quotes[i-1]+1, true
			}
		}
	}
	once := naiveScrub(needles, body)
	if len(recalled) == 0 {
		return once
	}
	for n := range needles {
		needles[n] = 0
	}
	return naiveAgain(needles, recalled, once)
}

// naiveAgain is v read again for needles: each form in wild met through redactions too, by trying it at every
// place, and the bytes of it beside a redaction joined to that redaction.
func naiveAgain(needles map[string]int, wild map[string]bool, v string) string {
	type item struct {
		text string
		n    int64 // a redaction's count, at least one, or -1 for text
		as   string
	}
	var items []item
	for i, from := 0, 0; i <= len(v); i++ {
		m := 0
		if i < len(v) {
			m = MarkedAt(v[i:min(len(v), i+maxMarker)])
		}
		if m == 0 && i < len(v) {
			continue
		}
		if i > from {
			items = append(items, item{text: v[from:i], n: -1})
		}
		if m > 0 {
			c, _ := strconv.ParseInt(v[i+len(markerPrefix):i+m-1], 10, 64)
			items = append(items, item{n: max(c, 1), as: v[i : i+m]})
		}
		from, i = i+m, i+m-1
		if m == 0 {
			break
		}
	}
	lefts, rights := map[int]int{}, map[int]int{}
	for f := range wild {
		type at struct{ item, off int } // a byte of text, or of a redaction when off is -1
		var cells []at
		for k, it := range items {
			if it.n < 0 {
				for o := range len(it.text) {
					cells = append(cells, at{k, o})
				}
				continue
			}
			for range min(it.n, int64(len(f))) {
				cells = append(cells, at{k, -1})
			}
		}
		for p := 0; p+len(f) <= len(cells); p++ {
			wilds, ok := 0, true
			for j := range len(f) {
				c := cells[p+j]
				if c.off < 0 {
					wilds++
				} else if items[c.item].text[c.off] != f[j] {
					ok = false
					break
				}
			}
			if !ok || wilds == 0 || wilds == len(f) {
				continue
			}
			for j := 0; j < len(f); {
				c, e := cells[p+j], j
				for e+1 < len(f) && cells[p+e+1].item == c.item {
					e++
				}
				if text := items[c.item].text; c.off >= 0 {
					last := cells[p+e].off
					if j > 0 && c.off == 0 {
						lefts[c.item] = max(lefts[c.item], last+1)
					}
					if old, ok := rights[c.item]; e+1 < len(f) && last == len(text)-1 && (!ok || c.off < old) {
						rights[c.item] = c.off
					}
				}
				j = e + 1
			}
		}
	}
	type union struct {
		start, end  int
		left, right bool
	}
	var out strings.Builder
	pending, count, joined, as, reaches := false, int64(0), false, "", false // reaches: a union runs up to the next
	flush := func() {
		if pending {
			if joined {
				out.WriteString(Redaction(int(count)))
			} else {
				out.WriteString(as)
			}
		}
		pending, joined = false, false
	}
	for k, it := range items {
		if it.n >= 0 {
			if reaches {
				count, joined, reaches = sat(count, it.n), true, false
			} else {
				flush()
				pending, count, as = true, it.n, it.as
			}
			continue
		}
		var us []union
		for n := range needles {
			for i := range len(it.text) {
				if n != "" && strings.HasPrefix(it.text[i:], n) {
					us = append(us, union{start: i, end: i + len(n)})
				}
			}
		}
		if l, ok := lefts[k]; ok {
			us = append(us, union{start: 0, end: l, left: true})
		}
		if r, ok := rights[k]; ok {
			us = append(us, union{start: r, end: len(it.text), right: true})
		}
		slices.SortFunc(us, func(a, b union) int { return a.start - b.start })
		var merged []union
		for _, u := range us {
			if n := len(merged); n > 0 && u.start < merged[n-1].end {
				last := &merged[n-1]
				last.end, last.left, last.right = max(last.end, u.end), last.left || u.left, last.right || u.right
				continue
			}
			merged = append(merged, u)
		}
		at := 0
		for i, u := range merged {
			if i != 0 || !u.left {
				flush()
			}
			out.WriteString(it.text[at:u.start])
			switch {
			case u.left:
				count, joined = sat(count, int64(u.end-u.start)), true
			case u.right:
				pending, count, joined = true, int64(u.end-u.start), true
			default:
				out.WriteString(Redaction(u.end - u.start))
			}
			if u.right {
				reaches = true
			} else {
				flush()
			}
			at = u.end
		}
		if len(merged) == 0 {
			flush()
		}
		out.WriteString(it.text[at:])
	}
	flush()
	return out.String()
}

// chunked reads b out step bytes at a time.
type chunked struct {
	b    []byte
	step int
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), c.step)], c.b)
	c.b = c.b[n:]
	return n, nil
}
