// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Scrub replaces every occurrence of the secrets it holds with a redaction of the occurrence's length, in each form a
// response may carry one: as it is; JSON-escaped, with HTML's characters, the characters past ASCII, or every
// character escaped as \u in either case of hex, and with each slash escaped; as HTML entities, named, decimal and
// hex; percent-encoded as a query, as a path and as encodeURIComponent writes it, in either case of hex; in hex,
// either case; and in base64, standard and for URLs, padded and not, and from each of the three offsets a secret
// may start at within a longer encoding. Where occurrences overlap, their union is one redaction. Its zero value
// holds none.
//
// The forms are those a whole secret takes under one encoding: a secret escaped in a mix of ways is not one of
// them. An offset's base64 is matched only where its stable part, the characters no neighbouring byte changes, is
// at least minCore long, so a short secret mangles no body.
type Scrub struct {
	needles  [][]byte
	longest  int
	wild     []int // the needles Recall held: Again matches them through a redaction too
	wildest  int   // the longest of them
	key      Key
	recalled map[int][][16]byte // the MACs of the digests Recall was given, by length
}

// minCore is the shortest stable part of a secret's base64 within a longer encoding that is matched.
const minCore = 8

// maxSpan bounds a union of occurrences the Reader holds before it writes what it has as one redaction and goes on:
// the union's bytes are all redacted still, in adjacent redactions.
const maxSpan = 64 << 10

// Add makes s replace secret, in every form, from now on. An empty secret is none.
func (s *Scrub) Add(secret string) {
	if secret == "" {
		return
	}
	for _, f := range forms(secret) {
		s.hold(f)
	}
}

// hold makes s replace f as it is.
func (s *Scrub) hold(f string) {
	if f != "" && !slices.ContainsFunc(s.needles, func(n []byte) bool { return string(n) == f }) {
		s.needles = append(s.needles, []byte(f))
		s.longest = max(s.longest, len(f))
	}
}

func forms(secret string) []string {
	out := []string{secret}
	for _, j := range []jsonEscape{{}, {html: true}, {slash: true}, {html: true, upper: true}, {ascii: true},
		{ascii: true, upper: true}, {html: true, ascii: true}, {html: true, ascii: true, upper: true}, {all: true},
		{all: true, upper: true}} {
		out = append(out, j.of(secret))
	}
	out = append(out, entities(secret)...)
	for _, p := range []string{url.QueryEscape(secret), url.PathEscape(secret), uriComponent(secret)} {
		out = append(out, p, lowerHex(p))
	}
	out = append(out, hex.EncodeToString([]byte(secret)), strings.ToUpper(hex.EncodeToString([]byte(secret))))
	for _, e := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding,
		base64.RawURLEncoding} {
		out = append(out, e.EncodeToString([]byte(secret)))
	}
	for _, e := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for offset := range 3 {
			if core := cores(e, secret, offset); len(core) >= minCore {
				out = append(out, core)
			}
		}
	}
	return out
}

// cores is the part of the base64 of secret, started offset bytes into a group of three, that no neighbouring byte
// changes.
func cores(e *base64.Encoding, secret string, offset int) string {
	enc := e.EncodeToString(append(make([]byte, offset), secret...))
	from, to := (8*offset+5)/6, 8*(offset+len(secret))/6
	if to <= from {
		return ""
	}
	return enc[from:to]
}

// jsonEscape is one way a JSON writer escapes a string: the quote, the backslash and the control characters always,
// and as asked HTML's characters, a slash, the characters past ASCII or every character, in hex of either case.
type jsonEscape struct{ html, slash, ascii, all, upper bool }

