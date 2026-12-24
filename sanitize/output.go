// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

type written struct {
	drops  []string
	etags  []string        // the URLs whose ETag was dropped, in order
	tagged map[string]bool // the same, to list each once
	types  map[string]int
	// kept are the originals the output holds where it must: in member names, pointers, numbers and the fields of
	// a fixed vocabulary.
	kept []keptText
	// keptOf counts the kept places of each original, by class and lower case, and keptAt holds those counted, a
	// place noted twice being one finding.
	keptOf map[[2]string]int
	keptAt map[keptPlace]bool
	// words are the places of word originals, each replaced where it was classed.
	words []placeRef
	// redacted counts the credentials, query values and private keys redacted in place.
	redacted int
	// errorPages counts the small error pages swept as text.
	errorPages int
	// opaque are the body files written as they were read, coded, and pages the small error pages, each as the
	// input decided it, so the scan of the output follows the input.
	opaque, pages map[string]bool
}

// errorPage says whether a response that is not JSON is a small error page, which is swept and scanned as text with
// no notice: a 4xx or 5xx status, a text type or none, and at most 4096 bytes decoded.
func errorPage(r capdir.Request, n int) bool { return errorPageOf(r.Status, r.RespHeaders, n) }

// errorPageOf is errorPage for an answer's status and headers.
func errorPageOf(status int, headers [][2]string, n int) bool {
	media, typed := "", false
	for _, h := range headers {
		if strings.EqualFold(h[0], "Content-Type") {
			media, _, _ = strings.Cut(h[1], ";")
			typed = true
		}
	}
	media = strings.ToLower(strings.TrimSpace(media))
	return status >= 400 && status <= 599 && (!typed || strings.HasPrefix(media, "text/")) && n <= 4096
}

// placeRef is a place in a file: its path, and for a body which segments are array indexes.
type placeRef struct {
	file  string
	path  []string
	index []bool
}

// keptText is one original the output keeps: where it is, its offset in the string as written, its length as
// read, its class, whether it is in the member name its path ends in, and the rules that classed a secret.
type keptText struct {
	placeRef
	offset, length int
	class          string
	name           bool
	by             []rules.Origin
	// more says the finding counts the places of its original past maxKeptOf, this the first of them.
	more bool
}

// keptPlace is where a kept finding stands, as the scan tells findings apart.
type keptPlace struct {
	file, pointer string
	offset        int
	class         string
}

// maxKeptOf is the most kept places of one original found each as its own finding, so that a common one glued
// throughout a capture holds no more memory than this.
const maxKeptOf = 64

// note records what a sweep of a field left, each a finding at file and path.
func (w *written) note(file string, path []string, index []bool, left []leftover) {
	for _, l := range left {
		of := [2]string{l.class, strings.ToLower(l.text)}
		if w.keptOf == nil {
			w.keptOf, w.keptAt = map[[2]string]int{}, map[keptPlace]bool{}
		}
		// Past the first maxKeptOf, the next place stands for the rest.
		at := keptPlace{file, pointerOf(path), l.at, l.class}
		if w.keptOf[of] > maxKeptOf || w.keptAt[at] {
			continue
		}
		w.keptOf[of]++
		w.keptAt[at] = true
		ref := placeRef{file, slices.Clone(path), slices.Clone(index)}
		w.kept = append(w.kept, keptText{placeRef: ref, offset: l.at, length: len(l.text), class: l.class, by: l.by,
			more: w.keptOf[of] > maxKeptOf})
	}
}

// field is s swept, what the sweep kept or left noted at file and path, and a word in a URL, or a version's quad
// outside a version member, listed there.
func (p *plan) field(w *written, file string, path []string, s string, pointer bool) string {
	r := p.sw.sweep(s, pointer)
	if w != nil {
		w.redacted += r.redacted
		w.note(file, path, nil, r.places)
		w.reviewed(r, placeRef{file, slices.Clone(path), nil})
		if n := len(path); n > 0 && p.versionQuad(path[n-1], s) {
			w.words = append(w.words, placeRef{file, slices.Clone(path), nil})
		}
	}
	return r.text
}

