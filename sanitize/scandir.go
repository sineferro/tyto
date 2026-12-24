// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

// scanTree is the residual scan of the capture directory at dir, opened as at names under lim. set gives the
// properties that hold no identifier; deny and waivers are the run's.
func scanTree(dir string, lim limits, at string, set *rules.Set, deny []string, waivers []Waiver,
	opts scanOptions) (*scanResult, error) {
	d, done, err := openDir(dir, lim, at)
	if err != nil {
		return nil, err
	}
	defer done()
	opts.most = capdir.BodyLimit(d.Capture, lim.body)
	return scanDir(d, set, deny, waivers, opts)
}

// scanDir is scanTree of a capture directory open, on disk or in memory.
func scanDir(d *capdir.Dir, set *rules.Set, deny []string, waivers []Waiver, opts scanOptions) (*scanResult, error) {
	s, err := newScanner(opts, deny)
	if err != nil {
		return nil, err
	}
	body := func(r capdir.Request) ([]byte, error) {
		if int64(r.Body.Len) > opts.most {
			return nil, capdir.ErrLimit
		}
		return d.Body(r)
	}
	bodies := map[string]bool{}
	for i, r := range d.Requests {
		if r.Body == nil || bodies[r.Body.File] {
			continue
		}
		bodies[r.Body.File] = true
		raw, err := body(r)
		if err != nil {
			return nil, err
		}
		ob := s.budget.first(i, r.RespHeaders, raw)
		data := ob.plain
		json := validJSON(data)
		var leaves []func(rules.Leaf) error
		typ, _ := rules.TypeOf(data)
		if json && !ob.opaque {
			leaves = append(leaves, s.guards.leaf(typ, data), oemLeaf(s.oem, data))
		}
		if !ob.opaque {
			if err := s.learn(typ, r.Body.File, r.URL, data); err != nil {
				return nil, err
			}
		}
		if s.opts.live == nil && !verbatimURL(r.URL) {
			if json && !ob.opaque {
				leaves = append(leaves, liveLeaf(s.live, data))
			} else {
				noteLive(s.live, string(data), false)
			}
		}
		if strings.Contains(string(data), "BEGIN CERTIFICATE") {
			s.collectPrints(string(data))
			if json {
				leaves = append(leaves, func(js rules.Leaf) error {
					if !js.Number {
						s.collectPrints(rules.Unquote(data[js.Start:js.End]))
					}
					return nil
				})
			}
		}
		if len(leaves) > 0 {
			_ = eachJSONString(data, leaves...)
		}
	}
	s.budget.settled()
	if s.opts.live != nil {
		s.live = s.opts.live
	} else if err := liveFields(s.live, d); err != nil {
		return nil, err
	}
	marshal := func(v any) ([]byte, error) { return json.Marshal(v, jsontext.AllowInvalidUTF8(true)) }
	one := func(file string, v any) error {
		data, err := marshal(v)
		if err != nil {
			return err
		}
		return (&jsonScan{s: s, file: file}).run(data)
	}
	lines := func(file string, n int, at func(i int) any) error {
		for i := range n {
			data, err := marshal(at(i))
			if err != nil {
				return err
			}
			if err := (&jsonScan{s: s, file: file, prefix: []string{strconv.Itoa(i)}}).run(data); err != nil {
				return err
			}
		}
		return nil
	}
	if err := one("capture.json", d.Capture); err != nil {
		return nil, err
	}
	if err := lines("requests.jsonl", len(d.Requests), func(i int) any { return d.Requests[i] }); err != nil {
		return nil, err
	}
	n := 0
	err = d.EachLink(func(l capdir.Link) error {
		data, err := marshal(l)
		if err != nil {
			return err
		}
		n++
		return (&jsonScan{s: s, file: "links.jsonl", prefix: []string{strconv.Itoa(n - 1)}}).run(data)
	})
	if err != nil {
		return nil, err
	}
	if err := lines("probes.jsonl", len(d.Probes), func(i int) any { return d.Probes[i] }); err != nil {
		return nil, err
	}
	if err := one("volatile.json", d.Volatile); err != nil {
		return nil, err
	}
	done := map[string]bool{}
	for i, r := range d.Requests {
		if r.Body == nil || done[r.Body.File] {
			continue
		}
		done[r.Body.File] = true
		data, err := body(r)
		if err != nil {
			return nil, err
		}
		ob := s.budget.open(i, r.RespHeaders, data)
		if err := s.scanBody(r.Body.File, r.URL, r.Status, r.RespHeaders, ob, set, true); err != nil {
			return nil, err
		}
	}
	return s.done(waivers)
}