func (j jsonEscape) of(s string) string {
	var b strings.Builder
	u := func(r rune) {
		h := strconv.FormatInt(int64(r), 16)
		if j.upper {
			h = strings.ToUpper(h)
		}
		b.WriteString(`\u` + strings.Repeat("0", 4-len(h)) + h)
	}
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteString(`\ufffd`) // as encoding/json writes a byte that is not UTF-8
		case j.all || r < 0x20 && !strings.ContainsRune("\b\f\n\r\t", r) || j.html && strings.ContainsRune("<>&", r) ||
			r == 0x2028 || r == 0x2029 || j.ascii && r > 0x7f:
			if r > 0xffff {
				u(0xd800 + (r-0x10000)>>10)
				u(0xdc00 + (r-0x10000)&0x3ff)
				continue
			}
			u(r)
		case r == '"' || r == '\\':
			b.WriteString(`\` + string(r))
		case r < 0x20:
			b.WriteString(map[rune]string{'\b': `\b`, '\f': `\f`, '\n': `\n`, '\r': `\r`, '\t': `\t`}[r])
		case r == '/' && j.slash:
			b.WriteString(`\/`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// entities are s with HTML's five characters as named entities, as decimal ones and as hex ones.
func entities(s string) []string {
	named := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	decimal := strings.NewReplacer("&", "&#38;", "<", "&#60;", ">", "&#62;", `"`, "&#34;", "'", "&#39;")
	hexed := strings.NewReplacer("&", "&#x26;", "<", "&#x3c;", ">", "&#x3e;", `"`, "&#x22;", "'", "&#x27;")
	return []string{named.Replace(s), decimal.Replace(s), hexed.Replace(s)}
}

// uriComponent is s as JavaScript's encodeURIComponent writes it.
func uriComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return b.String()
}

// lowerHex is p with the hex digits of each percent escape in lower case.
func lowerHex(p string) string {
	b := []byte(p)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			b[i+1], b[i+2] = lower(b[i+1]), lower(b[i+2])
			i += 2
		}
	}
	return string(b)
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'F' {
		return c + 'a' - 'A'
	}
	return c
}

// String is v with every secret s holds replaced, as Reader and, when a form was recalled in v, Again replace it.
func (s *Scrub) String(v string) string {
	if len(s.needles) == 0 && len(s.recalled) == 0 {
		return v
	}
	st := &stream{}
	out, _, _ := s.cut(nil, []byte(v), 0, true, st)
	if len(st.from) > 0 {
		out, _ = io.ReadAll(s.Again(bytes.NewReader(out)))
	}
	return string(out)
}

// Recalled says whether a Reader met a form whole in its body that it replaced only from there on: the body
// then wants a pass of Again, for what came before.
func Recalled(r io.Reader) bool {
	x, ok := r.(*scrubbed)
	return ok && len(x.st.from) > 0
}

// cut appends to dst b with its secrets replaced, as far as b decides: to its end when final, and otherwise up to
// where an occurrence starting later could run past it, or a union still open could grow. The first covered bytes
// of b are a union's that an earlier cut redacted already. It returns dst, how much of b it took, and how much of
// what it left it redacted already.
func (s *Scrub) cut(dst, b []byte, covered int, final bool, st *stream) ([]byte, int, int) {
	dst, took, covered, _ := s.cutFold(dst, b, covered, final, st, false, -1)
	return dst, took, covered
}

// folds is what cutFold leaves to a redaction beside b: lead, the bytes of the union of its first covered bytes
// that it did not write, once that union ends; tail, those of a union that holds the fragment at fold, or -1; and
// whether one union is both.
type folds struct {
	lead   int
	ended  bool
	tail   int
	bridge bool
}

