// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/x509"
	"encoding/json"
	"encoding/json/jsontext"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
)

type swap struct{ from, to string }

type original struct {
	name  string
	froms []string
}

type planned struct {
	value     Value
	notations []string
	// distinct holds each notation's text once, so one string is one position for it.
	distinct  []string
	originals []original
}

type plan struct {
	values       []planned
	swaps        []swap
	edits        []Edit
	target, note string
	login        string
	tls          capdir.TLSFacts
	exchanges    []Exchange
}

func newPlan(p *Plant) (*plan, error) {
	pl := &plan{edits: p.Edits, target: p.Target, note: p.Note, login: p.Login, exchanges: p.Exchanges}
	owner := map[string]int{}
	for i, v := range p.Values {
		if _, err := identity.Parse(string(v.Class)); err != nil {
			return nil, err
		}
		// A PEM block is made of lines; it cannot reach a path or a header, whose values hold none.
		if !utf8.ValidString(v.Value) || strings.ContainsFunc(v.Value, func(r rune) bool {
			return (r < ' ' || r == 0x7f) && (!v.Class.Multiline() || r != '\r' && r != '\n')
		}) {
			return nil, fmt.Errorf("fixtures: value %q is not UTF-8 or holds a control byte", v.Value)
		}
		notations, err := identity.Notations(v.Class, v.Value)
		if err != nil {
			return nil, err
		}
		pv := planned{value: v, notations: notations}
		for _, n := range notations {
			if !slices.Contains(pv.distinct, n) {
				pv.distinct = append(pv.distinct, n)
			}
		}
		for _, name := range v.Replaces {
			if !utf8.ValidString(name) {
				return nil, fmt.Errorf("fixtures: original %q of %q is not UTF-8", name, v.Value)
			}
			from, err := identity.Notations(v.Class, name)
			if err != nil {
				return nil, fmt.Errorf("fixtures: original of %q: %w", v.Value, err)
			}
			o := original{name: name}
			for j, f := range from {
				if other, ok := owner[f]; ok && other != i {
					return nil, fmt.Errorf("fixtures: %q and %q share the original %q", p.Values[other].Value, v.Value, f)
				}
				owner[f] = i
				o.froms = append(o.froms, f)
				pl.swaps = append(pl.swaps, swap{f, notations[j]})
			}
			pv.originals = append(pv.originals, o)
		}
		pl.values = append(pl.values, pv)
	}
	if err := pl.checkNesting(); err != nil {
		return nil, err
	}
	for _, e := range p.Edits {
		switch e := e.(type) {
		case Set, Add:
		case Header:
			if err := checkHeader(e); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("fixtures: unknown edit %T", e)
		}
	}
	for _, x := range p.Exchanges {
		for _, h := range slices.Concat(x.Headers, x.RespHeaders) {
			if err := checkHeader(Header{Path: x.Target, Name: h[0], Values: []string{h[1]}}); err != nil {
				return nil, err
			}
		}
	}
	if p.Leaf == "" {
		return pl, nil
	}
	notations, err := identity.Notations(identity.Cert, p.Leaf)
	if err != nil {
		return nil, err
	}
	// Notations has decoded and parsed it already.
	block, _ := pem.Decode([]byte(p.Leaf))
	cert, _ := x509.ParseCertificate(block.Bytes)
	pl.tls = capdir.TLSFacts{LeafSHA256: notations[2], Subject: cert.Subject.String(), Issuer: cert.Issuer.String()}
	return pl, nil
}

// checkNesting refuses a notation inside another value's, which a search could not tell apart.
// A freetext or a secret is made of other values, so it may hold them.
func (pl *plan) checkNesting() error {
	for i, inner := range pl.values {
		for j, outer := range pl.values {
			if i == j || outer.value.Class.Composite() {
				continue
			}
			for _, a := range inner.notations {
				for _, b := range outer.notations {
					if strings.Contains(strings.ToLower(b), strings.ToLower(a)) {
						return fmt.Errorf("fixtures: %q is inside %q", a, b)
					}
				}
			}
		}
	}
	return nil
}

// checkHeader refuses what one of the two forms could not write as given, and the header whose
// value the builder computes.
func checkHeader(h Header) error {
	const tchar = "!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	if h.Name == "" || strings.ContainsFunc(h.Name, func(r rune) bool { return !strings.ContainsRune(tchar, r) }) {
		return fmt.Errorf("fixtures: header name %q is not a token", h.Name)
	}
	if strings.EqualFold(h.Name, "Content-Length") {
		return fmt.Errorf("fixtures: %s: the builder sets Content-Length", h.Path)
	}
	for _, v := range h.Values {
		if !utf8.ValidString(v) || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("fixtures: header %s value %q is not UTF-8 or holds a line break", h.Name, v)
		}
		if readBack(v) != v {
			return fmt.Errorf("fixtures: header %s value %q is not what a client reads back", h.Name, v)
		}
	}
	return nil
}

