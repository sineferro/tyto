// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

const (
	maxFindings = 1 << 20
	// window is the bytes of context a finding shows on each side of its match.
	window = 32
	hidden = "<match>"
)

var (
	errTooFindings = errors.New("sanitize: too many residual findings")
	etagNames      = map[string]bool{"etag": true, "if-match": true, "if-none-match": true}
	linkFields     = map[string]bool{"url": true, "from": true, "raw": true, "key": true, "pointer": true, "target": true}
	pathNames      = map[string]bool{"location": true, "link": true, "content-location": true}
)

// foldRune is r's case fold: the least rune of its Unicode fold orbit.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// fold is s with each rune case folded, with for each of its bytes the offset in s of the rune it came from,
// and one more for the end; off is nil when every byte stayed where it was.
func fold(s string) (out string, off []int32) {
	b := make([]byte, 0, len(s))
	for i, r := range s {
		n := len(b) // RuneLen does not say what is appended for a byte that is not UTF-8
		f, size := r, utf8.RuneLen(r)
		if r == utf8.RuneError && !strings.HasPrefix(s[i:], string(utf8.RuneError)) {
			b, size = append(b, s[i]), 1
		} else {
			f = foldRune(r)
			b = utf8.AppendRune(b, f)
		}
		if off == nil && (utf8.RuneLen(f) != size || len(b) != i+size) {
			off = make([]int32, 0, len(s)+1)
			for k := range n {
				off = append(off, i32(k))
			}
		}
		if off != nil {
			for len(off) < len(b) {
				off = append(off, i32(i))
			}
		}
	}
	if off == nil {
		return string(b), nil
	}
	return string(b), append(off, i32(len(s)))
}

// pseudonymous says whether a certificate holds only what the sanitizer writes into one: an Ed25519 key and every
// subject and issuer value and alternative name in pseudonym form.
func pseudonymous(c *x509.Certificate) bool {
	if _, ok := c.PublicKey.(ed25519.PublicKey); !ok {
		return false
	}
	for _, n := range append(slices.Clone(c.Subject.Names), c.Issuer.Names...) {
		v, ok := n.Value.(string)
		if !ok || len(v) > 2 && !identity.Name.Drawn(v) {
			return false
		}
	}
	for _, n := range c.DNSNames {
		if !identity.Name.Drawn(n) {
			return false
		}
	}
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); !ok || !identity.DrawnAddr(a.Unmap()) && !identity.Kept(a.Unmap()) {
			return false
		}
	}
	return true
}

func (s *scanner) regenerated(c *x509.Certificate) bool {
	if s.opts.regenerated != nil {
		sum := sha256.Sum256(c.Raw)
		return s.opts.regenerated[hex.EncodeToString(sum[:])]
	}
	return pseudonymous(c)
}

// eachCertificate calls f with each PEM certificate in s and the span between its own BEGIN line and its END line:
// text after an earlier BEGIN with no END of its own, which a broken block leaves, lies outside it.
func eachCertificate(s string, f func(span [2]int, c *x509.Certificate)) {
	const begin, end = "-----BEGIN CERTIFICATE-----", "-----END CERTIFICATE-----"
	for at := 0; ; {
		i := strings.Index(s[at:], begin)
		if i < 0 {
			return
		}
		i += at
		j := strings.Index(s[i+len(begin):], end)
		if j < 0 {
			return
		}
		e := i + len(begin) + j
		i += strings.LastIndex(s[i:e], begin)
		at = e + len(end)
		block, _ := pem.Decode([]byte(s[i:at]))
		if block == nil {
			continue
		}
		if c, err := x509.ParseCertificate(block.Bytes); err == nil {
			f([2]int{i + len(begin), e}, c)
		}
	}
}

// within says whether [i, j) lies wholly inside one of spans, which are sorted and apart.
func within(spans [][2]int, i, j int) bool {
	k, _ := slices.BinarySearchFunc(spans, i, func(sp [2]int, at int) int { return sp[1] - at - 1 })
	return k < len(spans) && spans[k][0] <= i && j <= spans[k][1]
}

func (s *scanner) collectPrints(text string) {
	eachCertificate(text, func(_ [2]int, c *x509.Certificate) {
		if s.regenerated(c) {
			for _, d := range sums(c.Raw) {
				s.prints[hex.EncodeToString(d)] = true
			}
		}
	})
}