// reviewed lists the place of a string whose URL held a word.
func (w *written) reviewed(r swept, at placeRef) {
	if r.word {
		w.words = append(w.words, at)
	}
}

// rawField is a header value or reason swept: one escaped, as a value that is not UTF-8 is written, is swept as
// its bytes and escaped again. It says whether the result is escaped.
func (p *plan) rawField(w *written, file string, path []string, s string, escaped bool) (string, bool) {
	raw, ok := capdir.UnescapeValue(s)
	if !escaped || !ok {
		return p.field(w, file, path, s, false), false
	}
	return capdir.EscapeValue(p.field(w, file, path, raw, false))
}

func at(i int) string { return strconv.Itoa(i) }

var number = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// emptyMembers is a log entry collection with no members: its Members array empty and its count 0.
func emptyMembers(body []byte) []byte {
	d := jsonDecoder(body)
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return body
	}
	type span struct {
		start, end int
		with       string
	}
	var spans []span
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return body
		}
		member := name.String()
		with, kind := "", d.PeekKind()
		switch {
		case member == "Members" && kind == '[':
			with = "[]"
		case member == "Members@odata.count" && kind == '0':
			with = "0"
		default:
			if err := d.SkipValue(); err != nil {
				return body
			}
			continue
		}
		v, err := d.ReadValue()
		if err != nil {
			return body
		}
		end := int(d.InputOffset())
		spans = append(spans, span{end - len(v), end, with})
	}
	var out []byte
	last := 0
	for _, sp := range spans {
		out = append(out, body[last:sp.start]...)
		out = append(out, sp.with...)
		last = sp.end
	}
	return append(out, body[last:]...)
}

func setLength(hs [][2]string, was, now int) {
	for i, h := range hs {
		// A length written with a sign or leading zeros counts as the number it reads as.
		if n, err := strconv.Atoi(h[1]); strings.EqualFold(h[0], "Content-Length") && err == nil && n == was {
			hs[i][1] = strconv.Itoa(now)
		}
	}
}

// headers is a line's headers swept, with the indexes of the values still escaped. Each original in a header
// name, which is kept, is noted.
func (p *plan) headers(w *written, line int, field string, hs [][2]string, raw []int) ([][2]string, []int) {
	out := make([][2]string, len(hs))
	var still []int
	for i, h := range hs {
		w.note("requests.jsonl", []string{at(line), field, at(i), "0"}, nil, p.sw.found(h[0], nil))
		escaped := slices.Contains(raw, i)
		name := h[0]
		challenge := credential.Challenge(name)
		// A credential is never written as received, whatever recorded it; an empty one holds nothing. A challenge keeps
		// its schemes.
		if h[1] != "" && (secretHeader(p.set, name) && !challenge && !credential.Marked(h[1]) || challenge && escaped) {
			n := len(h[1])
			if s, ok := capdir.UnescapeValue(h[1]); ok && escaped {
				n = len(s)
			}
			out[i] = [2]string{h[0], redaction(n)}
			w.redacted++
			continue
		}
		if challenge {
			// A challenge keeps its schemes and parameter names; the values, which may be bound to a session, go.
			v, n, _ := credential.RedactChallenge(h[1])
			w.redacted += n
			h[1] = v
		}
		v, esc := p.rawField(w, "requests.jsonl", []string{at(line), field, at(i), "1"}, h[1], slices.Contains(raw, i))
		out[i] = [2]string{h[0], v}
		if esc {
			still = append(still, i)
		}
	}
	return out, still
}

func (p *plan) keys(w *written, side string, m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		path := []string{"hostState", side, k}
		out[p.field(w, "capture.json", path, k, false)] = p.field(w, "capture.json", path, m[k], false)
	}
	return out
}

// opaqueValue stands for a distinguished name's value that is no string. It carries no length, unlike credential.Redaction,
// and its bytes are those of earlier sanitized output.
const opaqueValue = "<redacted>"