// readBack is a header value as the tools read it off the wire, which drops the whitespace around it; empty
// when they cannot read it.
func readBack(v string) string {
	req, err := wire.ReadRequest(bufio.NewReader(strings.NewReader("GET / HTTP/1.1\r\nX:" + v + "\r\n\r\n")))
	if err != nil || len(req.Headers) != 1 {
		return ""
	}
	return req.Headers[0].Value
}

var lenient = []jsontext.Options{jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)}

type decoded struct {
	start, end int64
	text       string
	pointer    string
	key        bool
}

// decodedStrings tolerates a repeated name and bad UTF-8, which decodes to U+FFFD, as the unplanted
// build does.
func decodedStrings(doc []byte) []decoded {
	var out []decoded
	dec := jsontext.NewDecoder(bytes.NewReader(doc), lenient...)
	for {
		before := dec.InputOffset()
		tok, err := dec.ReadToken()
		if err != nil {
			return out
		}
		if tok.Kind() != '"' {
			continue
		}
		// Only whitespace, a colon or a comma stands between one token and the next string.
		start := before + int64(bytes.IndexByte(doc[before:], '"'))
		kind, n := dec.StackIndex(dec.StackDepth())
		out = append(out, decoded{start, dec.InputOffset(), tok.String(), string(dec.StackPointer()), kind == '{' && n%2 == 1})
	}
}

func searched(files map[string][]byte) []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(files)) {
		out = append(out, p)
		if !json.Valid(files[p]) {
			out = append(out, string(files[p]))
			continue
		}
		for _, s := range decodedStrings(files[p]) {
			out = append(out, s.text)
		}
	}
	return out
}

func (pl *plan) checkUnheld(texts []string, where string) error {
	lower := make([]string, len(texts))
	for i, t := range texts {
		lower[i] = strings.ToLower(t)
	}
	for _, pv := range pl.values {
		for _, n := range pv.distinct {
			n := strings.ToLower(n)
			if slices.ContainsFunc(lower, func(t string) bool { return strings.Contains(t, n) }) {
				return fmt.Errorf("fixtures: %s already holds %q", where, n)
			}
		}
	}
	return nil
}

func (pl *plan) checkMockup(files map[string][]byte) error {
	texts := searched(files)
	if err := pl.checkUnheld(texts, "the mockup"); err != nil {
		return err
	}
	for _, pv := range pl.values {
		for _, o := range pv.originals {
			found := slices.ContainsFunc(texts, func(t string) bool {
				return slices.ContainsFunc(o.froms, func(f string) bool { return len(occurrences(t, f)) > 0 })
			})
			if !found {
				return fmt.Errorf("fixtures: the mockup does not hold %q as a token", o.name)
			}
		}
	}
	return nil
}

// apply makes b's files, headers and capture facts what the plan describes. It checks the mockup
// first, since edits and substitution would hide what it held.
func (pl *plan) apply(b *builder) error {
	if err := pl.checkMockup(b.files); err != nil {
		return err
	}
	files := maps.Clone(b.files)
	var headers []Header
	for _, e := range pl.edits {
		var err error
		switch e := e.(type) {
		case Set:
			err = change(files, e.Path, func(doc []byte) ([]byte, error) { return set(doc, e.Pointer, e.JSON) })
		case Add:
			err = change(files, e.Path, func(doc []byte) ([]byte, error) { return add(doc, e.Pointer, e.Member, e.JSON) })
		case Header:
			if _, ok := files[e.Path]; !ok {
				err = fmt.Errorf("fixtures: the mockup has no resource %s", e.Path)
			}
			headers = append(headers, e)
		}
		if err != nil {
			return err
		}
	}
	b.files = map[string][]byte{}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		to := replace(p, pl.swaps)
		if _, dup := b.files[to]; dup {
			return fmt.Errorf("fixtures: two resources become %s", to)
		}
		b.files[to] = pl.substitute(files[p])
	}
	for _, h := range headers {
		h.Path = replace(h.Path, pl.swaps)
		h.Name = replace(h.Name, pl.swaps)
		h.Values = slices.Clone(h.Values)
		for i, v := range h.Values {
			h.Values[i] = replace(v, pl.swaps)
		}
		if err := checkHeader(h); err != nil {
			return err
		}
		b.headers = append(b.headers, h)
	}
	for _, pv := range pl.values {
		b.planted = append(b.planted, pv.value.Value)
	}
	b.capture.Target = cmp.Or(pl.target, b.capture.Target)
	b.capture.Note, b.capture.TLS = pl.note, pl.tls
	return nil
}