type finding struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
	Offset  int    `json:"offset"`
	Matcher string `json:"matcher"`
	Kind    string `json:"kind"`
	SHA256  string `json:"sha256"`
	Context string `json:"context"`
	Waived  bool   `json:"waived"`
}

type reviewEntry struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
}

// The kinds of finding, and what a kept finding's matcher starts with before its class.
const (
	kindScan   = "scan"
	kindKept   = "kept"
	kindNotice = "notice"
	keptPrefix = "kept-"
)

// printedKept says whether a run's end prints its kept findings of each class; a test holds it to identity.Classes.
var printedKept = map[identity.Class]bool{
	identity.Serial: true, identity.UUID: true, identity.MAC: true, identity.IP: true, identity.Name: false,
	identity.Account: false, identity.Cert: false, identity.Freetext: false, identity.Timestamp: false,
	identity.Session: false, identity.Secret: false,
}

// scanResult is what the residual scan found in a tree: its findings, which of the run's waivers it used, by
// their place in the list, and the places listed for review.
type scanResult struct {
	findings []finding
	used     []bool
	review   []reviewEntry
}

// unused are the waivers no scan of the run used, a credential waiver's member name left out, as a report shows
// no name the vocabulary does not.
func unused(waivers []Waiver, used []bool) []Waiver {
	var out []Waiver
	for i, w := range waivers {
		if !used[i] {
			w.Name = ""
			out = append(out, w)
		}
	}
	return out
}

// binds says whether a waiver of a finding's place holds for the finding: a credential finding's waiver gives the
// member name and the length of the value it waives, so a value that comes to stand where a waived one stood, by
// the place a report shows, is not waived with it.
func binds(w Waiver, r rawFinding) bool {
	return r.matcher != credMatcher || w.Name == r.name && w.Length == r.length
}

// scanOptions are what sanitize knows that verify does not: the originals, which no finding may show, the
// certificates it wrote, the only ones it exempts, and the originals the output keeps and the places of its words.
type scanOptions struct {
	// originals are the spans of a text where the sweep would take an original, bounded or not as the sweep reads it.
	originals   func(t string, bounded bool) [][2]int
	regenerated map[string]bool
	kept        []keptText
	words       []placeRef
	// most is the most bytes of one body read.
	most int64
	// live are the shapes sanitize's input holds outside its registries and schemas, and every notation of each
	// original collected, so its prose guard is stricter than verify's, which reads only the output.
	live map[string]bool
	// opaque and pages are the body files sanitize wrote coded as read, and the small error pages, as the input
	// decided them. The output's reading decides as verify's does, and where the input decided otherwise the
	// input's notice is given too.
	opaque, pages map[string]bool
	// creds are the rules a trace's bodies are read by for credentials alone: what they rule is no finding of a
	// credential, though none of them exempts anything else.
	creds *rules.Set
}

// rawFinding is a finding before its place is told from its siblings: its pointer shown, and as written.
type rawFinding struct {
	file, written  string
	shown          []string
	offset, length int // the match's bytes as read
	matcher, kind  string
	context        string
	name           string // the member a credential finding's value is under, which only its waiver gives
}

type rawKey struct {
	file, written string
	offset        int
	matcher, kind string
}

type scanner struct {
	guards *guards
	budget *budget
	opts   scanOptions
	vocab  *rules.Vocabulary
	props  *rules.Vocabulary
	deny   *matcher
	prints map[string]bool
	// live are the shapes the output holds outside its registries and schemas, by shapeKey.
	live       map[string]bool
	oem        map[string]bool // the tree's OEM namespace names
	raw        []rawFinding
	seen       map[rawKey]bool
	review     []reviewEntry
	*attrIndex // of the capture, or of the trace
}

// visible is a member name as a displayed pointer shows it: only a name the shipped vocabulary lists whole, actions
// and annotations included; anything else is hidden.
func (s *scanner) visible(name string) string {
	if s.vocab.Has(name) {
		return name
	}
	return hidden
}

