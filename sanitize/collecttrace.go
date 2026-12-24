// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"encoding/base64"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
)

func basicCred(v string) (user, pw string, ok bool) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
	if !strings.EqualFold(scheme, "basic") {
		return "", "", false
	}
	d, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		return "", "", false
	}
	return strings.Cut(string(d), ":")
}

// note takes v as a secret of line k's request. Secrets count against the collector's bytes as originals do, each
// as at least minCharge bytes, which bounds their number too.
func (t *traceIn) note(c *collector, k int, v string) error {
	if v == "" || credential.Marked(v) {
		return nil
	}
	if key := (ownKey{k, v}); !t.owned[key] {
		t.owned[key] = true
		t.own[k] = append(t.own[k], v)
	}
	if t.all[v] {
		return nil
	}
	if c.bytes += max(len(v), minCharge); c.bytes > maxValueBytes {
		return errTooMany
	}
	t.all[v] = true
	switch {
	case strings.Trim(v, "0123456789") == "":
		t.forced = append(t.forced, v)
	case strong(v, c.vocab):
		c.secret(v)
	default:
		t.weak[v] = true
	}
	return nil
}

// minCharge is the least a secret counts against the collector's bytes: their cap over it is the cap on values.
const minCharge = maxValueBytes / maxValues

func account(c *collector, user string) error {
	if user == "" {
		return nil
	}
	return c.add(identity.Original{Class: identity.Account, Value: user})
}

// collectHeader takes a credential header's whole value as a secret, and each secret its form carries: a cookie's
// values, a scheme's credential, a Basic password. A challenge is read for its own secret parameters alone.
func collectHeader(c *collector, t *traceIn, k int, f trace.Field) error {
	name, v := string(f.Name), string(f.Value)
	if !secretHeader(c.set, name) {
		return c.header(name, v)
	}
	if credential.Marked(v) {
		return nil
	}
	// A cookie's value is redacted in its header; elsewhere only an echoed one is taken for an echo of it.
	cookie := strings.EqualFold(name, "Cookie") || strings.EqualFold(name, "Set-Cookie")
	for _, s := range append([]string{v}, credential.Secrets(name, v, c.set.CredentialHeaders())...) {
		if cookie && !echoed(s, c.vocab) {
			continue
		}
		if err := t.note(c, k, s); err != nil {
			return err
		}
	}
	if user, pw, ok := basicCred(v); ok {
		if err := t.note(c, k, pw); err != nil {
			return err
		}
		return account(c, user)
	}
	return nil
}

// member is the member name a JSON value stands under, past any array indexes.
func member(js rules.Leaf) string {
	for i := len(js.Names) - 1; i >= 0; i-- {
		if i >= len(js.Index) || !js.Index[i] {
			return js.Names[i]
		}
	}
	return ""
}

// credField says whether a member or a form field of a request's body is a credential's by its name: as an answer's member
// would be, or by a word that only a request's is read for.
func credField(name string) bool { return credential.Named(credential.Field, name) || credMember(name) }

// creds is a JSON request body with every value under a credential name, or paired with one, blanked, strings and
// numbers, in arrays too, as far as it reads as JSON: a body cut short is read up to its cut. With a collector, each
// string so blanked is noted as line k's secret, and each UserName collected as an account; a number is never a secret.
func (t *traceIn) creds(c *collector, k int, body []byte) ([]byte, error) {
	var spans []span
	var noted error
	told := t.attrs.told(body, false, true)
	_ = eachJSONString(body, func(js rules.Leaf) error {
		if noted != nil {
			return noted
		}
		noted = t.credAt(c, k, body, js, told[js.Start], &spans)
		return noted
	})
	if noted != nil {
		return nil, noted
	}
	return blanked(body, spans), nil
}

// credAt is creds for one string or number of body. An attribute a registry types Password is a credential's there, too.
func (t *traceIn) credAt(c *collector, k int, body []byte, js rules.Leaf, beside told, spans *[]span) error {
	if js.Name || len(js.Names) == 0 {
		return nil
	}
	name := member(js)
	v := string(body[js.Start:js.End])
	if !js.Number {
		v = rules.Unquote(body[js.Start:js.End])
	}
	switch {
	case credField(name), beside != 0:
		if credential.Marked(v) {
			return nil
		}
		*spans = append(*spans, span{js.Start, js.End, len(v)})
		switch {
		case c == nil || js.Number:
		case !credField(name) && beside != toldPair:
			return c.echoes(v)
		default:
			return t.note(c, k, v)
		}
	case c != nil && strings.EqualFold(name, "UserName") && !js.Number:
		return account(c, v)
	}
	return nil
}

// span is a string or number of a body, and the length its redaction keeps.
type span struct{ start, end, n int }

// blanked is data with each span, in order, replaced by a quoted redaction.
func blanked(data []byte, spans []span) []byte {
	out := make([]byte, 0, len(data))
	at := 0
	for _, s := range spans {
		out = append(out, data[at:s.start]...)
		out = strconv.AppendQuote(out, redaction(s.n))
		at = s.end
	}
	return append(out, data[at:]...)
}

