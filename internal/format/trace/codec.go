// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// rule is a refusal: its kind, and the rule broken in a fixed vocabulary, never the bytes.
type rule struct {
	kind error
	what string
}

func (r *rule) Error() string { return r.kind.Error() + ": " + r.what }

func (r *rule) Unwrap() error { return r.kind }

func bad(what string) error { return &rule{ErrMalformed, what} }

func over(what string) error { return &rule{ErrOver, what} }

func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func (t Text) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(t)) {
		return jsonString(string(t)), nil
	}
	return []byte(`{"base64":"` + base64.StdEncoding.EncodeToString([]byte(t)) + `"}`), nil
}

func (t *Text) UnmarshalJSON(b []byte) error {
	switch {
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = Text(s)
	case len(b) > 0 && b[0] == '{':
		var o struct {
			Base64 string `json:"base64"`
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&o); err != nil {
			return err
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(o.Base64)
		if err != nil || utf8.Valid(raw) {
			return bad("text")
		}
		*t = Text(raw)
	default:
		return bad("text")
	}
	return nil
}

func marshalTexts(ts ...Text) ([]byte, error) {
	out := []byte{'['}
	for i, t := range ts {
		if i > 0 {
			out = append(out, ',')
		}
		b, _ := t.MarshalJSON()
		out = append(out, b...)
	}
	return append(out, ']'), nil
}

func (f Field) MarshalJSON() ([]byte, error) { return marshalTexts(f.Name, f.Value) }

func (f *Field) UnmarshalJSON(b []byte) error {
	var ts []Text
	if err := json.Unmarshal(b, &ts); err != nil || len(ts) != 2 {
		return bad("header field")
	}
	f.Name, f.Value = ts[0], ts[1]
	return nil
}

func (p Param) MarshalJSON() ([]byte, error) {
	if p.Value == nil {
		return marshalTexts(p.Name)
	}
	return marshalTexts(p.Name, *p.Value)
}

func (p *Param) UnmarshalJSON(b []byte) error {
	var ts []Text
	if err := json.Unmarshal(b, &ts); err != nil || len(ts) < 1 || len(ts) > 2 {
		return bad("query parameter")
	}
	p.Name, p.Value = ts[0], nil
	if len(ts) == 2 {
		p.Value = &ts[1]
	}
	return nil
}

var failures = []string{Refused, Reset, Timeout, TLS, TLSPin, Malformed, RefusedPolicy, RefusedRelay, RefusedAuthLimit,
	RefusedRequest}

func (s Status) valid() bool {
	if s.Failure != "" {
		return s.Code == 0 && slices.Contains(failures, s.Failure)
	}
	return s.Code >= 100 && s.Code <= 999
}

func (s Status) MarshalJSON() ([]byte, error) {
	if !s.valid() {
		return nil, bad("status")
	}
	if s.Failure != "" {
		return jsonString(s.Failure), nil
	}
	return strconv.AppendInt(nil, int64(s.Code), 10), nil
}

func (s *Status) UnmarshalJSON(b []byte) error {
	*s = Status{}
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &s.Failure)
	}
	n, err := strconv.Atoi(string(b))
	if err != nil {
		return bad("status")
	}
	s.Code = n
	return nil
}

// encode is the one form a value is written in: compact, in field order, with nothing escaped that JSON does
// not require, and a newline after it.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, bad("not encodable")
	}
	return b.Bytes(), nil
}

// decode reads exactly one value from b into v, refusing keys v does not have and anything after it.
func decode(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return bad("not valid")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("data after the value")
	}
	return nil
}

func isHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

func canonical(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0 && strconv.Itoa(n) == s
}

// sidecarName splits bodies/<seq>.<side>, or bodies/<seq>.<side>.<n> for a part.
func sidecarName(name string) (seq int, side string, part int, ok bool) {
	rest, found := strings.CutPrefix(name, "bodies/")
	if !found {
		return 0, "", 0, false
	}
	f := strings.Split(rest, ".")
	if len(f) < 2 || len(f) > 3 || (f[1] != "req" && f[1] != "resp") {
		return 0, "", 0, false
	}
	if seq, ok = canonical(f[0]); !ok {
		return 0, "", 0, false
	}
	if len(f) == 3 {
		if part, ok = canonical(f[2]); !ok {
			return 0, "", 0, false
		}
	}
	return seq, f[1], part, true
}