// show is the segments of a pointer as the report shows them. In a body a segment is shown if it is an array's
// index or a name the vocabulary allows; the other files' field names are the formats', but for the keys of the
// capture's host state.
func (s *scanner) show(file string, path []string, index []bool) []string {
	out := make([]string, len(path))
	body := strings.HasPrefix(file, "bodies/") || strings.Contains(file, "/bodies/")
	for i, seg := range path {
		switch {
		case body && i < len(index) && index[i]:
			out[i] = seg
		case body:
			out[i] = s.visible(seg)
		case file == "capture.json" && i >= 2 && path[0] == "hostState":
			out[i] = hidden
		default:
			out[i] = seg
		}
	}
	return out
}

// add records a finding of length bytes at a place, its context shown. A place seen again is not recorded again.
func (s *scanner) add(file string, path []string, index []bool, offset, length int, matcher, kind, context string) error {
	key := rawKey{file, pointerOf(path), offset, matcher, kind}
	if s.seen[key] {
		return nil
	}
	if len(s.raw) >= maxFindings {
		return errTooFindings
	}
	s.seen[key] = true
	at, written, shown := s.place(file, path, index)
	s.raw = append(s.raw, rawFinding{file: at, written: pointerOf(written), shown: shown,
		offset: offset, length: length, matcher: matcher, kind: kind, context: context})
	return nil
}

// notice records a notice of a whole file.
func (s *scanner) notice(file, matcher, context string) error {
	return s.add(file, nil, nil, 0, 0, matcher, kindNotice, context)
}

// coded gives the notices of a body's coding: encoded when it was left coded, or the input's reading of it was,
// since what the input left coded was not swept whatever the output's reading. It says whether the body stays
// unread.
func (s *scanner) coded(file string, ob opened, leftCoded bool) (bool, error) {
	if ob.opaque || leftCoded {
		if err := s.notice(file, "encoded", "the body is encoded: left as it was"); err != nil || ob.opaque {
			return ob.opaque, err
		}
	}
	return false, nil
}

// ordinal is segs with n added to its last hidden segment; false when none is hidden.
func ordinal(segs []string, n int) ([]string, bool) {
	for j := len(segs) - 1; j >= 0; j-- {
		if segs[j] == hidden {
			segs = slices.Clone(segs)
			segs[j] = hidden + "#" + strconv.Itoa(n)
			return segs, true
		}
	}
	return segs, false
}

// place is a place as the report names it: its file, its path as written and as shown.
func (s *scanner) place(file string, path []string, index []bool) (string, []string, []string) {
	return file, path, s.show(file, path, index)
}

// twin says whether a scan matcher finds the shape of a kept original's class.
func twin(kept, scanned string) bool {
	c, err := identity.Parse(strings.TrimPrefix(kept, keptPrefix))
	return err == nil && c.Shadows(scanned)
}