// credService says whether a request's target, however written, is under the session or account service.
func credService(raw, templated string) bool {
	for _, p := range []string{raw, templated} {
		if i := strings.Index(p, "://"); i >= 0 {
			rest := p[i+3:]
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				p = rest[j:]
			}
		}
		if u, err := url.PathUnescape(p); err == nil {
			p = u
		}
		for strings.Contains(p, "//") {
			p = strings.ReplaceAll(p, "//", "/")
		}
		p = strings.ToLower(p)
		if strings.HasPrefix(p, "/redfish/v1/sessionservice") || strings.HasPrefix(p, "/redfish/v1/accountservice") {
			return true
		}
	}
	return false
}

// userName says whether a form field names an account.
func userName(name string) bool {
	return slices.Contains([]string{"username", "user", "login"}, strings.ToLower(name))
}

// maxFormParts bounds the parts of a multipart body read for credentials.
const maxFormParts = 64

// formCreds notes the credentials of a form or multipart request body of media type typ: each value under a
// credential name, and the strings a JSON part's credential names hold; a user name is collected as an account.
func (t *traceIn) formCreds(c *collector, k int, typ string, data []byte) error {
	media, params, err := mime.ParseMediaType(typ)
	if err != nil {
		return nil
	}
	field := func(name, v string) error {
		switch {
		case credField(name):
			return t.note(c, k, v)
		case userName(name):
			return account(c, v)
		}
		return nil
	}
	switch media {
	case "application/x-www-form-urlencoded":
		q, err := url.ParseQuery(string(data))
		if err != nil {
			return nil
		}
		for _, name := range slices.Sorted(maps.Keys(q)) {
			for _, v := range q[name] {
				if err := field(name, v); err != nil {
					return err
				}
			}
		}
	case "multipart/form-data", "multipart/mixed":
		boundary := params["boundary"]
		if boundary == "" {
			// A type that names no boundary leaves the first line's to read.
			first, _, _ := bytes.Cut(data, []byte("\r\n"))
			boundary = strings.TrimPrefix(string(first), "--")
		}
		mr := multipart.NewReader(bytes.NewReader(data), boundary)
		for range maxFormParts {
			p, err := mr.NextRawPart()
			if err != nil {
				return nil
			}
			v, err := io.ReadAll(io.LimitReader(p, int64(len(data))))
			if err != nil {
				return nil
			}
			if j, _ := cutBOM(v); validJSON(j) {
				if _, err := t.creds(c, k, j); err != nil {
					return err
				}
				continue
			}
			if err := field(p.FormName(), string(v)); err != nil {
				return err
			}
		}
	}
	return nil
}

// typeOf is a body's media type: its Content-Type header, else the type its line records.
func typeOf(hs []trace.Field, b *trace.Body) string {
	for _, h := range hs {
		if strings.EqualFold(string(h.Name), "Content-Type") {
			return string(h.Value)
		}
	}
	if b != nil {
		return string(b.Type)
	}
	return ""
}

// collectSide collects what one sidecar of line k holds, decoded as the capture's bodies are; one coded in a way
// that is not read, or past the budget, holds nothing that can be read, and one that is not text is read as its
// bytes.
func collectSide(c *collector, set *rules.Set, t *traceIn, k int, l *trace.Line, sd side) error {
	raw, err := t.load(sd.file)
	if err != nil {
		return err
	}
	ob := c.budget.open(t.idx[sd.file], fieldPairs(sd.headers), raw)
	if ob.opaque {
		return nil
	}
	data := ob.plain
	if sd.resp && sd.part == 0 && t.cleared[k] {
		data = emptyMembers(data)
	}
	switch {
	case validJSON(data) && !sd.resp:
		pre, err := t.creds(c, k, data)
		if err != nil {
			return err
		}
		return c.body(t.idx[sd.file], pre, set)
	case validJSON(data):
		if verbatimBody(string(l.RawPath), data) {
			return nil
		}
		return c.body(t.idx[sd.file], data, set)
	case !utf8.Valid(data):
		return c.field(string(data))
	}
	if !sd.resp {
		body := l.ReqBody
		if sd.part > 0 {
			body = nil
		}
		if err := t.formCreds(c, k, typeOf(sd.headers, body), data); err != nil {
			return err
		}
		if credService(string(l.RawPath), string(l.Path)) {
			return t.note(c, k, string(data))
		}
		pre, err := t.creds(c, k, data)
		if err != nil {
			return err
		}
		data = pre
	}
	return c.field(string(data))
}

// lineTexts are a line's text fields and its header lists, the request's first.
func lineTexts(l *trace.Line) ([]trace.Text, [][]trace.Field) {
	texts := []trace.Text{l.Method, l.RawPath, l.RawQuery, l.Path, l.RespHeaders.Location, l.RespHeaders.RetryAfter,
		l.ReqHeaders.ContentType, trace.Text(l.Label)}
	for _, p := range l.Query {
		texts = append(texts, p.Name)
		if p.Value != nil {
			texts = append(texts, *p.Value)
		}
	}
	lists := [][]trace.Field{l.ReqHeaderList, l.RespHeaderList, l.Trailers}
	for _, i := range l.Interim {
		lists = append(lists, i.Headers)
	}
	for _, b := range []*trace.Body{l.ReqBody, l.RespBody} {
		if b != nil {
			texts = append(texts, b.Type)
			for _, p := range b.Parts {
				lists = append(lists, p.Headers)
			}
		}
	}
	return texts, lists
}