// substitute replaces in each decoded string of a JSON body, re-encoding only those it changes,
// so every other byte stays the mockup's.
func (pl *plan) substitute(body []byte) []byte {
	if !json.Valid(body) {
		return []byte(replace(string(body), pl.swaps))
	}
	var out []byte
	at := int64(0)
	for _, s := range decodedStrings(body) {
		if r := replace(s.text, pl.swaps); r != s.text {
			// A decoded string is valid UTF-8, and so is every planted notation.
			quoted, _ := jsontext.AppendQuote(nil, r)
			out = append(append(out, body[at:s.start]...), quoted...)
			at = s.end
		}
	}
	return append(out, body[at:]...)
}

func givenHeaders(headers [][2]string, h Header) [][2]string {
	given := make([][2]string, len(h.Values))
	for i, v := range h.Values {
		given[i] = [2]string{h.Name, v}
	}
	at := slices.IndexFunc(headers, func(o [2]string) bool { return strings.EqualFold(o[0], h.Name) })
	if at < 0 {
		return append(headers, given...)
	}
	out := append(slices.Clone(headers[:at]), given...)
	for _, o := range headers[at+1:] {
		if !strings.EqualFold(o[0], h.Name) {
			out = append(out, o)
		}
	}
	return out
}

func inToken(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '.' || b == '_'
}

func occurrences(t, s string) []int {
	var at []int
	for from := 0; ; {
		i := strings.Index(t[from:], s)
		if i < 0 {
			return at
		}
		i += from
		if (i == 0 || !inToken(t[i-1])) && (i+len(s) == len(t) || !inToken(t[i+len(s)])) {
			at = append(at, i)
		}
		from = i + 1
	}
}

// replace makes every swap in one pass, so the result does not depend on the swaps' order and
// what one puts in is never matched by another.
func replace(t string, swaps []swap) string {
	type hit struct {
		start, end int
		to         string
	}
	var hits []hit
	for _, w := range swaps {
		for _, i := range occurrences(t, w.from) {
			hits = append(hits, hit{i, i + len(w.from), w.to})
		}
	}
	if len(hits) == 0 {
		return t
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.end-b.start, a.end-a.start), cmp.Compare(a.start, b.start))
	})
	taken := make([]bool, len(t))
	var kept []hit
	for _, h := range hits {
		if !slices.Contains(taken[h.start:h.end], true) {
			kept = append(kept, h)
			for i := h.start; i < h.end; i++ {
				taken[i] = true
			}
		}
	}
	slices.SortFunc(kept, func(a, b hit) int { return cmp.Compare(a.start, b.start) })
	var out strings.Builder
	at := 0
	for _, h := range kept {
		out.WriteString(t[at:h.start])
		out.WriteString(h.to)
		at = h.end
	}
	out.WriteString(t[at:])
	return out.String()
}

func change(files map[string][]byte, path string, edit func([]byte) ([]byte, error)) error {
	body, ok := files[path]
	if !ok {
		return fmt.Errorf("fixtures: the mockup has no resource %s", path)
	}
	changed, err := edit(body)
	if err == nil {
		files[path] = changed
	}
	return err
}

func locate(doc []byte, pointer string) (start, end int64, err error) {
	dec := jsontext.NewDecoder(bytes.NewReader(doc), lenient...)
	if pointer != "" {
		steps, ok := strings.CutPrefix(pointer, "/")
		if !ok {
			return 0, 0, fmt.Errorf("fixtures: pointer %q does not start with a slash", pointer)
		}
		for _, step := range strings.Split(steps, "/") {
			if err := enter(dec, redfish.Unescape(step)); err != nil {
				return 0, 0, fmt.Errorf("fixtures: pointer %q: %w", pointer, err)
			}
		}
	}
	v, err := dec.ReadValue()
	if err != nil {
		return 0, 0, fmt.Errorf("fixtures: pointer %q: %w", pointer, err)
	}
	end = dec.InputOffset()
	return end - int64(len(v)), end, nil
}