// result is the findings with their places told apart and the waivers applied: a place shown the same as others
// of its offset, matcher and kind takes an ordinal on its last hidden segment, and each waiver waives one finding
// at most, the first of its place. A kept finding's matcher names it kept, so no scan waiver waives it. A scan
// finding of the very text of a kept one, its twin, is the kept one's alone, unless nothing else is shown; as
// verify reports the twin alone, a kept finding's waiver waives a twin no waiver of its own waives. It says which
// waivers it used.
func (s *scanner) result(waivers []Waiver) ([]finding, []bool) {
	type group struct{ total, next int }
	keyOf := func(i int) rawKey {
		r := s.raw[i]
		return rawKey{r.file, pointerOf(r.shown), r.offset, r.matcher, r.kind}
	}
	// Ordinals are told over every finding, twins included, as verify, which keeps them, tells them.
	groups := map[rawKey]*group{}
	for i := range s.raw {
		k := keyOf(i)
		if groups[k] == nil {
			groups[k] = &group{}
		}
		groups[k].total++
	}
	pointers := make([]string, len(s.raw))
	for i, r := range s.raw {
		g := groups[keyOf(i)]
		g.next++
		shown := r.shown
		if g.total > 1 {
			shown, _ = ordinal(shown, g.next)
		}
		pointers[i] = pointerOf(shown)
	}
	type extent struct {
		file, written  string
		offset, length int
	}
	kept := map[extent][]int{}
	for i, r := range s.raw {
		if r.kind == kindKept {
			e := extent{r.file, r.written, r.offset, r.length}
			kept[e] = append(kept[e], i)
		}
	}
	// A twin is dropped, and the kept finding takes its place as shown, which the kept one's waiver then names.
	dropped := make([]bool, len(s.raw))
	paired := map[int]bool{}
	for i, r := range s.raw {
		if r.kind != kindScan || r.context == hidden {
			continue
		}
		for _, k := range kept[extent{r.file, r.written, r.offset, r.length}] {
			if !paired[k] && twin(s.raw[k].matcher, r.matcher) {
				paired[k], dropped[i], pointers[k] = true, true, pointers[i]
				break
			}
		}
	}
	waived := map[Waiver][]int{}
	for i, w := range waivers {
		k := Waiver{File: w.File, Pointer: w.Pointer, Offset: w.Offset, Matcher: w.Matcher}
		waived[k] = append(waived[k], i)
	}
	used := make([]bool, len(waivers))
	var out []finding
	for i, r := range s.raw {
		if dropped[i] {
			continue
		}
		f := finding{File: r.file, Pointer: pointers[i], Offset: r.offset, Matcher: r.matcher, Kind: r.kind,
			Context: r.context}
		place := []string{f.File, f.Pointer, strconv.Itoa(r.offset), r.matcher, r.kind}
		sum := sha256.Sum256([]byte(strings.Join(place, "\x00")))
		f.SHA256 = hex.EncodeToString(sum[:])
		k := Waiver{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher}
		for _, n := range waived[k] {
			if !used[n] && binds(waivers[n], r) {
				used[n], f.Waived = true, true
				break
			}
		}
		out = append(out, f)
	}
	for i := range out {
		f := &out[i]
		if f.Waived || f.Kind != kindScan {
			continue
		}
		for n, w := range waivers {
			if !used[n] && w.File == f.File && w.Pointer == f.Pointer && w.Offset == f.Offset && twin(w.Matcher, f.Matcher) {
				used[n], f.Waived = true, true
				break
			}
		}
	}
	return out, used
}

// hiddenSpans are the spans of t a finding's context never shows: every shape the scan knows there, exempt or not,
// every run of hex digits that could be part of an identifier, every URL credential and query value, the hits,
// and, in sanitize, each original wherever it stands; sorted and merged.
func (s *scanner) hiddenSpans(t string, path bool, hits []scan.Found) [][2]int {
	var spans [][2]int
	_ = urlParts(t, func(p urlPart) error {
		if p.kind != partHost {
			spans = append(spans, [2]int{p.at, p.end})
		}
		return nil
	})
	for _, m := range scan.Text(t, path) {
		spans = append(spans, [2]int{m.At, m.At + len(m.Text)})
	}
	for _, m := range hits {
		spans = append(spans, [2]int{m.At, m.At + len(m.Text)})
	}
	spans = append(spans, hexSpans(t)...)
	if s.opts.originals != nil {
		spans = append(spans, s.opts.originals(t, false)...)
	}
	return merged(spans)
}

func isHexChar(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// hexSpans are the runs of hex digits, joined by single separators, of twelve digits or more: any of them may be
// part of an identifier a window cuts.
func hexSpans(t string) [][2]int {
	var out [][2]int
	for i := 0; i < len(t); {
		if !isHexChar(t[i]) {
			i++
			continue
		}
		j, digits := i, 0
		for j < len(t) {
			switch {
			case isHexChar(t[j]):
				digits++
				j++
				continue
			case (t[j] == ':' || t[j] == '-' || t[j] == '.') && j+1 < len(t) && isHexChar(t[j+1]) && j > i:
				j++
				continue
			}
			break
		}
		if digits >= 12 {
			out = append(out, [2]int{i, j})
		}
		i = j
	}
	return out
}

// merged is spans sorted, those that meet joined.
func merged(spans [][2]int) [][2]int {
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	var out [][2]int
	for _, sp := range spans {
		if n := len(out); n > 0 && sp[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], sp[1])
			continue
		}
		out = append(out, sp)
	}
	return out
}

func (s *scanner) mask(t string) string { return maskWith(s.opts.originals, t) }

// maskWith is a name the report shows, a type, a URL or a pointer, with each match the scan makes in it, and
// each original where the sweep would take it, hidden.
func maskWith(originals func(string, bool) [][2]int, t string) string {
	var spans [][2]int
	for _, m := range scan.Text(t, strings.HasPrefix(t, "/")) {
		spans = append(spans, [2]int{m.At, m.At + len(m.Text)})
	}
	_ = urlParts(t, func(p urlPart) error {
		if p.kind != partHost {
			spans = append(spans, [2]int{p.at, p.end})
		}
		return nil
	})
	if originals != nil {
		spans = append(spans, originals(t, true)...)
	}
	return masked(t, merged(spans), 0, len(t))
}