// first is the first pass over the trace's sidecars, in reading order: it settles which coded ones are decoded, reads
// the attributes a registry answered types Password, and with dropLogs finds the log entries as a capture's are, by
// their answers' types. An entry's line is dropped, as is the line of an untyped answer a log entry collection names as
// a member, and a collection keeps no member.
func (t *traceIn) first(c *collector, dropLogs bool) error {
	members := map[string]bool{}
	var untyped []int
	for k, rec := range t.recs {
		if rec.Line == nil {
			continue
		}
		err := eachSide(rec.Line, func(sd side) error {
			raw, err := t.load(sd.file)
			if err != nil {
				return err
			}
			ob := c.budget.first(t.idx[sd.file], fieldPairs(sd.headers), raw)
			if !sd.resp || sd.part > 0 || ob.opaque {
				return nil
			}
			typ, _ := rules.TypeOf(ob.plain)
			err = c.learn(typ, "trace/"+sd.file, string(rec.Line.RawPath), ob.plain)
			if err != nil || !dropLogs || !validJSON(ob.plain) {
				return err
			}
			switch typ {
			case typeEntry:
				t.dropped[k] = true
			case typeEntries:
				t.cleared[k] = true
				return eachJSONString(ob.plain, entryLeaf(members, ob.plain))
			case "":
				untyped = append(untyped, k)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	c.budget.settled()
	for _, k := range untyped {
		if members[resource(string(t.recs[k].Line.RawPath))] {
			t.dropped[k] = true
		}
	}
	return nil
}

func collectTrace(c *collector, set *rules.Set, t *traceIn, dropLogs bool) error {
	t.weak, t.own, t.owned, t.all = map[string]bool{}, map[int][]string{}, map[ownKey]bool{}, map[string]bool{}
	t.dropped, t.cleared, t.attrs = map[int]bool{}, map[int]bool{}, c.attrIndex
	if err := t.first(c, dropLogs); err != nil {
		return err
	}
	if err := c.host(t.header.Upstream); err != nil {
		return err
	}
	for _, s := range []string{t.header.Label, t.header.Proxy} {
		if err := c.field(s); err != nil {
			return err
		}
	}
	for k, rec := range t.recs {
		if rec.Role != "" {
			if err := c.field(rec.Role); err != nil {
				return err
			}
			continue
		}
		l := rec.Line
		if l == nil || t.dropped[k] {
			continue
		}
		texts, lists := lineTexts(l)
		for _, s := range texts {
			if err := c.field(string(s)); err != nil {
				return err
			}
		}
		for _, hs := range lists {
			for _, f := range hs {
				if err := collectHeader(c, t, k, f); err != nil {
					return err
				}
			}
		}
		if err := eachSide(l, func(sd side) error { return collectSide(c, set, t, k, l, sd) }); err != nil {
			return err
		}
	}
	for _, v := range t.forced {
		if err := c.add(identity.Original{Class: identity.Secret, Value: v}); err != nil {
			return err
		}
	}
	return c.addSecrets()
}

// secretsWin drops every original of another class that equals a secret, so a value that is both is only a secret,
// swept everywhere as a strong one is, even where the path shield or a held value would keep a secret out. A line
// of a carried map so dropped is left out of the map's check and of the map written.
func secretsWin(c *collector, t *traceIn) error {
	secret := maps.Clone(t.all)
	for _, v := range c.secrets {
		secret[v] = true
	}
	both := map[string]bool{}
	keep := c.list[:0]
	moved := make(map[int]int, len(c.list))
	for i, o := range c.list {
		if o.Class != identity.Secret && secret[o.Value] {
			both[o.Value] = true
			continue
		}
		moved[i] = len(keep)
		keep = append(keep, o)
	}
	c.list = keep
	for i, at := range c.carriedAt {
		if to, ok := moved[at]; ok {
			c.carriedAt[i] = to
		} else {
			c.carriedAt[i] = -1
		}
	}
	var swept []string
	for _, v := range slices.Sorted(maps.Keys(secret)) {
		if !both[v] && !strong(v, c.vocab) {
			continue
		}
		if err := c.add(identity.Original{Class: identity.Secret, Value: v}); err != nil {
			return err
		}
		if strong(v, c.vocab) {
			swept = append(swept, v)
		}
	}
	t.strong = notations(swept)
	weak := make([]string, 0, len(t.weak))
	for _, v := range slices.Sorted(maps.Keys(t.weak)) {
		if !both[v] {
			weak = append(weak, v)
		}
	}
	t.held = newMatcher(weak, false)
	return nil
}
