// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"net/url"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rules"
)

// pattern is a text the sweep replaces: repl takes the text as it was found.
type pattern struct {
	repl  func(found string) string
	ip    int    // 4 or 6 for an address, which a further group of digits continues
	class string // the class of the original, which a finding of it that is kept names
	// whole says the text is an ordinary word a rule classed a secret: replaced inside a longer string, but kept
	// where a string holds it alone, as an enum value or an Id does, and as a whole segment of a URL's path, which
	// must still resolve.
	whole bool
	by    []rules.Origin // the rules that classed a secret
}

// sweeper replaces collected originals in a string, case aside, only where no letter or digit touches the match,
// longest first at each position; replaced text is never matched again. Nothing inside a JSON pointer's segment
// equal to any member name is replaced, so every pointer still finds its member, whose name is never rewritten.
type sweeper struct {
	texts []string
	pats  []pattern
	m     *matcher
	names names
	// words are the pseudonyms of the word originals, which no pass replaces; a URL's host is replaced by one.
	words map[identity.Original]string
	// first is the pattern each text registered first takes, by its lower case, which is the one the sweep uses.
	first map[string]int
	// shaped are the lower-case texts registered under a class other than a name's or an account's.
	shaped map[string]bool
	// bare are the patterns a registry or schema's prose keeps: a name or account alone, a word of no dot or digit.
	bare map[int]bool
	// secrets are the first secret pattern of each lower-case text collected as a secret, by which a glued text is
	// judged whatever class collected it first.
	secrets map[string]int
}

// names are the capture's member names, lower case.
type names struct {
	all map[string]bool
	// word says whether an original is an ordinary word, which is replaced where it was classed alone.
	word func(identity.Original) bool
	// vendor says whether a lower-case name is a certificate's alone that equals an OEM namespace or a Model, which
	// is left as a Model holds it and replaced elsewhere.
	vendor func(string) bool
}

// add registers text; of texts equal case aside, the first registered is the one replaced.
func (s *sweeper) add(text string, p pattern) {
	if text != "" {
		if s.first == nil {
			s.first, s.shaped = map[string]int{}, map[string]bool{}
		}
		if _, ok := s.first[strings.ToLower(text)]; !ok {
			s.first[strings.ToLower(text)] = len(s.pats)
		}
		if c, err := identity.Parse(p.class); err != nil || !c.Named() {
			s.shaped[strings.ToLower(text)] = true
		}
		if _, ok := s.secrets[strings.ToLower(text)]; !ok && p.class == string(identity.Secret) {
			if s.secrets == nil {
				s.secrets = map[string]int{}
			}
			s.secrets[strings.ToLower(text)] = len(s.pats)
		}
		s.texts = append(s.texts, text)
		s.pats = append(s.pats, p)
	}
}

func (s *sweeper) build() {
	s.m = newMatcher(s.texts, true)
	s.bare = map[int]bool{}
	for low, k := range s.first {
		if !s.shaped[low] && !strings.ContainsAny(low, ".0123456789") {
			s.bare[k] = true
		}
	}
	s.texts, s.shaped = nil, nil
}

func alnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func continues(c byte, ip int) bool { return ip == 6 && c == ':' || ip != 0 && c == '.' }

// ipFree says whether an address at [i, j) of t is not part of a longer one.
func ipFree(t string, i, j, ip int) bool {
	if ip == 0 {
		return true
	}
	return (i < 2 || !continues(t[i-1], ip) || !alnum(t[i-2])) && (j+1 >= len(t) || !continues(t[j], ip) || !alnum(t[j+1]))
}

// hit is one match: its span and pattern.
type hit struct{ at, end, pat int }

// run is matches that overlap, each starting inside the one before and ending past it, replaced as a whole;
// kept says it stays as it is.
type run struct {
	at, end int
	hits    []hit
	kept    bool
}

// runs are the matches the sweep takes in t, in order: at each offset from the start the longest, joined into
// one run with any that overlaps it; a match inside another is taken with it. keep says whether a match stays as
// it is, and a run with one kept is kept whole.
func (s *sweeper) runs(t string, keep func(i, j, pat int) bool) []run {
	return s.runsIn(t, keep, false)
}

