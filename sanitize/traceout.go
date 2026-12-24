// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
)

const zeroSum = "0000000000000000000000000000000000000000000000000000000000000000"

// ownMatcher matches the secrets of line k's request in each notation the sweep knows; nil when it has none.
func (t *traceIn) ownMatcher(k int) *matcher { return notations(t.own[k]) }

// notations matches each of values in each notation the sweep knows; nil for none.
func notations(values []string) *matcher {
	var pats []string
	seen := map[string]bool{}
	for _, v := range values {
		forms, err := identity.Notations(identity.Secret, v)
		if err != nil {
			forms = []string{v}
		}
		for _, f := range forms {
			if f != "" && !seen[f] {
				seen[f] = true
				pats = append(pats, f)
			}
		}
	}
	if len(pats) == 0 {
		return nil
	}
	return newMatcher(pats, false)
}

// markers are the spans of the redactions s holds, which nothing is matched inside.
func markers(s string) [][2]int {
	var out [][2]int
	for at := 0; ; {
		i := strings.Index(s[at:], "<redacted:")
		if i < 0 {
			return out
		}
		i += at
		if n := credential.MarkedAt(s[i:]); n > 0 {
			out = append(out, [2]int{i, i + n})
			at = i + n
			continue
		}
		at = i + 1
	}
}