// dn rebuilds a distinguished name from its attributes, each type and value swept, what the sweep of a type leaves
// noted at capture.json's tls member name in w, when given; a hex value that is no string is redacted.
func (p *plan) dn(w *written, name, s string) string {
	var b strings.Builder
	var left []leftover
	// A subject that is no distinguished name is all type.
	for _, a := range parseDN(s) {
		typ := p.sw.sweep(a.typ, false)
		for _, l := range typ.places {
			left = append(left, leftover{l.text, l.class, b.Len() + l.at, l.by})
		}
		b.WriteString(typ.text + "=")
		// A value is collected whole, so its sweep leaves nothing.
		v, word := p.words[identity.Original{Class: identity.Name, Value: a.value}]
		if !word {
			v = p.sw.str(a.value)
		}
		if a.opaque {
			v = opaqueValue
		}
		b.WriteString(escapeDN(v) + a.sep)
	}
	if w != nil {
		w.note("capture.json", []string{"tls", name}, nil, left)
	}
	return b.String()
}

// capture is capture.json as the output holds it; what its sweep keeps is noted in w, when given.
func (p *plan) capture(c capdir.Capture, w *written) capdir.Capture {
	if host := rules.Host(c.Target); host != "" {
		if r, ok := p.words[identity.Original{Class: identity.Name, Value: host}]; ok {
			c.Target = strings.Replace(c.Target, host, r, 1)
		}
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"target", &c.Target}, {"note", &c.Note}, {"platformId", &c.PlatformID}, {"role", &c.Role}, {"family", &c.Family},
		{"tool", &c.Tool}, {"auth", &c.Auth}} {
		*f.v = p.field(w, "capture.json", []string{f.name}, *f.v, false)
	}
	// The note is an operator's free text, which no rule reads.
	if w != nil && c.Note != "" {
		w.words = append(w.words, placeRef{file: "capture.json", path: []string{"note"}})
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"version", &c.TLS.Version}, {"cipher", &c.TLS.Cipher}} {
		*f.v = p.field(w, "capture.json", []string{"tls", f.name}, *f.v, false)
	}
	c.States = slices.Clone(c.States)
	for i := range c.States {
		c.States[i] = p.field(w, "capture.json", []string{"states", at(i)}, c.States[i], false)
	}
	c.Unit = p.field(w, "capture.json", []string{"unit"}, c.Unit, false)
	c.HostState.Start, c.HostState.End = p.keys(w, "start", c.HostState.Start), p.keys(w, "end", c.HostState.End)
	c.Caps = slices.Clone(c.Caps)
	for i := range c.Caps {
		c.Caps[i].Collection = p.field(w, "capture.json", []string{"caps", at(i), "collection"}, c.Caps[i].Collection, false)
	}
	switch {
	case p.leaf == "":
		c.TLS.Subject, c.TLS.Issuer = p.dn(w, "subject", c.TLS.Subject), p.dn(w, "issuer", c.TLS.Issuer)
	case p.subject != "":
		c.TLS.LeafSHA256, c.TLS.Subject, c.TLS.Issuer = p.leaf, p.subject, p.issuer
	default:
		c.TLS.LeafSHA256 = p.leaf
		c.TLS.Subject, c.TLS.Issuer = p.dn(w, "subject", c.TLS.Subject), p.dn(w, "issuer", c.TLS.Issuer)
	}
	return c
}

// resource is the resource a URL names: its path, a trailing slash aside.
func resource(url string) string { return strings.TrimSuffix(pathOf(url), "/") }