// runsIn is runs; in prose, a bare pattern is no match.
func (s *sweeper) runsIn(t string, keep func(i, j, pat int) bool, prose bool) []run {
	var all []hit
	s.m.each(t, true, func(at, n, pat int) bool {
		if !ipFree(t, at, at+n, s.pats[pat].ip) || prose && s.bare[pat] {
			return true
		}
		all = append(all, hit{at: at, end: at + n, pat: pat})
		return false
	})
	var out []run
	for _, h := range slices.Backward(all) {
		k := len(out) - 1
		switch {
		case k >= 0 && h.end <= out[k].end:
			continue
		case k >= 0 && h.at < out[k].end:
			out[k].end = h.end
			out[k].hits = append(out[k].hits, h)
		default:
			out = append(out, run{at: h.at, end: h.end, hits: []hit{h}})
			k++
		}
		out[k].kept = out[k].kept || keep != nil && keep(h.at, h.end, h.pat)
	}
	return out
}

// hits are the matches of runs, in order.
func hitsOf(rs []run) []hit {
	var out []hit
	for _, r := range rs {
		out = append(out, r.hits...)
	}
	return out
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// unescaped is t with each %XX decoded, and each + after a ? as a space, with for each of its bytes the offset
// in t of the text it came from, and one more for the end; off is nil when nothing was decoded.
func unescaped(t string) (dec string, off []int32) { return unescapedIn(t, false) }

// unescapedIn is unescaped for t from a query, if query, where each + is a space.
func unescapedIn(t string, query bool) (dec string, off []int32) {
	q := strings.IndexByte(t, '?')
	if query {
		q = -1
	}
	escaped := func(i int) int {
		switch {
		case t[i] == '%' && i+2 < len(t) && isHexDigit(t[i+1]) && isHexDigit(t[i+2]):
			return 3
		case t[i] == '+' && (query || q >= 0 && i > q):
			return 1
		}
		return 0
	}
	i := 0
	for i < len(t) && escaped(i) == 0 {
		i++
	}
	if i == len(t) {
		return t, nil
	}
	b := []byte(t[:i])
	off = make([]int32, 0, len(t)+1)
	for k := range i {
		off = append(off, i32(k))
	}
	for i < len(t) {
		off = append(off, i32(i))
		switch escaped(i) {
		case 3:
			b = append(b, unhex(t[i+1])<<4|unhex(t[i+2]))
			i += 3
		case 1:
			b = append(b, ' ')
			i++
		default:
			b = append(b, t[i])
			i++
		}
	}
	return string(b), append(off, i32(len(t)))
}

// pathSpan is where the path of a URL or a pointer lies in t: from its first slash to its query.
func pathSpan(t string) (start, end int, ok bool) {
	switch {
	case strings.HasPrefix(t, "/"):
	case strings.Contains(t, "://"):
		i := strings.Index(t, "://") + 3
		j := strings.IndexByte(t[i:], '/')
		if j < 0 {
			return 0, 0, false
		}
		start = i + j
	default:
		return 0, 0, false
	}
	end = len(t)
	if q := strings.IndexByte(t[start:], '?'); q >= 0 {
		end = start + q
	}
	return start, end, true
}

// segments are where the path segments of a string lie, found once: the path's span, the separators in it,
// and the fragment's start, from which its segments are a JSON pointer's.
type segments struct {
	ok          bool
	start, end  int
	frag        int // the offset after the #, or -1
	seps        []int
	pointerOnly bool
}

func segmentsOf(t string, pointer bool) *segments {
	g := &segments{frag: -1, pointerOnly: pointer}
	if pointer {
		g.start, g.end, g.ok = 0, len(t), strings.HasPrefix(t, "/")
	} else {
		g.start, g.end, g.ok = pathSpan(t)
	}
	if !g.ok {
		return g
	}
	for k := g.start; k < g.end; k++ {
		switch {
		case t[k] == '/':
			g.seps = append(g.seps, k)
		case t[k] == '#' && !pointer && g.frag < 0:
			g.frag = k + 1
			g.seps = append(g.seps, k)
		}
	}
	return g
}

// protected says whether [i, j) of t lies inside a path segment that names a member: in a JSON pointer, or a
// URL's fragment.
func (s *sweeper) protected(t string, g *segments, i, j int) bool {
	if !g.ok || i <= g.start || j > g.end {
		return false
	}
	k, _ := slices.BinarySearch(g.seps, i)
	if k == 0 || k < len(g.seps) && g.seps[k] < j {
		return false
	}
	a, b := g.seps[k-1], g.end
	if k < len(g.seps) {
		b = g.seps[k]
	}
	seg := strings.ToLower(t[a+1 : b])
	if g.pointerOnly || g.frag >= 0 && a+1 >= g.frag {
		return s.names.all[seg] || s.names.all[redfish.Unescape(seg)]
	}
	return false
}

// stays says whether the match of pattern pat at [i, j) of t is a word kept where it stands: t whole, or a whole
// segment of the path of a URL or a pointer.
func (s *sweeper) stays(t string, i, j, pat int) bool {
	return s.pats[pat].whole && (i == 0 && j == len(t) || pathSegment(t, i, j))
}

// urlBytes are the bytes that may stand in a URL.
const urlBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~:/?#[]@!$&'()*+,;=%"

// pathSegment says whether [i, j) of t is a whole segment of the path of a URL or a pointer that stands in t as one
// run of bytes a URL may hold, before any query: free text after a URL or a file's path is none.
func pathSegment(t string, i, j int) bool {
	if i == 0 || t[i-1] != '/' || j < len(t) && !strings.ContainsRune("/?# \t\n\r", rune(t[j])) {
		return false
	}
	head := t[strings.LastIndexFunc(t[:i], func(c rune) bool { return !strings.ContainsRune(urlBytes, c) })+1 : i]
	if strings.Contains(head, "?") {
		return false
	}
	if strings.HasPrefix(head, "/") {
		return true
	}
	_, rest, ok := strings.Cut(head, "://")
	return ok && strings.Contains(rest, "/")
}

// view is a reading of a string: the text the sweep reads, and for each of its bytes, and one more for the end,
// the offset in the string it came from; nil when they are one.
type view struct {
	text string
	off  []int32
}

func (v view) at(i int) int {
	if v.off == nil {
		return i
	}
	return int(v.off[i])
}

// unescapedView is t with its escapes decoded, twice over for an escape escaped again.
func unescapedView(t string) view {
	once, off1 := unescaped(t)
	if off1 == nil {
		return view{t, nil}
	}
	twice, off2 := unescaped(once)
	if off2 == nil {
		return view{once, off1}
	}
	off := make([]int32, len(off2))
	for k, o := range off2 {
		off[k] = off1[o]
	}
	return view{twice, off}
}

// escapedAs is r escaped as the text it replaces, written was, was escaped: once or twice, by path or query.
func escapedAs(r, written, found string, query bool) string {
	esc := url.PathEscape
	if query {
		esc = url.QueryEscape
	}
	if written == found {
		return r
	}
	if once, _ := unescapedIn(written, query); once == found {
		return esc(r)
	}
	return esc(esc(r))
}

// maxPasses bounds the sweep's passes over one string.
const maxPasses = 3

// leftover is an original a string still holds: its text, its class, and its offset in the string as written.
type leftover struct {
	text, class string
	at          int
	by          []rules.Origin
}

// swept is a string once swept: the text, the spans of the pseudonyms in it, the originals still in it after
// the last pass, and whether a URL in it held a word, which is listed for review.
type swept struct {
	text     string
	pseudo   [][2]int
	left     []string
	places   []leftover
	word     bool
	redacted int   // the credentials, query values and private keys redacted in place
	fired    []int // the patterns the passes replaced
}

// redaction is how a redacted value is written: its length in bytes.
func redaction(n int) string { return credential.Redaction(n) }

// inURLs is t with the credentials and query values of each URL in it redacted, and a host that is a word replaced
// by its pseudonym; word says one was a word, and n counts the values redacted. A value already redacted is never
// read again, as < ends a URL.
func (s *sweeper) inURLs(t string) (out string, pseudo [][2]int, word bool, n int) {
	var b strings.Builder
	last := 0
	_ = urlParts(t, func(p urlPart) error {
		text, repl := t[p.at:p.end], ""
		if p.kind == partHost {
			o, ok := hostOriginal(text)
			if r, isWord := s.words[o]; ok && isWord {
				repl, word = r, true
			}
		} else {
			d := partValue(text, p.kind)
			repl = redaction(len(d))
			n++
			word = word || s.names.word != nil && s.names.word(identity.Original{Class: identity.Account, Value: d})
		}
		if repl != "" {
			b.WriteString(t[last:p.at])
			pseudo = append(pseudo, [2]int{b.Len(), b.Len() + len(repl)})
			b.WriteString(repl)
			last = p.end
		}
		return nil
	})
	if last == 0 {
		return t, nil, word, 0
	}
	b.WriteString(t[last:])
	return b.String(), pseudo, word, n
}

// overlaps says whether [i, j) meets a span of spans, which are sorted and apart.
func overlaps(spans [][2]int, i, j int) bool {
	k, _ := slices.BinarySearchFunc(spans, i, func(sp [2]int, at int) int { return sp[1] - at - 1 })
	return k < len(spans) && spans[k][0] < j
}

// straddles says whether [i, j) of in meets a pseudonym of pseudo that it does not hold whole as a redaction, which
// an original read as the sweep reads it, its query values redacted, holds.
func straddles(in string, pseudo [][2]int, i, j int) bool {
	k, _ := slices.BinarySearchFunc(pseudo, i, func(sp [2]int, at int) int { return sp[1] - at - 1 })
	for ; k < len(pseudo) && pseudo[k][0] < j; k++ {
		if sp := pseudo[k]; sp[0] < i || sp[1] > j || credential.MarkedAt(in[sp[0]:]) == 0 {
			return true
		}
	}
	return false
}

// pass replaces each run of v, a view of in, that no pseudonym in pseudo touches.
func (s *sweeper) pass(in string, v view, pseudo [][2]int, pointer, prose bool, fired *[]int) (string, [][2]int, bool) {
	g := segmentsOf(v.text, pointer)
	rs := s.runsIn(v.text, func(i, j, pat int) bool {
		return s.protected(v.text, g, i, j) || s.stays(v.text, i, j, pat)
	}, prose)
	if len(rs) == 0 {
		return in, pseudo, false
	}
	q := strings.IndexByte(in, '?')
	var b strings.Builder
	var spans [][2]int
	last, k, changed := 0, 0, false
	carry := func(upto int) {
		for ; k < len(pseudo) && pseudo[k][1] <= upto; k++ {
			d := b.Len() - last
			spans = append(spans, [2]int{pseudo[k][0] + d, pseudo[k][1] + d})
		}
		b.WriteString(in[last:upto])
	}
	for _, r := range rs {
		oi, oj := v.at(r.at), v.at(r.end)
		if r.kept || straddles(in, pseudo, oi, oj) {
			continue
		}
		var repl strings.Builder
		for _, h := range r.hits {
			repl.WriteString(s.pats[h.pat].repl(v.text[h.at:h.end]))
			*fired = append(*fired, h.pat)
		}
		text := escapedAs(repl.String(), in[oi:oj], v.text[r.at:r.end], q >= 0 && oi > q)
		carry(oi)
		spans = append(spans, [2]int{b.Len(), b.Len() + len(text)})
		b.WriteString(text)
		last, changed = oj, true
	}
	if !changed {
		return in, pseudo, false
	}
	carry(len(in))
	return b.String(), spans, true
}

// sweep is in swept: with urls, first each URL's credentials and query values redacted in place; then each run of
// originals replaced by the pseudonyms of its originals in order, reading in unescaped and as written, pass over
// pass until nothing changes or the passes run out, a pseudonym never swept again; then each private key redacted.
// pointer says in is a JSON pointer, which holds no URL.
func (s *sweeper) sweep(in string, pointer bool) swept { return s.sweepURLs(in, pointer, !pointer) }

// sweepURLs is sweep, reading URLs only if urls.
func (s *sweeper) sweepURLs(in string, pointer, urls bool) swept {
	return s.sweepIn(in, pointer, urls, false)
}

// sweepProse is sweep for a registry or schema's prose, public text in which a bare name or account is a word of
// the language: each is kept, and the string listed for review.
func (s *sweeper) sweepProse(in string) swept { return s.sweepIn(in, false, true, true) }

func (s *sweeper) sweepIn(in string, pointer, urls, prose bool) swept {
	out := swept{text: in}
	if urls {
		out.text, out.pseudo, out.word, out.redacted = s.inURLs(in)
	}
	for range maxPasses {
		changed := false
		for _, raw := range []bool{false, true} {
			v := view{out.text, nil}
			if !raw {
				v = unescapedView(out.text)
			}
			var c bool
			out.text, out.pseudo, c = s.pass(out.text, v, out.pseudo, pointer, prose, &out.fired)
			changed = changed || c
		}
		if !changed {
			break
		}
	}
	out.places = s.foundIn(out.text, out.pseudo, prose, false)
	out.word = out.word || s.keepsWord(out.text)
	if prose && len(s.foundIn(out.text, out.pseudo, false, false)) > len(out.places) {
		out.word = true
	}
	// Last, so a key that is a collected secret is redacted as its whole value.
	var keys [][2]int
	out.text, keys = redactKeys(out.text)
	out.redacted += len(keys)
	out.places = afterKeys(out.places, keys)
	for _, l := range out.places {
		out.left = append(out.left, l.text)
	}
	return out
}

// keepsWord says whether t, as written or unescaped, keeps a word where it stands, which is listed for review.
func (s *sweeper) keepsWord(t string) bool {
	for _, v := range []view{unescapedView(t), {t, nil}} {
		for _, h := range hitsOf(s.runsIn(v.text, nil, false)) {
			if s.stays(v.text, h.at, h.end, h.pat) {
				return true
			}
		}
	}
	return false
}

func (s *sweeper) str(in string) string { return s.sweep(in, false).text }

// replaced says whether a sweep replaced text, by the pattern the text takes; a text no pattern takes is none
// the sweep replaces.
func (s *sweeper) replaced(r swept, text string) bool {
	k, ok := s.first[strings.ToLower(text)]
	return !ok || slices.Contains(r.fired, k)
}

// kept is what a text the output keeps as it is holds: each original but a word, and each URL credential and query
// value.
func (s *sweeper) kept(t string) []leftover {
	out := s.foundIn(t, nil, false, true)
	_ = urlParts(t, func(p urlPart) error {
		if p.kind != partHost {
			out = append(out, leftover{t[p.at:p.end], string(identity.Secret), p.at, nil})
		}
		return nil
	})
	return out
}

// found is each original in t, as written there and unescaped, outside the pseudonyms spans marks, member names
// and path segments included, and those a letter or digit touches, which the sweep leaves in place.
func (s *sweeper) found(t string, pseudo [][2]int) []leftover {
	return s.foundIn(t, pseudo, false, false)
}

// foundIn is found, in prose if prose; a word is none where it stays, and none at all in a text kept as it is, if
// asIs, as a member name is.
func (s *sweeper) foundIn(t string, pseudo [][2]int, prose, asIs bool) []leftover {
	var out []leftover
	for _, v := range []view{unescapedView(t), {t, nil}} {
		for _, h := range append(hitsOf(s.runsIn(v.text, nil, prose)), s.glued(v.text)...) {
			if s.pats[h.pat].whole && (asIs || s.stays(v.text, h.at, h.end, h.pat)) {
				continue
			}
			if i, j := v.at(h.at), v.at(h.end); !overlaps(pseudo, i, j) {
				out = append(out, leftover{v.text[h.at:h.end], s.pats[h.pat].class, i, s.pats[h.pat].by})
			}
		}
		if v.off == nil {
			break
		}
	}
	return out
}

// glued are the matches in t that are reported, each a text collected as a secret by its secret pattern: at each
// offset the longest, none inside another, so that a longer match that is not reported hides none.
func (s *sweeper) glued(t string) []hit {
	var all []hit
	s.m.each(t, false, func(at, n, pat int) bool {
		if k, ok := s.secrets[strings.ToLower(t[at:at+n])]; ok {
			pat = k
		}
		h := hit{at: at, end: at + n, pat: pat}
		if !ipFree(t, at, h.end, s.pats[pat].ip) || !s.reported(t, h) {
			return true
		}
		all = append(all, h)
		return false
	})
	var out []hit
	reach := 0
	for _, h := range slices.Backward(all) {
		if h.end > reach {
			out, reach = append(out, h), h.end
		}
	}
	return out
}

// gluedIn is what glued finds in t, a number as written, each a place of its own.
func (s *sweeper) gluedIn(t string) []leftover {
	var out []leftover
	for _, h := range s.glued(t) {
		out = append(out, leftover{t[h.at:h.end], s.pats[h.pat].class, h.at, s.pats[h.pat].by})
	}
	return out
}

// reported says whether a glued match h of t is reported: a secret unless it is a word, which stands inside other
// words by chance, or short and of letters alone or digits alone, as common as one; of every other class only one
// distinct, and no address a further hex digit continues.
func (s *sweeper) reported(t string, h hit) bool {
	p := s.pats[h.pat]
	if p.class == string(identity.Secret) {
		return !p.whole && (h.end-h.at >= minGluedSecret || !oneKind(t[h.at:h.end]))
	}
	return distinct(t[h.at:h.end], p.class) && (p.ip == 0 || !hexBeside(t, h.at, h.end))
}

// minGluedSecret is the shortest glued secret of letters alone or digits alone that is reported.
const minGluedSecret = 6

// oneKind says whether text is all letters or all digits.
func oneKind(text string) bool {
	letters, digits := 0, 0
	for _, c := range []byte(text) {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters++
		}
	}
	return letters == len(text) || digits == len(text)
}