// masked is t[from:to] with each hidden span in it shown as <match>.
func masked(t string, spans [][2]int, from, to int) string {
	var b strings.Builder
	k, _ := slices.BinarySearchFunc(spans, from, func(sp [2]int, at int) int { return sp[1] - at })
	at := from
	for ; k < len(spans) && spans[k][0] < to; k++ {
		if sp := spans[k]; sp[1] > at {
			b.WriteString(t[at:max(at, sp[0])])
			b.WriteString(hidden)
			at = min(sp[1], to)
		}
	}
	if at < to {
		b.WriteString(t[at:to])
	}
	return b.String()
}

// where is the place of a string: its file, the path in it, and which of the path's segments are indexes.
type where struct {
	file  string
	path  []string
	index []bool
}

// textOpts say how one string is read: whether shapes are looked for, whether it is a Redfish path, whether it is
// a registry or schema's text, and of its prose, and whether it is text no pseudonym is written into, a member name
// or a verbatim document's, where a shape in a pseudonym's form is an original.
type textOpts struct{ shapes, path, registry, static, raw bool }

// text scans one string for shapes and denylist words.
func (s *scanner) text(w where, str string, o textOpts) error {
	views := []view{{str, nil}}
	if v := unescapedView(str); v.off != nil {
		views = append(views, v)
	}
	for _, v := range views {
		var hits []scan.Found
		if o.shapes {
			var regen [][2]int
			if strings.Contains(v.text, "-----BEGIN CERTIFICATE-----") {
				eachCertificate(v.text, func(span [2]int, c *x509.Certificate) {
					if s.regenerated(c) {
						regen = append(regen, span)
					}
				})
			}
			detect := scan.Matched
			if o.raw {
				detect = scan.Raw
			}
			for _, m := range detect(v.text, o.path) {
				switch {
				case s.guards.skip(v.text, m), o.registry && versionQuad(v.text, m):
				// An example in a registry's prose is no identifier unless the output holds it elsewhere.
				case o.static && !s.live[shapeKey(m)]:
				case s.prints[identity.Hex(m.Text)]:
				case within(regen, m.At, m.At+len(m.Text)):
				default:
					hits = append(hits, m)
				}
			}
		}
		if s.deny != nil {
			folded, off := fold(v.text)
			s.deny.each(folded, false, func(at, n, _ int) bool {
				i, j := at, at+n
				if off != nil {
					i, j = int(off[i]), int(off[j])
				}
				hits = append(hits, scan.Found{Match: scan.Match{At: i, Text: v.text[i:j]}, Matcher: "denylist"})
				return true
			})
		}
		if len(hits) == 0 {
			continue
		}
		spans := s.hiddenSpans(v.text, o.path, hits)
		for _, m := range hits {
			start, end := max(0, m.At-window), min(len(v.text), m.At+len(m.Text)+window)
			for start > 0 && !utf8.RuneStart(v.text[start]) {
				start--
			}
			for end < len(v.text) && !utf8.RuneStart(v.text[end]) {
				end++
			}
			context := masked(v.text, spans, start, end)
			if err := s.add(w.file, w.path, w.index, v.at(m.At), len(m.Text), m.Matcher, kindScan, context); err != nil {
				return err
			}
		}
	}
	return nil
}

// jsonScan reads one JSON document, a file of the tree or one line of one.
type jsonScan struct {
	s        *scanner
	file     string
	prefix   []string
	set      *rules.Set // the rules of a body, whose kept and review properties are exempt, or nil
	cred     *rules.Set // the rules that say which credentials are ruled, a body's set or a trace body's, or nil
	body     bool       // a body, not a line of a file of fixed fields
	verbatim bool
	registry bool
	request  bool // a request's body
	raw      bool // a verbatim document's, whatever its rule set
	bios     bool // a capture's Bios body, whose attributes' values its registry may list
}