// sweepJSON is a JSON body with every string value and number swept. The body's member names and the type
// annotations, which name the schema, are never rewritten; each original in one, or in a path segment that names
// a member, or left after the sweep, is noted. A number swept to what is no number stays, and is noted; so does
// every number of a verbatim document, which is never rewritten. An original inside a longer number is noted
// as one glued in a string is. A word is replaced where a rule classed it alone, and a string that holds JSON, two
// documents deep, is swept value by value and name by name.
// sweepJSON sweeps a body; placed are the originals collected at its classed strings, by offset, each of which the
// sweep must replace there, or it is kept; passwords are the offsets of strings redacted whole. registry
// says the body is a registry or schema served where they are, whose prose is swept as prose.
func (p *plan) sweepJSON(w *written, set *rules.Set, file string, body []byte, verbatim, registry bool,
	placed map[int][]identity.Original, passwords map[int]bool) ([]byte, int, error) {
	return p.sweepDoc(w, set, file, body, verbatim, registry, 0, nil, nil, placed, passwords)
}

func (p *plan) sweepDoc(w *written, set *rules.Set, file string, body []byte, verbatim, registry bool, depth int,
	outer []string, outerIndex []bool, placed map[int][]identity.Original, passwords map[int]bool) ([]byte, int, error) {
	// A hit comes before the string it is at, so the last one read is the only one a string can have.
	var hit func(rules.Hit)
	var read *rules.Set // the rules, when a hit is wanted
	classedAt, reviewedAt, classedTo := -1, -1, ""
	if !verbatim && (len(p.words) > 0 || len(p.wordParts) > 0 || len(p.unshifted) > 0) {
		read = set
		hit = func(h rules.Hit) {
			if h.Kind != rules.Identify || h.Offset < 0 || h.Original.Value == "" {
				return
			}
			if o := asRead(h.Original); p.words[o] != "" {
				classedAt, classedTo = h.Offset, p.words[o]
			} else if p.wordParts[o] || p.unshifted[o] {
				reviewedAt = h.Offset
			}
		}
	}
	return rewriteStrings(body, read, hit, func(v string, path []string, index []bool, at int, num bool) string {
		common := !num && !verbatim && p.common[strings.ToLower(v)] && credMember(memberOf(path, index))
		if depth > 0 {
			path, index = outer, outerIndex
		}
		if n := len(path); n > 0 && path[n-1] == "@odata.type" {
			w.note(file, path, index, p.sw.kept(v))
			return v
		}
		if n := len(path); n > 0 && path[n-1] == "@odata.context" {
			// The context names the schema, so only its URL's credentials and query values go.
			r, _, _, n := p.sw.inURLs(v)
			w.redacted += n
			w.note(file, path, index, p.sw.found(r, nil))
			return r
		}
		if n := len(path); n > 0 && path[n-1] == "Model" && !num && p.vendor != nil && p.vendor(strings.ToLower(v)) {
			return v
		}
		if passwords[at] || common {
			w.redacted++
			return redaction(len(v))
		}
		if at == classedAt && !num {
			w.words = append(w.words, placeRef{file, slices.Clone(path), slices.Clone(index)})
			return classedTo
		}
		if at == reviewedAt {
			w.words = append(w.words, placeRef{file, slices.Clone(path), slices.Clone(index)})
		}
		// A classed value is replaced whole, whatever it holds.
		if depth < maxEmbedded && !verbatim && !num && len(placed[at]) == 0 {
			if inner, ok := embeddedJSON(v); ok {
				// What the document keeps is noted where it stands in the string, by the string's own sweep where the
				// document spells it as it is.
				in := &written{}
				if out, _, err := p.sweepDoc(in, set, file, inner, false, false, depth+1, path, index, nil, nil); err == nil {
					r := p.sw.sweep(string(out), false)
					w.redacted += in.redacted + r.redacted
					w.words = append(w.words, in.words...)
					w.note(file, path, index, r.places)
					if len(in.kept) > 0 {
						if held, ok := p.held(r.text, depth); ok {
							w.note(file, path, index, held)
						} else {
							w.kept = append(w.kept, in.kept...)
						}
					}
					w.reviewed(r, placeRef{file, slices.Clone(path), slices.Clone(index)})
					return r.text
				}
			}
		}
		if num && !p.numbers[v] {
			left := []leftover{{v, string(identity.Serial), 0, nil}}
			if !p.tokens[v] {
				left = p.sw.gluedIn(v)
			}
			w.note(file, path, index, left)
			return v
		}
		var r swept
		if registry && depth == 0 && !num && staticText(path, index) {
			r = p.sw.sweepProse(v)
		} else {
			r = p.sw.sweepURLs(v, false, !num)
		}
		w.redacted += r.redacted
		if num && r.text != v && (verbatim || !number.MatchString(r.text)) {
			w.note(file, path, index, []leftover{{v, string(identity.Serial), 0, nil}})
			return v
		}
		w.note(file, path, index, r.places)
		if n := len(path); n > 0 && !num && p.versionQuad(path[n-1], v) {
			w.words = append(w.words, placeRef{file, slices.Clone(path), slices.Clone(index)})
		}
		var read, low string
		if len(placed[at]) > 0 {
			read, low = strings.ToLower(inPlace(v)), strings.ToLower(v)
		}
		for _, o := range placed[at] {
			// An original is held as written or as read once its query values are redacted.
			if ov := strings.ToLower(o.Value); (strings.Contains(read, ov) || strings.Contains(low, ov)) &&
				!p.sw.replaced(r, o.Value) {
				w.note(file, path, index, []leftover{{o.Value, string(o.Class), 0, nil}})
			}
		}
		w.reviewed(r, placeRef{file, slices.Clone(path), slices.Clone(index)})
		return r.text
	}, func(name string, path []string, index []bool) string {
		if depth == 0 {
			from := len(w.kept)
			w.note(file, path, index, p.sw.kept(name))
			for i := from; i < len(w.kept); i++ {
				w.kept[i].name = true
			}
			return name
		}
		// Nothing points into a string, so an embedded document's names are swept as its values are.
		r := p.sw.sweep(name, false)
		w.redacted += r.redacted
		w.note(file, outer, outerIndex, r.places)
		return r.text
	})
}