func plain(ss ...string) bool {
	for _, s := range ss {
		if !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

func validHeader(h Header) error {
	switch {
	case h.Format != Format:
		return bad("format")
	case h.Mode != "local" && h.Mode != "service":
		return bad("mode")
	case h.DownstreamSHA256 != "" && !isHash(h.DownstreamSHA256):
		return bad("fingerprint")
	case h.Intent != "" && h.Intent != "read-only" && h.Intent != "write":
		return bad("intent")
	case !plain(h.Proxy, h.Label, h.Upstream):
		return bad("text")
	case h.Start.IsZero():
		return bad("start")
	}
	if z := h.Sanitized; z != nil {
		if z.Sanitizer == "" || !printable(z.Sanitizer) || !isHash(z.Output) || !isHash(z.Report) || len(z.Rules) > MaxRuleFiles {
			return bad("stamp")
		}
		for _, r := range z.Rules {
			if r.Name == "" || !printable(r.Name) || r.Version < 0 || !isHash(r.SHA256) {
				return bad("stamp")
			}
		}
	}
	return nil
}

func encodeHeader(h Header) ([]byte, error) {
	if err := validHeader(h); err != nil {
		return nil, err
	}
	h.Start = h.Start.UTC()
	return encode(h)
}

func parseHeader(b []byte) (Header, error) {
	var h Header
	if err := decode(b, &h); err != nil {
		return h, err
	}
	enc, err := encodeHeader(h)
	if err != nil {
		return h, err
	}
	if !bytes.Equal(enc[:len(enc)-1], b) {
		return h, bad("not as written")
	}
	return h, nil
}

func validBody(b *Body, seq int, side string) error {
	file := "bodies/" + strconv.Itoa(seq) + "." + side
	switch {
	case b.Len < 0 || b.Stored < 0:
		return bad("length")
	case !isHash(b.SHA256):
		return bad("hash")
	case len(b.Parts) > MaxParts:
		return over("parts")
	}
	switch b.Reason {
	case "":
		none := b.File == "" && b.Len == 0 && b.Stored == 0 && !b.Truncated
		if !none && (b.File != file || b.Stored > b.Len || b.Truncated != (b.Stored < b.Len)) {
			return bad("stored")
		}
	case ReasonUpload, ReasonSize, ReasonError:
		if b.File != "" || b.Stored != 0 || b.Truncated {
			return bad("not stored")
		}
	default:
		return bad("reason")
	}
	for _, p := range b.Parts {
		if len(p.Headers) > MaxFields {
			return over("part headers")
		}
		if p.Len < 0 || !isHash(p.SHA256) {
			return bad("part")
		}
		switch {
		case p.File != "" && p.Reason == "":
			s, sd, n, ok := sidecarName(p.File)
			if !ok || s != seq || sd != side || n == 0 || n > MaxParts {
				return bad("part file")
			}
		case p.File == "" && (p.Reason == ReasonUpload || p.Reason == ReasonSize):
		default:
			return bad("part stored")
		}
	}
	return nil
}

func validLine(l Line) error {
	switch {
	case l.Seq < 1 || l.Conn < 0 || l.ReqBytes < 0 || l.RespBytes < 0 || l.AbsIDs < 0 || l.Rewrites < 0 || l.TaskOf < 0:
		return bad("count")
	case !(l.T >= 0 && l.TTFBMs >= 0 && l.DurMs >= 0 && l.ProxyMs >= 0):
		return bad("time")
	case !slices.Contains([]string{"none", "basic", "session"}, l.Auth):
		return bad("auth")
	case !plain(l.Label):
		return bad("text")
	case l.Origin != "" && l.Origin != OriginProxy:
		return bad("origin")
	case !l.Status.valid():
		return bad("status")
	case len(l.ReqHeaderList) > MaxFields || len(l.RespHeaderList) > MaxFields || len(l.Trailers) > MaxFields:
		return over("header list")
	case len(l.Query) > MaxParams:
		return over("query")
	case len(l.Interim) > MaxInterim:
		return over("interim")
	}
	for _, i := range l.Interim {
		if i.Status < 100 || i.Status > 199 {
			return bad("interim status")
		}
		if len(i.Headers) > MaxFields {
			return over("interim headers")
		}
	}
	if l.ReqBody != nil {
		if err := validBody(l.ReqBody, l.Seq, "req"); err != nil {
			return err
		}
	}
	if l.RespBody != nil {
		return validBody(l.RespBody, l.Seq, "resp")
	}
	return nil
}

// normal gives every list a line must write an empty value, not null, without touching what l shares.
func normal(l Line) Line {
	if l.Query == nil {
		l.Query = []Param{}
	}
	if l.ReqHeaderList == nil {
		l.ReqHeaderList = []Field{}
	}
	if l.RespHeaderList == nil {
		l.RespHeaderList = []Field{}
	}
	l.Interim = slices.Clone(l.Interim)
	for i := range l.Interim {
		if l.Interim[i].Headers == nil {
			l.Interim[i].Headers = []Field{}
		}
	}
	for _, b := range []**Body{&l.ReqBody, &l.RespBody} {
		if *b == nil {
			continue
		}
		c := **b
		c.Parts = slices.Clone(c.Parts)
		for i := range c.Parts {
			if c.Parts[i].Headers == nil {
				c.Parts[i].Headers = []Field{}
			}
		}
		*b = &c
	}
	return l
}

func encodeLine(l Line) ([]byte, error) {
	if err := validLine(l); err != nil {
		return nil, err
	}
	enc, err := encode(normal(l))
	if err != nil {
		return nil, err
	}
	if len(enc) > MaxLine {
		return nil, over("line")
	}
	return enc, nil
}

// listsWithin says whether every array in the JSON of b holds at most most elements, nested at most
// maxNesting deep, so a list over its cap is refused before its elements are made.
func listsWithin(b []byte, most int) bool {
	const maxNesting = 16
	// open holds, for each container open, the commas seen in it if it is an array, else -1.
	open := make([]int, 0, maxNesting)
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			if len(open) == maxNesting {
				return false
			}
			commas := 0
			if c == '{' {
				commas = -1
			}
			open = append(open, commas)
		case c == ']' || c == '}':
			open = open[:max(0, len(open)-1)]
		case c == ',' && len(open) > 0:
			if top := &open[len(open)-1]; *top >= 0 {
				if *top++; *top >= most {
					return false
				}
			}
		}
	}
	return true
}

