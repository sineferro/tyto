// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/platform/answerer"
)

// Served is a resource of an expanded machine as its controller answers a read of it: its body as the controller writes
// it, and the digits of the ETag the body carries, when its controller puts one there.
type Served struct {
	Path, Style, Allow, ContentType string
	HeaderTags                      []string
	Obj                             Object // nil for a text
	ETag                            string
	Body                            []byte
}

// Serve is each resource of the machine, as its controller answers a read of it.
func (x *Expanded) Serve() []Served {
	out := make([]Served, 0, len(x.Resources))
	for _, r := range x.Resources {
		s := Served{Path: r.Path, Style: r.Style, Allow: r.Allow, ContentType: r.ContentType, HeaderTags: r.HeaderTags}
		if r.Text != "" {
			s.Body = []byte(r.Text)
			out = append(out, s)
			continue
		}
		ctl := x.Styles[r.Style]
		obj := r.Object()
		if e := ctl.ETag; e != nil && !e.Seeded && e.InBody {
			s.ETag = e.Digest(r.Path, Encode(obj, AnswerStyle{}))
			obj = append(slices.Clip(obj), Member{Name: "@odata.etag", Value: e.Quote(s.ETag)})
		}
		s.Obj, s.Body = obj, Encode(obj, ctl)
		out = append(out, s)
	}
	return out
}

// Records are the answers of the machine to reading it, as records hold them, in the order Serve gives: each
// resource a 200 with the headers Sent gives and the body, then each failure in its error form, dated at the epoch. A
// failure whose error object errorObject cannot build is left out, as no tree is built of it either.
func (x *Expanded) Records(errorObject func(e *ErrorObject, path string) ([]byte, error)) []answerer.Record {
	served := x.Serve()
	out := make([]answerer.Record, len(served), len(served)+len(x.Failures))
	for i, s := range served {
		sent := x.Sent(s)
		r := answerer.Record{Path: s.Path, Status: http.StatusOK, Body: s.Body, Headers: make([]answerer.Header, len(sent))}
		for j, h := range sent {
			r.Headers[j] = answerer.Header{Name: h[0], Value: h[1]}
		}
		out[i] = r
	}
	for _, f := range x.Failures {
		body := []byte(f.Body)
		if f.Error != nil {
			var err error
			if body, err = errorObject(f.Error, ""); err != nil {
				continue
			}
		}
		form := x.Errors[f.Kind]
		values := map[string]string{"${length}": strconv.Itoa(len(body)), "${type}": form.ContentType,
			"${date}": time.Unix(0, 0).UTC().Format(http.TimeFormat)}
		r := answerer.Record{Path: f.Path, Status: f.Status, Body: body}
		for _, h := range Fill(form.Headers, values, nil) {
			r.Headers = append(r.Headers, answerer.Header{Name: h[0], Value: h[1]})
		}
		out = append(out, r)
	}
	return out
}

// Sent is the headers the controller of s writes on its 200, in its order. Those whose values vary with the request
// or its time are left as the controller's file writes them.
func (x *Expanded) Sent(s Served) [][2]string {
	ctl := x.Styles[s.Style]
	values := map[string]string{"${allow}": s.Allow, "${length}": strconv.Itoa(len(s.Body)),
		"${type}": cmp.Or(s.ContentType, ctl.ContentType)}
	if e := ctl.ETag; e != nil {
		values["${etag}"] = e.Quote(cmp.Or(s.ETag, e.Digest(s.Path, s.Body)))
	}
	return Fill(ctl.Headers, values, s.HeaderTags)
}

// Fill is a head's headers with their values put in, those marked kept only for the marks given.
func Fill(head [][]string, values map[string]string, marks []string) [][2]string {
	var out [][2]string
	for _, h := range head {
		if len(h) == 3 && !slices.Contains(marks, h[2]) {
			continue
		}
		v, ok := values[h[1]]
		if !ok {
			v = h[1]
		}
		out = append(out, [2]string{h[0], v})
	}
	return out
}

// Digest is the ETag's digits for a body at path: a hash of the body, after the path when the controller hashes both.
func (e *ETag) Digest(path string, body []byte) string {
	if e.WithPath {
		body = append([]byte(path+"\x00"), body...)
	}
	sum := sha256.Sum256(body)
	return e.Cased(hex.EncodeToString(sum[:])[:e.Digits])
}

// Cased is digits in the case the controller writes them.
func (e *ETag) Cased(digits string) string {
	if e.Upper {
		return strings.ToUpper(digits)
	}
	return digits
}

// Quote is an ETag's digits as its controller writes them: bare, quoted, or quoted and weak.
func (e *ETag) Quote(digits string) string {
	switch {
	case e.Weak:
		return `W/"` + digits + `"`
	case e.Quoted:
		return `"` + digits + `"`
	}
	return digits
}