// held is what the strings of the document that text holds keep, as a reader of the document has them, each at its place in
// text. It says whether text still reads as a document.
func (p *plan) held(text string, depth int) ([]leftover, bool) {
	doc, ok := embeddedJSON(text)
	if !ok {
		return nil, false
	}
	var out []leftover
	_, err := (*rules.Set)(nil).Scan(doc, false, nil, func(s rules.Leaf) error {
		if s.Number {
			return nil // written one way only, so the text's own sweep finds it
		}
		raw := doc[s.Start:s.End]
		v := rules.Unquote(raw)
		left := p.sw.sweep(v, false).places
		if depth+1 < maxEmbedded {
			deeper, _ := p.held(v, depth+1)
			left = append(left, deeper...)
		}
		for _, l := range left {
			l.at = s.Start + rawAt(raw, l.at)
			out = append(out, l)
		}
		return nil
	})
	return out, err == nil
}

// rawAt is the offset in raw, a JSON string with its quotes, of what stands n bytes into the string it reads as.
func rawAt(raw []byte, n int) int {
	at := 1
	for n > 0 && at < len(raw)-1 {
		size, read := 1, 1
		if raw[at] == '\\' {
			size = 2
			if raw[at+1] == 'u' {
				size = 6
				if r, err := strconv.ParseUint(string(raw[at+2:at+6]), 16, 32); err == nil && r >= 0xd800 && r < 0xdc00 &&
					bytes.HasPrefix(raw[at+6:], []byte(`\u`)) {
					size = 12
				}
				read = len(rules.Unquote(slices.Concat([]byte{'"'}, raw[at:at+size], []byte{'"'})))
			}
		}
		at, n = at+size, n-read
	}
	return at
}