func enter(dec *jsontext.Decoder, step string) error {
	switch dec.PeekKind() {
	case '{':
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		for dec.PeekKind() == '"' {
			name, err := dec.ReadToken()
			if err != nil {
				return err
			}
			if name.String() == step {
				return nil
			}
			if err := dec.SkipValue(); err != nil {
				return err
			}
		}
	case '[':
		i, err := strconv.Atoi(step)
		if err != nil || strconv.Itoa(i) != step {
			break
		}
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		for n := 0; dec.PeekKind() != ']' && dec.PeekKind() != 0; n++ {
			if n == i {
				return nil
			}
			if err := dec.SkipValue(); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("no %q", step)
}

func validText(js string) error {
	if !jsontext.Value(js).IsValid(jsontext.AllowDuplicateNames(true)) {
		return fmt.Errorf("fixtures: %q is not JSON in valid UTF-8", js)
	}
	return nil
}

func set(doc []byte, pointer, js string) ([]byte, error) {
	if err := validText(js); err != nil {
		return nil, err
	}
	start, end, err := locate(doc, pointer)
	if err != nil {
		return nil, err
	}
	return slices.Concat(doc[:start], []byte(js), doc[end:]), nil
}

func add(doc []byte, pointer, member, js string) ([]byte, error) {
	if err := validText(js); err != nil {
		return nil, err
	}
	name, err := jsontext.AppendQuote(nil, member)
	if err != nil {
		return nil, fmt.Errorf("fixtures: member %q: %w", member, err)
	}
	start, end, err := locate(doc, pointer)
	if err != nil {
		return nil, err
	}
	if doc[start] != '{' {
		return nil, fmt.Errorf("fixtures: the value at %q is not an object", pointer)
	}
	if _, _, err := locate(doc, pointer+redfish.Pointer(member)); err == nil {
		return nil, fmt.Errorf("fixtures: the object at %q has %q", pointer, member)
	}
	inserted := slices.Concat(name, []byte(": "), []byte(js))
	if rest := bytes.TrimLeft(doc[start+1:end], " \t\r\n"); rest[0] != '}' {
		inserted = append(inserted, ',')
	}
	return slices.Concat(doc[:start+1], inserted, doc[start+1:]), nil
}

type held struct {
	file, pointer, text string
	line                int
	key                 bool
}

func jsonStrings(data []byte, file string, line int, prefix string) []held {
	var out []held
	for _, s := range decodedStrings(data) {
		out = append(out, held{file, prefix + s.pointer, s.text, line, s.key})
	}
	return out
}

func jsonLines(data []byte, file string) []held {
	var out []held
	n := 0
	for l := range bytes.Lines(data) {
		n++
		out = append(out, jsonStrings(l, file, n, "")...)
	}
	return out
}

func bodyStrings(body []byte, file string) []held {
	if json.Valid(body) {
		return jsonStrings(body, file, 0, "")
	}
	var out []held
	n := 0
	for l := range strings.Lines(string(body)) {
		n++
		out = append(out, held{file: file, text: l, line: n})
	}
	return out
}

func recordStrings(records []answerer.Record) []held {
	var out []held
	for i, r := range records {
		line := i + 1
		out = append(out, held{pointer: "/path", text: r.Path, line: line})
		for j, h := range r.Headers {
			at := "/headers/" + strconv.Itoa(j)
			out = append(out, held{pointer: at + "/0", text: h.Name, line: line},
				held{pointer: at + "/1", text: h.Value, line: line})
		}
		switch {
		case json.Valid(r.Body):
			out = append(out, jsonStrings(r.Body, "", line, "/body")...)
		case len(r.Body) > 0:
			out = append(out, held{pointer: "/body", text: string(r.Body), line: line})
		}
	}
	return out
}

// dirStrings reads the directory back rather than trusting what was handed to its writer, so the
// manifest describes the files as written.
func dirStrings(dir string) ([]held, error) {
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	capture, err := read("capture.json")
	if err != nil {
		return nil, err
	}
	requests, err := read("requests.jsonl")
	if err != nil {
		return nil, err
	}
	out := append(jsonStrings(capture, "capture.json", 0, ""), jsonLines(requests, "requests.jsonl")...)
	for _, r := range d.Requests {
		if r.Body == nil {
			continue
		}
		body, err := d.Body(r)
		if err != nil {
			return nil, err
		}
		out = append(out, bodyStrings(body, r.Body.File)...)
	}
	links, err := read("links.jsonl")
	if err != nil {
		return nil, err
	}
	out = append(out, jsonLines(links, "links.jsonl")...)
	probes, err := read("probes.jsonl")
	if err != nil {
		return nil, err
	}
	out = append(out, jsonLines(probes, "probes.jsonl")...)
	volatile, err := read("volatile.json")
	if err != nil {
		return nil, err
	}
	return append(out, jsonStrings(volatile, "volatile.json", 0, "")...), nil
}

// manifest refuses a value that lands nowhere, which no test of the output could find.
func (pl *plan) manifest(strs []held, mayAbsent bool) (Manifest, error) {
	var m Manifest
	for _, pv := range pl.values {
		e := Entry{Class: pv.value.Class, Value: pv.value.Value, Notations: pv.notations}
		for _, s := range strs {
			for _, n := range pv.distinct {
				if strings.Contains(s.text, n) {
					p := Position{File: s.file, Line: s.line, Pointer: s.pointer, Key: s.key, Notation: n}
					e.Positions = append(e.Positions, p)
				}
			}
		}
		if len(e.Positions) == 0 && !mayAbsent {
			return nil, fmt.Errorf("fixtures: %q lands nowhere in the output", pv.value.Value)
		}
		m = append(m, e)
	}
	return m, nil
}