func (j *jsonScan) run(data []byte) error {
	var lastPtr, lastStr string
	// A hit comes before the string it is at.
	keepAt, reviewedAt := -1, -1
	hit := func(h rules.Hit) {
		if j.set == nil {
			return
		}
		switch h.Kind {
		case rules.Keep:
			keepAt = h.Offset
		case rules.Review:
			if h.Offset >= 0 {
				reviewedAt = h.Offset
			}
			at, _, shown := j.s.place(j.file, h.Names, h.Index)
			j.s.review = append(j.s.review, reviewEntry{at, pointerOf(shown)})
		}
	}
	walk := j.set
	if walk == nil {
		walk = j.cred
	}
	var beside map[int]told
	if j.cred != nil {
		beside = j.s.told(data, j.raw, j.request)
	}
	_, err := walk.Scan(data, false, hit, func(js rules.Leaf) error {
		w := where{j.file, js.Names, js.Index}
		if len(j.prefix) > 0 {
			w.path = append(slices.Clone(j.prefix), js.Names...)
			w.index = nil
		}
		if js.Number {
			raw := string(data[js.Start:js.End])
			if j.cred != nil && !js.Ruled {
				if err := j.numberAt(w, js, raw, beside[js.Start], 0); err != nil {
					return err
				}
			}
			// The shapes are a string's; a number is read for the denylist's words alone.
			return j.s.text(w, raw, textOpts{})
		}
		v := rules.Unquote(data[js.Start:js.End])
		o := textOpts{shapes: true, path: j.verbatim || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "./"),
			registry: j.registry, raw: j.raw}
		o.static = j.registry && staticText(js.Names, js.Index)
		if js.Name {
			// A body's member names are never rewritten; capture.json's host state keys are.
			o.static, o.raw = false, j.body
			return j.s.text(w, v, o)
		}
		if j.body && !j.verbatim {
			if note := unread(v, 0); note != "" {
				if err := j.s.add(w.file, w.path, w.index, 0, 0, "embedded", kindNotice, note); err != nil {
					return err
				}
			}
		}
		last := ""
		if len(js.Names) > 0 {
			last = js.Names[len(js.Names)-1]
		}
		if j.cred != nil && !js.Ruled && v != "" {
			found, err := j.credentialAt(w, js, v, beside[js.Start], 0)
			if err == nil && !found && !j.raw {
				err = j.embedded(w, js, v, 0, func(n int) int { return n })
			}
			if err != nil {
				return err
			}
		}
		// A body's pointer is never built for every string: a long member name would make that quadratic. The
		// other files are lines of fixed fields, whose pointer is built only where a header's name and value pair.
		var field []string
		full := ""
		if !j.body {
			field = lineField(j.prefix, js.Names)
			if j.file == "capture.json" || headerItem(field) {
				full = "/" + strings.Join(j.prefix, "/") + pointerOf(js.Names)
				if len(j.prefix) == 0 {
					full = pointerOf(js.Names)
				}
			}
		}
		switch {
		case js.Start == keepAt, js.Start == reviewedAt:
			o.shapes = false
		case last == "ETag" || last == "@odata.etag" || full == "/tls/leafSha256" && j.file == "capture.json" ||
			j.file == "requests.jsonl" && slices.Equal(field, []string{"body", "sha256"}):
			o.shapes = false
		case last == "@odata.id" || last == "@odata.nextLink" || len(field) == 1 && linkFields[field[0]]:
			o.path = true
		case j.file == "requests.jsonl" && headerItem(field) && field[2] == "1" && lastPtr == full[:len(full)-1]+"0":
			n := strings.ToLower(lastStr)
			o.shapes = !etagNames[n]
			o.path = o.path || pathNames[n]
		}
		lastPtr, lastStr = full, v
		return j.s.text(w, v, o)
	})
	return err
}

// lineField is the field of a line file a string is at: the tokens of its pointer after the first, which must be a
// line's number; nil when it is not. A line's number is its prefix, or the pointer's first name when it has none.
func lineField(prefix, names []string) []string {
	switch {
	case len(prefix) == 0 && len(names) > 0 && digits(names[0]):
		return names[1:]
	case len(prefix) == 1 && digits(prefix[0]):
		return names
	}
	return nil
}

// headerItem says whether field is a header's name or value: reqHeaders or respHeaders, the header's index, then 0
// or 1.
func headerItem(field []string) bool {
	return len(field) == 3 && (field[0] == "reqHeaders" || field[0] == "respHeaders") && digits(field[1]) &&
		(field[2] == "0" || field[2] == "1")
}