// withoutETags is doc with each @odata.etag member, by its name read and case aside, that drop takes left out, in
// one pass: each member goes with the comma before it, and the first member written after members left out loses
// the comma before it, so adjacent members leave none astray. It says the values left out and whether doc read as
// one JSON document; one that did not is returned as it was.
func withoutETags(doc []byte, drop func(value string) bool) ([]byte, []string, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(doc), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out []byte
	var removed []string
	last := 0
	var kept []bool // per open object, whether a member of it was written
	documents := 0
	// separator is where the comma before the token at i stands, or i when only blanks or an opening come first.
	separator := func(i int) int {
		j := i
		for j > 0 && strings.IndexByte(" \t\r\n", doc[j-1]) >= 0 {
			j--
		}
		if j > 0 && doc[j-1] == ',' {
			return j - 1
		}
		return i
	}
	for {
		depth := dec.StackDepth()
		if k, n := dec.StackIndex(depth); k == '{' && n%2 == 0 && dec.PeekKind() == '"' {
			raw, err := dec.ReadValue()
			if err != nil {
				return doc, nil, false
			}
			at := int(dec.InputOffset()) - len(raw)
			// keep writes the member at at: the first written after those left out takes no comma, nor blanks, before it.
			keep := func() {
				if !kept[len(kept)-1] {
					if c := separator(at); c < at && c >= last {
						last = at
					}
					kept[len(kept)-1] = true
				}
			}
			name, err := jsontext.AppendUnquote(nil, raw)
			if err != nil || !strings.EqualFold(string(name), etagMember) {
				keep()
				continue
			}
			value, err := dec.ReadValue()
			if err != nil {
				return doc, nil, false
			}
			v := string(value)
			if value.Kind() == '"' {
				if u, err := jsontext.AppendUnquote(nil, value); err == nil {
					v = string(u)
				}
			}
			if !drop(v) {
				keep()
				continue
			}
			out, last = append(out, doc[last:separator(at)]...), int(dec.InputOffset())
			removed = append(removed, v)
			continue
		}
		if depth == 0 {
			if documents++; documents > 1 {
				break
			}
		}
		tok, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return doc, nil, false
		}
		switch tok.Kind() {
		case '{':
			kept = append(kept, false)
		case '}':
			kept = kept[:len(kept)-1]
		}
	}
	// A document is one value: none, or a second after it, is not one.
	if _, err := dec.ReadToken(); documents != 2 || err != io.EOF {
		return doc, nil, false
	}
	if removed == nil {
		return doc, nil, true
	}
	return append(out, doc[last:]...), removed, true
}

// withoutHeaders is a header list with the headers drop takes left out, the raw indexes following; it says whether
// any went.
func withoutHeaders(hs [][2]string, raw []int, drop func(k int) bool) ([][2]string, []int, bool) {
	var out [][2]string
	var rawOut []int
	for k, h := range hs {
		if drop(k) {
			continue
		}
		if slices.Contains(raw, k) {
			rawOut = append(rawOut, len(out))
		}
		out = append(out, h)
	}
	return out, rawOut, len(out) < len(hs)
}

// entityTags are the opaque tags an ETag or a condition's list names, without W/ or quotes; a comma inside a tag's
// quotes is the tag's own.
func entityTags(v string) []string {
	var out []string
	add := func(part string) {
		t := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
			t = t[1 : len(t)-1]
		}
		if t != "" && t != "*" {
			out = append(out, t)
		}
	}
	start, quoted := 0, false
	for i := range len(v) {
		switch {
		case v[i] == '"':
			quoted = !quoted
		case v[i] == ',' && !quoted:
			add(v[start:i])
			start = i + 1
		}
	}
	add(v[start:])
	return out
}

// etagDrop is what --drop-etags drops: the ETags of each line whose body the run changed, and wherever they stand
// the tags so dropped. A body changed only where a dropped tag stood loses that tag and its own ETag, no more.
type etagDrop struct {
	on      bool
	changed map[int]bool // the lines whose body the sweep changed, ETags aside
	tags    map[string]bool
}

func (e *etagDrop) has(v string) bool {
	return slices.ContainsFunc(entityTags(v), func(t string) bool { return e.tags[t] })
}

// conditional says whether a request header names entity tags a server holds.
func conditional(name string) bool {
	return strings.EqualFold(name, "If-None-Match") || strings.EqualFold(name, "If-Match") || strings.EqualFold(name, "If-Range")
}

