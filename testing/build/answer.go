// SPDX-License-Identifier: BSD-3-Clause

package build

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/roost/errobj"
)

// Response is one answer: its status, its headers in wire order, and its body.
type Response struct {
	Status  int
	Headers [][2]string
	Body    []byte
}

// Draws are the seeded values an answer draws: a number, and hex digits, of a field of a path.
type Draws interface {
	Draw(p, field string) int
	Hex(p, field string, digits int) string
}

// Head is the head of a resource's 200 as its controller writes it, in its order, dated at.
func (t *Tree) Head(p string, body []byte, at time.Time, d Draws) [][2]string {
	r := t.res[p]
	if r == nil {
		// A path a plant moved: the head of no controller.
		return [][2]string{{"Content-Length", strconv.Itoa(len(body))}}
	}
	ctl := t.m.Styles[r.Style]
	ct := cmp.Or(r.ContentType, ctl.ContentType)
	values := map[string]string{"${allow}": r.Allow, "${length}": strconv.Itoa(len(body)), "${type}": ct,
		"${link}": describedBy(body), "${date}": at.Format(http.TimeFormat),
		"${skewed}": at.Add(-t.skew(r.Style, d)).Format(http.TimeFormat)}
	if e := ctl.ETag; e != nil {
		values["${etag}"] = e.Quote(t.etag(p, body, e, d))
	}
	return roost.Fill(ctl.Headers, values, r.HeaderTags)
}

// etag is the ETag of an answer to p with body: the one its body carries, fixed when it was written; a hash of what
// is sent when the body carries none; or drawn from the seed when the controller draws it or the body is not JSON.
func (t *Tree) etag(p string, body []byte, e *roost.ETag, d Draws) string {
	r := t.res[p]
	switch {
	case e.Seeded || r.Obj == nil:
		return e.Cased(d.Hex(p, "ETag", e.Digits))
	case e.InBody:
		return r.ETag
	}
	return e.Digest(p, body)
}

// skew is how far the Date of style runs behind.
func (t *Tree) skew(style string, d Draws) time.Duration {
	s := t.m.Styles[style].Skew
	if s == nil {
		return 0
	}
	n := time.Duration(s.Behind)
	if spread := int(time.Duration(s.Spread) / time.Second); spread > 0 {
		n += time.Duration(d.Draw("relay", "skew")%spread) * time.Second
	}
	return n
}

// Dated is the headers of an answer to p with their Date at, behind by the skew of p's style.
func (t *Tree) Dated(p string, headers [][2]string, at time.Time, d Draws) [][2]string {
	out := slices.Clone(headers)
	if r := t.res[p]; r != nil {
		at = at.Add(-t.skew(r.Style, d))
	}
	for i, h := range out {
		if strings.EqualFold(h[0], "Date") {
			out[i][1] = at.Format(http.TimeFormat)
			break
		}
	}
	return out
}

// Error is an answer in the error form kind, with body, dated at.
func (t *Tree) Error(kind string, status int, body []byte, at time.Time) Response {
	f := t.m.Errors[kind]
	values := map[string]string{"${length}": strconv.Itoa(len(body)), "${type}": f.ContentType,
		"${date}": at.Format(http.TimeFormat)}
	return Response{Status: status, Headers: roost.Fill(f.Headers, values, nil), Body: body}
}

// answer is a machine's answer to a request for path, dated at.
func (t *Tree) answer(a *roost.Answer, path string, at time.Time) (Response, error) {
	body := []byte(a.Body)
	if a.Error != nil {
		var err error
		if body, err = t.errorObject(a.Error, path); err != nil {
			return Response{}, err
		}
	}
	r := t.Error(a.Form, a.Status, body, at)
	for i, h := range a.First {
		r.Headers = slices.Insert(r.Headers, i, [2]string{h[0], h[1]})
	}
	return r, nil
}

// errorObject is the machine's error object for a code and a Base registry message; ${path} in an argument is the path asked
// for.
func (t *Tree) errorObject(e *roost.ErrorObject, path string) ([]byte, error) {
	b, err := errobj.Of(t.m, e, path)
	switch {
	case errors.Is(err, errobj.ErrNoCode):
		return nil, errors.New("build: an error with no code or message")
	case errors.Is(err, errobj.ErrNoMessage):
		return nil, errors.New("build: an error naming no Base registry message")
	}
	return b, err
}

// Refused is the answer to a request for path with no good credentials, if the machine gives one.
func (t *Tree) Refused(path string, at time.Time) (Response, bool, error) {
	if t.m.Answers.Unauthorized == nil {
		return Response{}, false, nil
	}
	r, err := t.answer(t.m.Answers.Unauthorized, path, at)
	return r, true, err
}