// digits says whether s is a run of ASCII digits.
func digits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// credentialAt records a credential finding of string v at an offset in the string at w, and says whether it is one: one
// a registry gives as a password's value, or, outside a verbatim document, whose own words a member's name is not, one
// that is no redaction and that a credential's name holds, or an attribute of a Bios body that a registry types Password,
// or that is paired with a credential's name. beside is what the members beside v tell of it.
func (j *jsonScan) credentialAt(w where, js rules.Leaf, v string, beside told, at int) (bool, error) {
	name, ok := j.s.credential(js.Names, js.Index)
	note := ""
	switch {
	case beside == toldPassword:
		name, note = js.Names[len(js.Names)-1], credNote(false, len(v), true)
	case j.raw || credential.Marked(v):
		return false, nil
	case ok && secretLike(v):
		note = credNote(false, len(v), false)
		// A value the registry lists is a setting's word, not a credential; a reviewer is told why any other stood.
		if j.bios && len(js.Names) == 2 && js.Names[0] == "Attributes" && !js.Index[1] {
			why := j.s.unlisted(j.file, js.Names[1], v)
			if why == "" {
				return false, nil
			}
			note += "; " + why
		}
	case (beside == toldTyped || beside == toldUnder) && holdsWritten(v, 1):
		note = typedNote(false, len(v))
	case beside == toldPair && secretLike(v):
		note = pairNote(len(v))
	default:
		return false, nil
	}
	return true, j.s.addCred(w, name, at, len(v), note)
}

// numberAt is credentialAt for a number, as written; one of a password's attribute is a credential unless it is zero.
func (j *jsonScan) numberAt(w where, js rules.Leaf, raw string, beside told, at int) error {
	name, ok := j.s.credential(js.Names, js.Index)
	switch {
	case j.raw:
	case ok && secretNumber(name, raw):
		return j.s.addCred(w, name, at, len(raw), credNote(true, len(raw), false))
	case (beside == toldTyped || beside == toldUnder) && strings.ContainsAny(raw, "123456789"):
		return j.s.addCred(w, name, at, len(raw), typedNote(true, len(raw)))
	}
	return nil
}

// embedded records the credentials in the JSON document that v, the string outer in the string at w, holds, as deep as
// the sweep reads one: each value judged by its path in the document below outer's. at gives the offset in w's string of
// one in v.
func (j *jsonScan) embedded(w where, outer rules.Leaf, v string, depth int, at func(int) int) error {
	if depth >= maxEmbedded {
		return nil
	}
	doc, ok := embeddedJSON(v)
	if !ok {
		return nil
	}
	beside := j.s.told(doc, false, false)
	_, err := j.cred.Scan(doc, false, nil, func(js rules.Leaf) error {
		if js.Name || js.Ruled {
			return nil
		}
		raw, start := doc[js.Start:js.End], js.Start
		js.Names, js.Index = slices.Concat(outer.Names, js.Names), slices.Concat(outer.Index, js.Index)
		if js.Number {
			return j.numberAt(w, js, string(raw), beside[start], at(start))
		}
		in := rules.Unquote(raw)
		found, err := j.credentialAt(w, js, in, beside[start], at(start+1))
		if err != nil || found {
			return err
		}
		return j.embedded(w, js, in, depth+1, func(n int) int { return at(start + rawAt(raw, n)) })
	})
	return err
}

// unread is why a string that starts as JSON is not read as the sweep reads it: not JSON, or holding JSON
// deeper than is read; empty when it is read or holds no JSON.
func unread(v string, depth int) string {
	if !startsJSON(v) {
		return ""
	}
	// One copy for the whole document: a conversion for each of its strings takes quadratic time.
	b := []byte(v)
	n := depthOf(b)
	if n < 0 {
		return "the string starts as JSON but is not JSON: swept as text"
	}
	if depth >= maxEmbedded || n > maxNesting {
		return "the string holds JSON deeper than is read: swept as text"
	}
	note := ""
	_ = eachJSONString(b, func(s rules.Leaf) error {
		if note == "" && !s.Name && !s.Number {
			note = unread(rules.Unquote(b[s.Start:s.End]), depth+1)
		}
		return nil
	})
	return note
}