// body is line i's output body nb, whose input body is body, with the @odata.etag members dropped: all of them when
// the sweep changed the body, else those of a tag dropped. It says whether the line's ETags go and the members that
// went, as the input holds them.
func (e *etagDrop) body(i int, opaque bool, body, nb []byte) ([]byte, bool, []string) {
	if !e.on || opaque {
		return nb, false, nil
	}
	// The sweep keeps a body's members in order, so the input's members say which of the output's go; a body whose
	// members it does not keep in step loses all of them.
	var decided []bool
	_, values, _ := withoutETags(body, func(v string) bool {
		d := e.changed[i] || e.has(v)
		decided = append(decided, d)
		return d
	})
	k := 0
	out, _, _ := withoutETags(nb, func(string) bool {
		k++
		return k > len(decided) || decided[k-1]
	})
	if k != len(decided) {
		out, _, _ = withoutETags(nb, func(string) bool { return true })
	}
	return out, e.changed[i] || values != nil || !bytes.Equal(nb, body), values
}

// sweptBody is request i's body, read from data, as the output holds it decoded, ETags aside, and the body as read.
func (p *plan) sweptBody(res *written, c *collector, i int, r capdir.Request, data []byte) ([]byte, opened, error) {
	ob := c.budget.open(i, r.RespHeaders, data)
	body := ob.plain
	switch {
	case ob.opaque:
		return body, ob, nil
	case !validJSON(body):
		return []byte(p.field(res, r.Body.File, nil, string(body), false)), ob, nil
	}
	b := body
	if c.cleared[i] {
		b = emptyMembers(b)
	}
	set := c.set.For(r.URL, c.oem)
	nb, changed, err := p.sweepJSON(res, set, r.Body.File, b, c.verbatim[i], c.verbatim[i] && verbatimURL(r.URL), c.placed[i],
		c.passwords[i])
	if err != nil {
		return nil, ob, err
	}
	if t := c.types[i]; t != "" && changed > 0 {
		res.types[t] += changed
	}
	return nb, ob, nil
}

// errUntagged is a dropped ETag whose tags the run did not draw for, which would leave them elsewhere.
var errUntagged = errors.New("an ETag is dropped whose tags were not swept")

// etagMember is the body member that carries a resource's ETag.
const etagMember = "@odata.etag"