// distinct says whether an original is unlikely to stand inside other text by chance: one an echoed credential
// could be, or an identifier of twelve hex digits or more. A short name part, a domain or a word is none.
func distinct(text, class string) bool {
	hex := 0
	for _, c := range []byte(text) {
		if isHexDigit(c) {
			hex++
		}
	}
	c := identity.Class(class)
	return echoed(text, noVocabulary) || (sweeps[c] == sweepHex || c == identity.Cert) && hex >= 12
}

// hexBeside says whether a hex digit stands right before or after [i, j) of t, which makes an address there part
// of another.
func hexBeside(t string, i, j int) bool {
	return i > 0 && isHexDigit(t[i-1]) || j < len(t) && isHexDigit(t[j])
}

// noVocabulary is the vocabulary distinct reads by: an original equal to a word of it was never collected.
var noVocabulary = &rules.Vocabulary{}

// masks are the spans of t that a report showing t hides: each original where the sweep would take it, and each
// one glued that it reports.
func (s *sweeper) masks(t string, _ bool) [][2]int {
	out := s.spans(t, true)
	for _, h := range s.glued(t) {
		out = append(out, [2]int{h.at, h.end})
	}
	return out
}

// spans are where each collected original stands in t, case aside; bounded, only where the sweep would take it.
func (s *sweeper) spans(t string, bounded bool) [][2]int {
	var out [][2]int
	s.m.each(t, bounded, func(at, n, _ int) bool {
		out = append(out, [2]int{at, at + n})
		return true
	})
	return out
}