func parseLine(b []byte) (Line, error) {
	var l Line
	if !listsWithin(b, max(MaxFields, MaxParams)) {
		return l, over("list")
	}
	if err := decode(b, &l); err != nil {
		return l, err
	}
	enc, err := encodeLine(l)
	if err != nil {
		return l, err
	}
	if !bytes.Equal(enc[:len(enc)-1], b) {
		return l, bad("not as written")
	}
	return l, nil
}

func lineErr(n int, err error) error { return fmt.Errorf("line %d: %w", n, err) }

// record is the form of every line after the header that is not a request's: exactly one field is set.
type record struct {
	Role *string `json:"role,omitempty"`
	Gap  *Gap    `json:"gap,omitempty"`
	Stop *Stop   `json:"stop,omitempty"`
}

func validRole(s string) error {
	if len(s) < 1 || len(s) > MaxRole || !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return bad("role")
	}
	return nil
}

func validRecord(r record) error {
	kinds := 0
	for _, set := range []bool{r.Role != nil, r.Gap != nil, r.Stop != nil} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return bad("record kind")
	}
	switch {
	case r.Role != nil:
		return validRole(*r.Role)
	case r.Gap != nil:
		g := *r.Gap
		if g.Lost < 1 || !(g.From >= 0 && g.To >= g.From) {
			return bad("gap")
		}
	default:
		s := *r.Stop
		if len(s.Cut) > MaxCut {
			return over("cut")
		}
		if !(s.T >= 0) || s.CutMore < 0 || (s.CutMore > 0 && len(s.Cut) < MaxCut) {
			return bad("stop")
		}
		seen := make(map[int]bool, len(s.Cut))
		for _, n := range s.Cut {
			if n < 1 || seen[n] {
				return bad("cut")
			}
			seen[n] = true
		}
	}
	return nil
}

func encodeRecord(r record) ([]byte, error) {
	if err := validRecord(r); err != nil {
		return nil, err
	}
	if r.Stop != nil && r.Stop.Cut == nil {
		s := *r.Stop
		s.Cut = []int{}
		r.Stop = &s
	}
	return encode(r)
}

func parseRecord(b []byte) (record, error) {
	var r record
	if !listsWithin(b, MaxCut) {
		return r, over("list")
	}
	if err := decode(b, &r); err != nil {
		return r, err
	}
	enc, err := encodeRecord(r)
	if err != nil {
		return r, err
	}
	if !bytes.Equal(enc[:len(enc)-1], b) {
		return r, bad("not as written")
	}
	return r, nil
}

// ValidRole says whether s is a role the trace can record.
func ValidRole(s string) bool { return validRole(s) == nil }

// printable says whether s is valid text with no control character, as the names a stamp holds are.
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// HeaderLine is the line the writer writes for h, its newline included.
func HeaderLine(h Header) ([]byte, error) { return encodeHeader(h) }