// blankOwn is s with each match of m redacted, in one pass from the start, the longest match at each offset taken
// and nothing matched again inside it or inside a redaction s already holds; ASCII case aside.
func blankOwn(m *matcher, s string) string {
	if m == nil || s == "" {
		return s
	}
	var hits [][2]int
	m.each(s, false, func(at, n, _ int) bool {
		hits = append(hits, [2]int{at, at + n})
		return false
	})
	if len(hits) == 0 {
		return s
	}
	slices.Reverse(hits)
	marks := markers(s)
	var b strings.Builder
	last := 0
	for _, h := range hits {
		if h[0] < last || overlaps(marks, h[0], h[1]) {
			continue
		}
		b.WriteString(s[last:h[0]])
		b.WriteString(redaction(h[1] - h[0]))
		last = h[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// blank is s with every strong secret, and each of own's, redacted wherever it stands.
func (t *traceIn) blank(own *matcher, s string) string { return blankOwn(own, blankOwn(t.strong, s)) }

// holds says whether s holds a weak secret.
func (t *traceIn) holds(s string) bool {
	if t.held == nil || s == "" {
		return false
	}
	found := false
	t.held.each(s, false, func(int, int, int) bool {
		found = true
		return false
	})
	return found
}

func sweepFields(p *plan, w *written, t *traceIn, c *collector, file string, fs []trace.Field, own *matcher) []trace.Field {
	if fs == nil {
		return nil
	}
	out := make([]trace.Field, len(fs))
	for i, f := range fs {
		out[i].Name = f.Name
		w.note(file, []string{"headers", strconv.Itoa(i), "0"}, nil, p.sw.found(string(f.Name), nil))
		v := string(f.Value)
		switch {
		case credential.Marked(v):
			out[i].Value = f.Value
		case secretHeader(c.set, string(f.Name)), t.all[v]:
			out[i].Value = trace.Text(redaction(len(v)))
			w.redacted++
		default:
			out[i].Value = trace.Text(t.blank(own, p.field(w, file, nil, v, false)))
		}
	}
	return out
}

func setFieldLength(fs []trace.Field, was, now int64) {
	for i, f := range fs {
		// A length written with a sign or leading zeros counts as the number it reads as.
		if n, err := strconv.ParseInt(string(f.Value), 10, 64); strings.EqualFold(string(f.Name), "Content-Length") &&
			err == nil && n == was {
			fs[i].Value = trace.Text(strconv.FormatInt(now, 10))
		}
	}
}

// settle blanks a body's secrets once the sweep is done: any one where it is a whole JSON string or number, and
// those own matches anywhere, member names and numbers included; another echo of a weak secret is listed for
// review. A body that is not text is matched, and listed, as its bytes.
func (t *traceIn) settle(w *written, file string, data []byte, own *matcher) []byte {
	if own == nil && t.strong == nil && len(t.all) == 0 {
		return data
	}
	if validJSON(data) {
		out, _, err := rewriteStrings(data, nil, nil, func(v string, path []string, index []bool, _ int, num bool) string {
			r := v
			switch {
			case t.all[v]:
				r = redaction(len(v))
			default:
				r = t.blank(own, v)
			}
			switch {
			case r != v && num:
				return `"` + r + `"`
			case r == v && !num && t.holds(v):
				w.words = append(w.words, placeRef{file, slices.Clone(path), slices.Clone(index)})
			}
			return r
		}, func(v string, _ []string, _ []bool) string { return t.blank(own, v) })
		if err == nil {
			return out
		}
	}
	s := t.blank(own, string(data))
	if t.holds(s) {
		w.words = append(w.words, placeRef{file: file})
	}
	return []byte(s)
}

// sweepSide is one sidecar of line k swept, coded again as it was read; a body coded in a way that is not read,
// or past the budget, is written as it was. A body that is not text is swept as its bytes, as a capture's is.
func sweepSide(p *plan, w *written, c *collector, t *traceIn, k int, l *trace.Line, sd side, own *matcher) ([]byte, error) {
	raw, err := t.load(sd.file)
	if err != nil {
		return nil, err
	}
	name := "trace/" + sd.file
	ob := c.budget.open(t.idx[sd.file], fieldPairs(sd.headers), raw)
	if ob.opaque {
		w.opaque[name] = true
		return raw, nil
	}
	data := ob.plain
	if sd.resp && sd.part == 0 && t.cleared[k] {
		data = emptyMembers(data)
	}
	var out []byte
	switch {
	case validJSON(data):
		if !sd.resp {
			if data, err = t.creds(nil, k, data); err != nil {
				return nil, err
			}
		}
		// An answer served where registries and schemas are is one, whose prose is swept as prose.
		registry := sd.resp && verbatimURL(string(l.RawPath))
		if out, _, err = p.sweepJSON(w, p.set, name, data, false, registry, c.placed[t.idx[sd.file]],
			c.passwords[t.idx[sd.file]]); err != nil {
			return nil, err
		}
	case !sd.resp && credService(string(l.RawPath), string(l.Path)):
		out = []byte(redaction(len(data)))
	default:
		if !sd.resp {
			if data, err = t.creds(nil, k, data); err != nil {
				return nil, err
			}
		}
		out = []byte(p.field(w, name, nil, string(data), false))
		if sd.resp && errorPageOf(l.Status.Code, fieldPairs(sd.headers), len(data)) {
			w.pages[name] = true
			w.errorPages++
		}
	}
	return ob.out(raw, t.settle(w, name, out, own)), nil
}

func writeTraceOut(p *plan, w *written, c *collector, t *traceIn, out string) error {
	const tf = "trace/trace.jsonl"
	h := t.header
	// An input's stamp is another run's; this run stamps its own output only once it is clean.
	h.Sanitized = nil
	h.Upstream = p.field(w, tf, nil, h.Upstream, false)
	h.Label = p.field(w, tf, nil, h.Label, false)
	h.Proxy = p.field(w, tf, nil, h.Proxy, false)
	tw, err := trace.Create(out, h, 1<<40)
	if err != nil {
		return err
	}
	defer tw.Close()
	// Pseudonyms and redactions may be longer than what they stand for, so the output is held to twice what its
	// input was read under, as its read-back reads it, with room past that for the records a limit keeps back.
	tw.Limit(trace.Limits{Lines: 2*t.lim.Lines + 4, Bytes: 2*t.lim.Bytes + 1<<20, Cost: 2 * t.lim.Cost})
	if err := marker.Replace(filepath.Join(out, marker.Name), marker.Sanitize, trace.Format, h.Start); err != nil {
		return err
	}
	listed := map[string]bool{}
	n := 1 // the header is the output's first record, as its scan counts them
	for k, rec := range t.recs {
		if rec.Line != nil && t.dropped[k] {
			if u := p.sw.str(pathOf(string(rec.Line.RawPath))); !listed[u] {
				listed[u] = true
				w.drops = append(w.drops, u)
			}
			continue
		}
		n++
		// A weak secret is blanked whole and in its own answer; an echo of it in another record is listed for review.
		at := placeRef{file: tf, path: []string{strconv.Itoa(n)}}
		switch {
		case rec.Gap != nil:
			err = tw.Gap(*rec.Gap)
		case rec.Stop != nil:
			err = tw.Stop(*rec.Stop)
		case rec.Line == nil:
			role := p.field(w, tf, nil, rec.Role, false)
			if t.holds(role) {
				w.words = append(w.words, at)
			}
			err = tw.Role(role)
		default:
			err = writeTraceLine(p, w, c, t, tw, k, *rec.Line, at)
		}
		if errors.Is(err, trace.ErrOver) {
			return errTraceLimit
		}
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// redactQuery is a query with every value redacted but the Redfish parameters', as the proxy records a query, and
// every bare token but theirs; bare are the tokens redacted.
func redactQuery(w *written, q string) (out string, bare map[string]bool) {
	parts := strings.Split(q, "&")
	for i, part := range parts {
		name, v, ok := strings.Cut(part, "=")
		switch {
		case part == "" || credential.Marked(v) || redfishParam(name):
			continue
		case !ok:
			if bare == nil {
				bare = map[string]bool{}
			}
			bare[part] = true
			parts[i] = redaction(len(part))
		case v == "":
			continue
		default:
			parts[i] = name + "=" + redaction(len(v))
		}
		w.redacted++
	}
	return strings.Join(parts, "&"), bare
}

// redfishParam says whether a query parameter's name, as written or escaped, is a Redfish one.
func redfishParam(name string) bool {
	if n, err := url.QueryUnescape(name); err == nil {
		name = n
	}
	return trace.RedfishParam(name)
}

func writeTraceLine(p *plan, w *written, c *collector, t *traceIn, tw *trace.Writer, k int, l trace.Line, at placeRef) error {
	const tf = "trace/trace.jsonl"
	orig := l
	own := t.ownMatcher(k)
	sw := func(s trace.Text) trace.Text { return trace.Text(p.field(w, tf, nil, string(s), false)) }
	answer := func(s trace.Text) trace.Text { return trace.Text(t.blank(own, string(sw(s)))) }
	l.Label = string(sw(trace.Text(l.Label)))
	query, bare := redactQuery(w, string(l.RawQuery))
	l.Method, l.Path, l.RawQuery = sw(l.Method), sw(l.Path), sw(trace.Text(query))
	if path, q, ok := strings.Cut(string(l.RawPath), "?"); ok {
		q, _ = redactQuery(w, q)
		l.RawPath = sw(trace.Text(path + "?" + q))
	} else {
		l.RawPath = sw(l.RawPath)
	}
	q := make([]trace.Param, len(l.Query))
	for i, pr := range l.Query {
		q[i] = trace.Param{Name: sw(pr.Name)}
		switch {
		case pr.Value == nil && bare[string(pr.Name)]:
			q[i].Name = trace.Text(redaction(len(pr.Name)))
			w.redacted++
		case pr.Value == nil:
		case redfishParam(string(pr.Name)):
			v := sw(*pr.Value)
			q[i].Value = &v
		default:
			v := trace.Text(redaction(len(*pr.Value)))
			q[i].Value = &v
			w.redacted++
		}
	}
	l.Query = q
	l.ReqHeaderList = sweepFields(p, w, t, c, tf, l.ReqHeaderList, nil)
	l.RespHeaderList = sweepFields(p, w, t, c, tf, l.RespHeaderList, own)
	l.Trailers = sweepFields(p, w, t, c, tf, l.Trailers, own)
	in := make([]trace.Interim, len(l.Interim))
	for i, x := range l.Interim {
		in[i] = trace.Interim{Status: x.Status, Headers: sweepFields(p, w, t, c, tf, x.Headers, own)}
	}
	if l.Interim != nil {
		l.Interim = in
	}
	l.ReqHeaders.ContentType = sw(l.ReqHeaders.ContentType)
	l.RespHeaders.Location, l.RespHeaders.RetryAfter = answer(l.RespHeaders.Location), answer(l.RespHeaders.RetryAfter)
	for s, bp := range []**trace.Body{&l.ReqBody, &l.RespBody} {
		if *bp == nil {
			continue
		}
		b := **bp
		var echo *matcher // an answer's part may echo its request's secrets, as its headers may
		if s == 1 {
			echo = own
		}
		parts := make([]trace.Part, len(b.Parts))
		for i, pt := range b.Parts {
			pt.Headers = sweepFields(p, w, t, c, tf, pt.Headers, echo)
			pt.SHA256 = zeroSum
			parts[i] = pt
		}
		if b.Parts != nil {
			b.Parts = parts
		}
		if b.Reason != "" {
			b.SHA256 = zeroSum
		}
		b.Type = sw(b.Type)
		if s == 1 {
			b.Type = answer(b.Type)
		}
		*bp = &b
	}
	err := eachSide(&orig, func(sd side) error {
		data, err := sweepSide(p, w, c, t, k, &orig, sd, own)
		if err != nil {
			return err
		}
		nb, err := tw.Put(sd.file, data)
		if err != nil {
			return err
		}
		if sd.part > 0 {
			body := l.ReqBody
			if sd.resp {
				body = l.RespBody
			}
			body.Parts[sd.part-1].Len, body.Parts[sd.part-1].SHA256 = nb.Len, nb.SHA256
			return nil
		}
		b, hs, n := l.ReqBody, l.ReqHeaderList, &l.ReqBytes
		if sd.resp {
			b, hs, n = l.RespBody, l.RespHeaderList, &l.RespBytes
		}
		delta := nb.Len - b.Stored
		setFieldLength(hs, b.Len, b.Len+delta)
		*n += delta
		if b.Truncated {
			b.Len, b.Stored, b.SHA256 = b.Len+delta, nb.Len, zeroSum
		} else {
			b.Len, b.Stored, b.SHA256 = nb.Len, nb.Stored, nb.SHA256
		}
		return nil
	})
	if err != nil {
		return err
	}
	texts, lists := lineTexts(&l)
	for _, hs := range lists {
		for _, f := range hs {
			texts = append(texts, f.Value)
		}
	}
	if slices.ContainsFunc(texts, func(s trace.Text) bool { return t.holds(string(s)) }) {
		w.words = append(w.words, at)
	}
	return tw.Add(l)
}