const (
	keyBegin = "-----BEGIN "
	keyEnd   = "-----END "
	keyLabel = "PRIVATE KEY-----"
)

// afterKeys are places at their offsets once the keys, each a span of the text they were found in, are redacted;
// one inside a key is gone with it.
func afterKeys(places []leftover, keys [][2]int) []leftover {
	var out []leftover
	for _, l := range places {
		shift, inside := 0, false
		for _, k := range keys {
			if l.at+len(l.text) > k[0] && l.at < k[1] {
				inside = true
			} else if k[1] <= l.at {
				shift += len(redaction(k[1]-k[0])) - (k[1] - k[0])
			}
		}
		if !inside {
			l.at += shift
			out = append(out, l)
		}
	}
	return out
}

// redactKeys is s with each PEM block of a private key, found wherever its BEGIN line starts, or the rest of s
// from one never ended, redacted; keys are their spans in s.
func redactKeys(s string) (out string, keys [][2]int) {
	if !strings.Contains(s, keyLabel) {
		return s, nil
	}
	var b strings.Builder
	last := 0
	for at := 0; ; {
		i := strings.Index(s[at:], keyBegin)
		if i < 0 {
			break
		}
		i += at
		eol := strings.Index(s[i+len(keyBegin):], "-----")
		if eol < 0 {
			break
		}
		label := s[i+len(keyBegin) : i+len(keyBegin)+eol+5]
		if !strings.HasSuffix(label, keyLabel) || strings.ContainsAny(label, "\n") {
			// A key's BEGIN may stand anywhere after a BEGIN that is no key's, even inside its line.
			at = i + 1
			continue
		}
		at = i + len(keyBegin) + eol + 5
		end := len(s)
		if k := strings.Index(s[at:], keyEnd+label); k >= 0 {
			end = at + k + len(keyEnd) + len(label)
		}
		b.WriteString(s[last:i])
		b.WriteString(redaction(end - i))
		last, at = end, end
		keys = append(keys, [2]int{i, end})
	}
	if last == 0 {
		return s, nil
	}
	b.WriteString(s[last:])
	return b.String(), keys
}