// cutFold is cut, b being text between redactions Again keeps: when folded, the union of its first covered bytes is
// a fragment's, and from fold to its end is another's (a final b's), each written by the redaction it touches.
func (s *Scrub) cutFold(dst, b []byte, covered int, final bool, st *stream, folded bool, fold int) ([]byte, int, int,
	folds) {
	res := folds{tail: -1}
	s.recall(b, st)
	limit := len(b) // occurrences starting before it are whole in b
	if !final && s.longest > 0 {
		limit = max(0, len(b)-s.longest+1)
	}
	next := make([]int, len(s.needles)) // each needle's first place at or after pos; -1 when it has none
	for k := range next {
		next[k] = -2
	}
	taken, pos := covered, 0
	open, start, end := covered > 0, 0, covered // the union being read
	lf, rf := folded && covered > 0, false      // the union holds the fragment at its start, at fold
	// shut writes the text before the union and the union's bytes not yet redacted, or leaves those to a fold.
	shut := func() {
		if start > taken {
			dst = append(dst, b[taken:start]...)
		}
		from := max(start, taken)
		switch {
		case lf:
			res.lead, res.ended, res.bridge = res.lead+end-from, true, rf
		case rf:
			res.tail = end - from
		case end > from:
			dst = append(dst, Redaction(end-from)...)
		}
		taken, open, lf, rf = max(taken, end), false, false, false
	}
	for {
		at, n := -1, 0
		for k, needle := range s.needles {
			if next[k] != -1 && next[k] < pos {
				from := pos
				if f, ok := st.from[k]; ok {
					from = int(max(int64(pos), min(f-st.base, int64(len(b)))))
				}
				next[k] = bytes.Index(b[from:], needle)
				if next[k] >= 0 {
					step(next[k] + len(needle)) // the bytes the search read: up to the match, and the match
					next[k] += from
				} else {
					step(len(b) - from)
				}
			}
			if p := next[k]; p >= 0 && (at < 0 || p < at || p == at && len(needle) > n) {
				at, n = p, len(needle)
			}
		}
		isFold := fold >= 0 && (at < 0 || fold <= at)
		if isFold {
			at, n, fold = fold, len(b)-fold, -1
		}
		if at < 0 || at >= limit {
			break
		}
		if open && at < end {
			end = max(end, at+n)
		} else {
			if open {
				shut()
			}
			open, start, end = true, at, at+n
		}
		rf = rf || isFold
		pos = at + 1
	}
	if open {
		switch {
		case final || end <= limit:
			shut()
		case end-start > maxSpan:
			// Long enough to hold: it is redacted as far as it runs, and what may yet join it is read on from limit.
			shut()
			return dst, limit, end - limit, res
		default:
			if start > taken {
				dst = append(dst, b[taken:start]...)
			}
			return dst, start, max(0, taken-start), res
		}
	}
	upto := max(taken, limit)
	return append(dst, b[taken:upto]...), upto, 0, res
}

// Reader is r with every secret s holds replaced. It reads until it holds at least twice the longest form before it
// matches, so each byte is matched against the forms a bounded number of times, and holds no more of r than that,
// one read, and a union of occurrences up to its bound. An error from r other than io.EOF is an unclean end: what
// came before it is replaced as at an end, a last few bytes that may be the start of a form are redacted too, and
// then Reader returns the error.
func (s *Scrub) Reader(r io.Reader) io.Reader { return &scrubbed{s: s, r: r} }

type scrubbed struct {
	s       *Scrub
	r       io.Reader
	in, out []byte
	off     int
	covered int // the bytes in that a union already redacted
	err     error
	st      stream
}

// stream is where a scrub is in one body: so a form recalled within it is replaced from where it was met on, the
// same however the body is read, and wherever it is met in a later body.
type stream struct {
	again   bool          // a body read again, in which nothing is recalled
	base    int64         // the body's offset of the bytes cut is given
	slashes int           // the backslashes running up to base, which escape a quote there when odd
	from    map[int]int64 // a needle recalled in this body, by index, to the offset it was met at
}

// passed moves st past the first took bytes of b.
func (st *stream) passed(b []byte, took int) {
	run := took - len(bytes.TrimRight(b[:took], `\`))
	if run == took {
		st.slashes += run
	} else {
		st.slashes = run
	}
	st.base += int64(took)
}

const scrubChunk = 32 << 10

// cutTail is out with its longest tail that is the start of a form redacted: a body that ended uncleanly may have
// ended within a secret. A whole form there is redacted already.
func (s *Scrub) cutTail(out []byte) []byte {
	for i := max(0, len(out)-s.longest+1); i < len(out); i++ {
		for _, n := range s.needles {
			step(min(len(n), len(out)-i))
			if bytes.HasPrefix(n, out[i:]) {
				return append(out[:i], Redaction(len(out)-i)...)
			}
		}
	}
	return out
}

func (x *scrubbed) Read(p []byte) (int, error) {
	for x.off == len(x.out) {
		if x.err != nil {
			return 0, x.err
		}
		want := max(2*max(x.s.longest, len(x.in)), 1)
		for len(x.in) < want && x.err == nil {
			x.in = slices.Grow(x.in, scrubChunk)
			n, err := x.r.Read(x.in[len(x.in) : len(x.in)+scrubChunk])
			x.in, x.err = x.in[:len(x.in)+n], err
		}
		var took int
		x.out, took, x.covered = x.s.cut(x.out[:0], x.in, x.covered, x.err != nil, &x.st)
		x.st.passed(x.in, took)
		if x.err != nil && x.err != io.EOF {
			x.out = x.s.cutTail(x.out)
		}
		x.in, x.off = x.in[:copy(x.in, x.in[took:])], 0
	}
	n := copy(p, x.out[x.off:])
	x.off += n
	return n, nil
}