// Missing is the answer for a path the BMC does not have, if the machine gives one.
func (t *Tree) Missing(path string, at time.Time) (Response, bool) {
	for _, m := range t.m.Answers.Missing {
		if strings.HasPrefix(path, m.Under) {
			body := []byte(t.m.Errors[m.Form].Body)
			return t.Error(m.Form, http.StatusNotFound, body, at), true
		}
	}
	return Response{}, false
}

// Request is what a reply answers: the resource asked for, the query, and the If-None-Match sent, if one was.
type Request struct {
	Target, Query, IfNoneMatch string
	Conditional                bool
}

// Reply answers a query to a resource as the BMC does where the resource as it stands is not the answer: a $select
// or $expand it serves, a $top it refuses, only, and a conditional read; files are the bodies as served now. It
// reports false when the resource as it stands is the answer.
func (t *Tree) Reply(q Request, files map[string][]byte, crawled Response, at time.Time, d Draws) (Response, bool,
	error) {
	a, target, query := t.m.Answers, q.Target, q.Query
	switch {
	case strings.HasPrefix(query, "$select=") && len(a.Select) > 0:
		var v map[string]json.RawMessage
		_ = json.Unmarshal(files[target], &v) // every body in the tree is the builder's own JSON
		sel := roost.Object{}
		for _, k := range a.Select {
			if raw, ok := v[k]; ok {
				var s string
				_ = json.Unmarshal(raw, &s)
				sel = append(sel, roost.Member{Name: k, Value: s})
			}
		}
		var enc roost.AnswerStyle
		if r := t.res[target]; r != nil && t.m.Styles[r.Style].Encoding == "sorted" {
			enc.Encoding = "sorted"
		}
		body := roost.Encode(sel, enc)
		return Response{Status: http.StatusOK, Body: body, Headers: t.Head(target, body, at, d)}, true, nil
	case strings.HasPrefix(query, "$top=") && a.Top != nil:
		r, err := t.answer(a.Top, target, at)
		return r, true, err
	case query == "only" && a.Only:
		crawled.Headers = t.Dated(target, crawled.Headers, at, d)
		return crawled, true, nil
	case strings.HasPrefix(query, "$expand=.($levels=") && a.Expand:
		levels, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(query, "$expand=.($levels="), ")"))
		if err != nil {
			return Response{}, false, nil
		}
		body := Expand(files, files[target], levels)
		return Response{Status: http.StatusOK, Body: body, Headers: t.Head(target, body, at, d)}, true, nil
	case query == "" && a.NotModified != nil && slices.Contains(a.NotModified.Paths, target):
		etag, _ := first(crawled.Headers, "ETag")
		if q.Conditional && q.IfNoneMatch == etag {
			return t.Error(a.NotModified.Form, http.StatusNotModified, []byte{}, at), true, nil
		}
	}
	return Response{}, false, nil
}

// first is the value of the first header named name, matched without case, and whether there is one.
func first(headers [][2]string, name string) (string, bool) {
	i := slices.IndexFunc(headers, func(h [2]string) bool { return strings.EqualFold(h[0], name) })
	if i < 0 {
		return "", false
	}
	return headers[i][1], true
}

// Expand is body with each reference outside a Links object replaced, levels deep, by the body in files it names,
// expanded in turn. Bytes are spliced, never re-encoded, so each inlined body is the one files hold.
func Expand(files map[string][]byte, body []byte, levels int) []byte {
	if levels > 0 {
		var r map[string]string
		if json.Unmarshal(body, &r) == nil && len(r) == 1 && r["@odata.id"] != "" {
			if target, ok := files[r["@odata.id"]]; ok {
				return Expand(files, target, levels-1)
			}
		}
	}
	if len(body) == 0 || body[0] != '{' && body[0] != '[' {
		return body
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	_, _ = dec.ReadToken() // the opening brace or bracket checked above
	var out []byte
	done := 0
	for dec.PeekKind() != '}' && dec.PeekKind() != ']' {
		name := ""
		if body[0] == '{' {
			tok, err := dec.ReadToken()
			if err != nil {
				return body
			}
			name = tok.String()
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return body
		}
		if name == "Links" {
			continue
		}
		end := int(dec.InputOffset())
		start := end - len(raw)
		if inner := Expand(files, slices.Clone(raw), levels); !bytes.Equal(inner, raw) {
			out = append(append(out, body[done:start]...), inner...)
			done = end
		}
	}
	return append(out, body[done:]...)
}