// scanBody scans one body of an output, decoded as read, in a capture directory or a trace alike: resp says it is an
// answer, to a request for url with status and headers. One left coded is noticed and not read. One that is not JSON
// is swept as text, or as its bytes, and noticed unless it is a small error page. A JSON one is read for embedded
// JSON; a registry served as one that is not JSON to its end, one served outside the registries, or a body naming its
// JSON Schema outside the schemas, is noticed.
// set is the rules of a capture's body, whose keep and review rules exempt what they name, and whose schemas and
// registries, served where they are, are read as verbatim documents; a trace's body, read with none, has nothing
// exempt, but it is read for credentials by the scanner's creds as a capture's body is by set.
func (s *scanner) scanBody(file, url string, status int, headers [][2]string, ob opened, set *rules.Set, resp bool) error {
	if unread, err := s.coded(file, ob, s.opts.opaque[file]); err != nil || unread {
		return err
	}
	data := ob.plain
	verb := set != nil && resp && verbatimURL(url)
	if !validJSON(data) {
		// A page the input read as none was swept with the notice the input gives it.
		page := resp && errorPageOf(status, headers, len(data)) && (s.opts.pages == nil || s.opts.pages[file])
		if !verb && len(data) > 0 && !page {
			note := "the body is not JSON: swept as text"
			if !utf8.Valid(data) {
				note = "the body is not text: swept as its bytes"
			}
			if err := s.notice(file, "not-json", note); err != nil {
				return err
			}
		}
		if verb && registryPath(url) && len(data) > 0 && status < 400 {
			if err := s.notice(file, "registry", "the registry could not be read to its end: an attribute it types "+
				"Password may be unknown"); err != nil {
				return err
			}
		}
		return s.text(where{file: file}, string(data), textOpts{shapes: true, path: verb, raw: verb})
	}
	verbatim := set != nil && resp && verbatimBody(url, data)
	if verbatim && pinned(data) {
		return nil
	}
	if resp && misplacedRegistry(url, data) && !s.guards.linked[normalLink(url)] {
		if err := s.notice(file, "registry",
			"the body is a registry served outside the registries: sanitized as a resource"); err != nil {
			return err
		}
	}
	if resp && misplacedSchema(url, data) {
		if err := s.notice(file, "schema",
			"the body names its JSON Schema but is served outside the schemas: sanitized as a resource"); err != nil {
			return err
		}
	}
	// A verbatim JSON document is written as read, a trace's too, so a shape in a pseudonym's form there is an original.
	raw := resp && verbatimBody(url, data)
	j := &jsonScan{s: s, file: file, body: true, verbatim: verbatim, registry: verb, raw: raw, request: !resp}
	switch {
	case set != nil:
		j.set = set.For(url, s.oem)
		j.cred = j.set
		_, j.bios = s.attrFiles[file]
	case s.opts.creds != nil:
		j.cred = s.opts.creds.For(url, s.oem)
	}
	return j.run(data)
}

// noteLive adds the shapes of one string to live.
func noteLive(live map[string]bool, v string, path bool) {
	for _, m := range scan.Matched(v, path) {
		live[shapeKey(m)] = true
	}
}

// liveShapes adds to live the shapes of a body that is not served where registries and schemas are.
func liveShapes(live map[string]bool, url string, data []byte, json bool) error {
	switch {
	case verbatimURL(url):
	case json:
		return eachJSONString(data, liveLeaf(live, data))
	default:
		noteLive(live, string(data), false)
	}
	return nil
}