// write makes the output directory's files from the input, swept, and returns what it dropped and changed.
func write(ctx context.Context, out string, marker []byte, d *capdir.Dir, c *collector, p *plan, e *etagDrop,
) (*written, error) {
	res := &written{types: map[string]int{}, tagged: map[string]bool{}, opaque: map[string]bool{}, pages: map[string]bool{}}
	w, err := capdir.CreateCarrying(out, marker, p.capture(d.Capture, res))
	if err != nil {
		return nil, err
	}
	droppedURLs, clearedURLs, listed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	line := 0
	for i, r := range d.Requests {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if c.dropped[i] {
			droppedURLs[resource(r.URL)] = true
			if u := p.sw.str(r.URL); !listed[u] {
				listed[u] = true
				res.drops = append(res.drops, u)
			}
			continue
		}
		if c.cleared[i] {
			clearedURLs[resource(r.URL)] = true
		}
		n := r
		f := func(name, v string) string { return p.field(res, "requests.jsonl", []string{at(line), name}, v, false) }
		n.URL, n.From, n.Error = f("url", r.URL), f("from", r.From), f("error", r.Error)
		n.Reason, n.RawReason = p.rawField(res, "requests.jsonl", []string{at(line), "reason"}, r.Reason, r.RawReason)
		n.ReqHeaders, _ = p.headers(res, line, "reqHeaders", r.ReqHeaders, nil)
		n.RespHeaders, n.RawHeaders = p.headers(res, line, "respHeaders", r.RespHeaders, r.RawHeaders)
		if e.on {
			for k, h := range r.ReqHeaders {
				if conditional(h[0]) && e.has(h[1]) {
					n.ReqHeaders[k][1] = redaction(len(h[1]))
					res.redacted++
				}
			}
		}
		n.Body = nil
		drops, opaque, page := false, false, false
		var nb []byte
		var members []string
		if r.Body != nil {
			data, err := d.Body(r)
			if err != nil {
				return nil, err
			}
			var ob opened
			if nb, ob, err = p.sweptBody(res, c, i, r, data); err != nil {
				return nil, err
			}
			if page = !ob.opaque && !validJSON(ob.plain) && errorPage(r, len(ob.plain)); page {
				res.errorPages++
			}
			opaque = ob.opaque
			nb, drops, members = e.body(i, ob.opaque, ob.plain, nb)
			if nb = ob.out(data, nb); !bytes.Equal(nb, data) {
				setLength(n.RespHeaders, len(data), len(nb))
			}
		}
		if e.on {
			isETag := func(k int) bool {
				return strings.EqualFold(r.RespHeaders[k][0], "ETag") && (drops || e.has(r.RespHeaders[k][1]))
			}
			for k := range r.RespHeaders {
				if v := r.RespHeaders[k][1]; isETag(k) && !e.has(v) && entityTags(v) != nil {
					return nil, errUntagged
				}
			}
			hs, raw, any := withoutHeaders(n.RespHeaders, n.RawHeaders, isETag)
			n.RespHeaders, n.RawHeaders = hs, raw
			if (any || members != nil) && !res.tagged[n.URL] {
				res.tagged[n.URL] = true
				res.etags = append(res.etags, n.URL)
			}
		}
		if r.Body != nil {
			step("write", "")
			if n.Body, err = w.Body(r.Seq, n.RespHeaders, bytes.NewReader(nb)); err != nil {
				return nil, err
			}
			n.Body.Coding = r.Body.Coding // one of the format's words, which tells nothing of the unit
			res.opaque[n.Body.File], res.pages[n.Body.File] = opaque, page
		}
		if err := w.Add(n); err != nil {
			return nil, err
		}
		line++
	}
	of := func(u string, urls map[string]bool) bool { return urls[resource(u)] }
	line = 0
	err = d.EachLink(func(l capdir.Link) error {
		if of(l.From, droppedURLs) || of(l.Key, droppedURLs) || of(l.From, clearedURLs) &&
			(l.Pointer == "/Members" || strings.HasPrefix(l.Pointer, "/Members/")) {
			return nil
		}
		n := l
		f := func(name, v string, pointer bool) string {
			return p.field(res, "links.jsonl", []string{at(line), name}, v, pointer)
		}
		n.From, n.Key = f("from", l.From, false), f("key", l.Key, false)
		n.Pointer, n.Raw = f("pointer", l.Pointer, true), f("raw", l.Raw, false)
		line++
		return w.AddLink(n)
	})
	if err != nil {
		return nil, err
	}
	for k, pr := range d.Probes {
		pr.Target = p.field(res, "probes.jsonl", []string{at(k), "target"}, pr.Target, false)
		if err := w.AddProbe(pr); err != nil {
			return nil, err
		}
	}
	v := d.Volatile
	v.Resources = nil
	for _, r := range d.Volatile.Resources {
		if of(r.URL, droppedURLs) {
			continue
		}
		k := at(len(v.Resources))
		r.URL = p.field(res, "volatile.json", []string{"resources", k, "url"}, r.URL, false)
		// A reason is a word of the format's own vocabulary, so one equal to an original stays and is noted.
		res.note("volatile.json", []string{"resources", k, "reason"}, nil, p.sw.found(r.Reason, nil))
		r.Changes = slices.Clone(r.Changes)
		for i := range r.Changes {
			r.Changes[i].Pointer = p.field(res, "volatile.json", []string{"resources", k, "changes", at(i), "pointer"},
				r.Changes[i].Pointer, true)
		}
		v.Resources = append(v.Resources, r)
	}
	if err := w.Volatile(v); err != nil {
		return nil, err
	}
	return res, w.Close(p.capture(d.Capture, nil))
}