// liveLeaf adds to live the shapes of each string of a JSON body.
func liveLeaf(live map[string]bool, data []byte) func(rules.Leaf) error {
	return func(js rules.Leaf) error {
		if !js.Number {
			v := rules.Unquote(data[js.Start:js.End])
			noteLive(live, v, strings.HasPrefix(v, "/"))
		}
		return nil
	}
}

// liveFields adds to live the shapes of the fields the format holds outside the bodies.
func liveFields(live map[string]bool, d *capdir.Dir) error {
	for _, v := range []string{d.Capture.Target, d.Capture.TLS.Subject, d.Capture.TLS.Issuer} {
		noteLive(live, v, false)
	}
	for _, r := range d.Requests {
		noteLive(live, r.URL, true)
		noteLive(live, r.From, true)
		for _, hs := range [][][2]string{r.ReqHeaders, r.RespHeaders} {
			for _, h := range hs {
				noteLive(live, h[1], false)
			}
		}
	}
	for _, p := range d.Probes {
		noteLive(live, p.Target, true)
	}
	for _, r := range d.Volatile.Resources {
		noteLive(live, r.URL, true)
	}
	return d.EachLink(func(l capdir.Link) error {
		for _, v := range []string{l.From, l.Raw, l.Key, l.Pointer} {
			noteLive(live, v, true)
		}
		return nil
	})
}

// newScanner is a scanner for a run's options and denylist.
func newScanner(opts scanOptions, deny []string) (*scanner, error) {
	vocab, err := rules.Shipped()
	if err != nil {
		return nil, err
	}
	props, err := rules.ShippedProperties()
	if err != nil {
		return nil, err
	}
	s := &scanner{opts: opts, vocab: vocab, props: props, prints: map[string]bool{}, live: map[string]bool{},
		oem: map[string]bool{}, seen: map[rawKey]bool{}, guards: newGuards(), budget: newBudget(),
		attrIndex: newAttrIndex()}
	if len(deny) > 0 {
		words := make([]string, len(deny))
		for i, w := range deny {
			words[i], _ = fold(w)
		}
		s.deny = newMatcher(words, false)
	}
	return s, nil
}

// classedNote is a kept secret's context: the rules that classed it, as their files write them, which a reviewer
// needs to tell why it stood and which are no data.
func classedNote(by []rules.Origin) string {
	if len(by) == 0 {
		return hidden + " classed by no rule"
	}
	var parts []string
	for i, o := range by {
		if i == maxClassedBy {
			parts = append(parts, "and more")
			break
		}
		p := o.File + "/" + o.Property
		if o.Suffix {
			p += " suffix"
		}
		if o.Type != "" {
			p += " on " + o.Type
		}
		parts = append(parts, p)
	}
	return hidden + " classed by " + strings.Join(parts, ", ")
}

// moreNote is the context of the kept finding that counts the places of one original past the most found each as
// its own.
const moreNote = "and more places of the same original, counted in this finding"

// done adds the originals the output keeps and the places of its words, and tells the findings' places apart.
func (s *scanner) done(waivers []Waiver) (*scanResult, error) {
	for _, k := range s.opts.kept {
		from := len(s.raw)
		note := hidden
		if k.class == string(identity.Secret) {
			note = classedNote(k.by)
		}
		if k.more {
			note = moreNote
		}
		if err := s.add(k.file, k.path, k.index, k.offset, k.length, keptPrefix+k.class, kindKept, note); err != nil {
			return nil, err
		}
		// An original in a member name is the finding's own match, which never shows, though the name is listed.
		if k.name && len(s.raw) > from && len(s.raw[from].shown) > 0 {
			s.raw[from].shown[len(s.raw[from].shown)-1] = hidden
		}
	}
	for _, p := range s.opts.words {
		at, _, shown := s.place(p.file, p.path, p.index)
		s.review = append(s.review, reviewEntry{at, pointerOf(shown)})
	}
	findings, used := s.result(waivers)
	return &scanResult{findings: findings, used: used, review: s.review}, nil
}
