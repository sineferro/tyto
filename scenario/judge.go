// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// What a comparison of JSON holds: values, and bytes of pointers and text, as redfish.Walk bounds them; and the
// differences listed, past which a comparison is not met.
const (
	walkValues = 1 << 18
	walkRoom   = 32 << 20
	maxChanges = 1 << 12
	maxHas     = 1 << 12
	maxWork    = 256 << 20 // bytes judged in a run: values compared, and statuses read for their rows
)

// check is one check of an expect, which fails with the word why.
type check struct {
	why string
	met func() bool
}

// judge says which check of e the answer fails first, by its word and its place among e's checks, which run in a
// fixed order: outcome, status, exit, the headers sorted by name, the pointers sorted, captured, contains, golden,
// excludes. It says nothing of what was judged.
// own is the path the request went to, which captured defaults to.
func (r *play) judge(ctx context.Context, e *scenariofile.Expect, a reply, own string) (string, int) {
	if e == nil {
		return "", 0
	}
	r.rows, r.rowsRead = nil, false
	var checks []check
	if e.Outcome != "" {
		checks = append(checks, check{"outcome", func() bool { return outcomeMet(e.Outcome, a.status) }})
	}
	if e.Status != nil {
		checks = append(checks, check{"status", func() bool { return a.status == *e.Status }})
	}
	if e.Exit != "" {
		checks = append(checks, check{"exit", func() bool { return exitMet(e.Exit, a.exit) }})
	}
	for _, n := range slices.SortedFunc(maps.Keys(e.Headers), func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	}) {
		checks = append(checks, check{"headers", func() bool { return r.header(a.head, n, e.Headers[n]) }})
	}
	for _, p := range slices.Sorted(maps.Keys(e.At)) {
		t := e.At[p]
		checks = append(checks, check{testWord[t.Op], func() bool { return r.test(ctx, a, p, t) }})
	}
	if e.Captured != nil {
		checks = append(checks, check{"captured", func() bool { return r.captured(e.Captured, a, own) }})
	}
	for _, x := range e.Contains {
		checks = append(checks, check{"contains", func() bool {
			s, ok := r.text(x)
			return ok && bytes.Contains(a.body, []byte(s))
		}})
	}
	if e.Golden != "" {
		checks = append(checks, check{"golden " + e.Golden, func() bool { return r.golden(e.Golden, a.body) }})
	}
	for _, x := range e.Excludes {
		checks = append(checks, check{"excludes", func() bool {
			s, ok := r.text(x)
			return ok && !bytes.Contains(a.body, []byte(s))
		}})
	}
	for i, c := range checks {
		if !c.met() {
			if r.over {
				return "bound exceeded", i
			}
			return c.why, i
		}
	}
	return "", 0
}

// exitMet says whether a run's exit is the one an expect names: nonzero, or the number.
func exitMet(want string, exit int) bool {
	if want == "nonzero" {
		return exit != 0
	}
	n, err := strconv.Atoi(want)
	return err == nil && exit == n
}

// golden says whether the body is the golden name but for the white space around either, which a target without the
// golden, or that cannot read it, never meets. A golden over the bytes a roost allows is a bound, not a mismatch.
func (r *play) golden(name string, body []byte) bool {
	if r.t.Golden == nil {
		return false
	}
	want, err := r.t.Golden(name)
	if errors.Is(err, roostdir.ErrGoldenSize) {
		r.over = true
	}
	return err == nil && bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(body))
}

// header says whether the answer's header name is the value, once the placeholders of it are filled in, or is absent
// where there is none. A header sent on more than one line is one value of the lines joined as HTTP joins them.
func (r *play) header(head http.Header, name string, want *scenariofile.HeaderValue) bool {
	lines := head.Values(name)
	if want == nil {
		return len(lines) == 0
	}
	v, ok := r.text(string(*want))
	return ok && len(lines) > 0 && strings.Join(lines, ", ") == v
}

var testWord = map[string]string{"equal": "equals", "not": "not", "oneOf": "oneOf", "has": "has", "same": "same"}

func outcomeMet(outcome string, status int) bool {
	switch outcome {
	case "ok":
		return Met(OK, status)
	case "refused":
		return Met(Refused, status)
	case "not-found":
		return Met(NotFound, status)
	}
	return false
}

// valueAt is the JSON the body holds at the pointer, which is the body itself when empty. A pointer the body does
// not hold, or a body that is no object with no name given twice, holds nothing.
func valueAt(body []byte, pointer string) ([]byte, bool) {
	if pointer == "" {
		b := bytes.TrimSpace(body)
		return b, len(b) > 0
	}
	sp, err := rfbody.Locate(body, pointer)
	if err != nil {
		return nil, false
	}
	return body[sp.Start:sp.End], true
}

// compare says whether a and b are one JSON value, a number as written, the order of members aside, and whether they
// could be compared at all: a value past the walk's bounds is neither the same as another nor known to differ.
func compare(a, b []byte) (same, comparable bool) {
	d, _, ok := differ(a, b, 1)
	return ok && len(d) == 0, ok
}

// differ lists the changes from a to b, at most most, whether there were more, and whether both could be walked.
func differ(a, b []byte, most int) (changes []redfish.Change, more, ok bool) {
	ta, err := redfish.Walk(a, walkValues, walkRoom)
	if err != nil {
		return nil, false, false
	}
	tb, err := redfish.Walk(b, walkValues, walkRoom)
	if err != nil {
		return nil, false, false
	}
	changes, more = redfish.Compare(ta, tb, most)
	return changes, more, true
}

// operand is what a test compares with: the JSON of a value, or of the operator's status row it names.
func (r *play) operand(ctx context.Context, o scenariofile.Operand) ([]byte, bool) {
	if o.Row != "" {
		return r.row(ctx, o.Row)
	}
	b, settled, err := scenariofile.EncodeBody(o.V, r.lookup)
	if errors.Is(err, scenariofile.ErrBodyBound) {
		r.over = true
	}
	return b, settled
}

// row is the JSON value of the source row of the operator's status named name. The status is read and parsed once for a
// judge, however many rows its checks name.
func (r *play) row(ctx context.Context, name string) ([]byte, bool) {
	if !r.rowsRead {
		r.rowsRead = true
		st, err := r.status(ctx)
		if err != nil || !r.charge(len(st)) {
			return nil, false
		}
		var doc struct {
			Validity *struct {
				Source []struct {
					Name  string
					Value json.RawMessage
				} `json:"source"`
			} `json:"runValidity"`
		}
		if json.Unmarshal(st, &doc) != nil || doc.Validity == nil {
			return nil, false
		}
		r.rows = make(map[string][]byte, len(doc.Validity.Source))
		for _, s := range slices.Backward(doc.Validity.Source) { // the first of a name given twice
			r.rows[s.Name] = s.Value
		}
	}
	v, ok := r.rows[name]
	return v, ok
}

// charge counts n bytes of judging against the run's budget, and says whether it is still within it.
func (r *play) charge(n int) bool {
	r.work += int64(n)
	if r.work > maxWork {
		r.over = true
	}
	return !r.over
}

// equal says whether a and b are one JSON value, charged.
func (r *play) equal(a, b []byte) bool {
	if !r.charge(len(a) + len(b)) {
		return false
	}
	same, _ := compare(a, b)
	return same
}

// test judges the value at a pointer. A pointer that holds nothing meets no test, not even not.
func (r *play) test(ctx context.Context, a reply, pointer string, t scenariofile.Test) bool {
	got, ok := valueAt(a.body, pointer)
	if sv := r.saved[t.Name]; t.Op == "same" && pointer == "" && sv.answer != nil && !ok {
		// two answers with no body are one answer, when their statuses are
		_, held := valueAt(sv.answer.body, pointer)
		return !held && sv.answer.status == a.status
	}
	if !ok {
		return false
	}
	switch t.Op {
	case "same":
		sv, ok := r.saved[t.Name]
		if sv.answer != nil {
			want, held := valueAt(sv.answer.body, pointer)
			return ok && held && sv.answer.status == a.status && r.equal(got, want)
		}
		return ok && r.equal(got, sv.raw)
	case "oneOf":
		if t.Value.Row != "" {
			list, ok := r.operand(ctx, t.Value)
			spans, err := rfbody.Elements(list)
			return ok && err == nil && slices.ContainsFunc(spans, func(sp redfish.Span) bool {
				return r.equal(got, list[sp.Start:sp.End])
			})
		}
		for i := range t.Values {
			want, ok := r.operand(ctx, t.Values[i])
			if ok && r.equal(got, want) {
				return true
			}
		}
		return false
	}
	want, ok := r.operand(ctx, t.Value)
	if !ok {
		return false
	}
	switch t.Op {
	case "not":
		if !r.charge(len(got) + len(want)) {
			return false
		}
		same, comparable := compare(got, want)
		return comparable && !same
	case "has":
		spans, err := rfbody.Elements(got)
		if err != nil || len(spans) > maxHas || !r.charge(len(got)+len(want)) {
			return false
		}
		wanted, err := redfish.Walk(want, walkValues, walkRoom) // once, not once for each element
		if err != nil {
			return false
		}
		return slices.ContainsFunc(spans, func(sp redfish.Span) bool {
			el, err := redfish.Walk(got[sp.Start:sp.End], walkValues, walkRoom)
			if err != nil {
				return false
			}
			d, _ := redfish.Compare(el, wanted, 1)
			return len(d) == 0
		})
	}
	return r.equal(got, want)
}

// captured says whether the answer is the capture's at a path: its body, as bytes, equal but for surrounding white space,
// or as JSON, equal but for the entity tag, what the node's binding writes there and the pointers the check excepts; and
// with Head, its status and head, but for the Date and the framing, which each answer makes for itself, and an ETag
// where the body is not the one captured, which the node tags afresh or not at all. A head check alone is of the
// request's own path.
func (r *play) captured(k *scenariofile.Captured, a reply, own string) bool {
	ref, isJSON := k.Bytes, false
	if k.JSON != (scenariofile.PathRef{}) {
		ref, isJSON = k.JSON, true
	}
	path := own
	if ref.Path != "" {
		var ok bool
		if path, ok = r.pathText(ref.Path); !ok {
			return false
		}
	}
	if r.t.Bench == nil || !scenariofile.PathOK(path) {
		return false
	}
	want, held := r.t.Bench.Captured(path)
	if k.Head && !sameHead(r.t.Bench, path, a, held && !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(a.body))) {
		return false
	}
	if ref == (scenariofile.PathRef{}) {
		return true
	}
	if !held {
		return false
	}
	if !isJSON {
		return bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(a.body))
	}
	if !r.charge(len(a.body) + len(want)) {
		return false
	}
	changes, more, ok := differ(a.body, want, maxChanges)
	if !ok || more {
		return false
	}
	bare, _, _ := strings.Cut(path, "?")
	skip := append(append([]string{"/@odata.etag"}, k.Except...), r.t.Bench.BoundTo(bare)...)
	return !slices.ContainsFunc(changes, func(c redfish.Change) bool {
		return !slices.ContainsFunc(skip, func(p string) bool { return c.Pointer == p || strings.HasPrefix(c.Pointer, p+"/") })
	})
}

// sameHead says whether the answer's status and head are the capture's at path. Names are matched without regard to
// case, a header sent on more than one line is its lines joined as HTTP joins them, and left out of both are the Date,
// the framing (Content-Length, Transfer-Encoding and the close of Connection) and, where rewritten, the ETag.
func sameHead(n Bench, path string, a reply, rewritten bool) bool {
	status, head, ok := n.CapturedHead(path)
	return ok && status == a.status && maps.Equal(joined(head, rewritten), joined(a.head, rewritten))
}

// joined is h by canonical name, each value its lines joined, the names that differ only in case in the order of
// their bytes.
func joined(h http.Header, rewritten bool) map[string]string {
	out := make(map[string]string, len(h))
	for _, k := range slices.Sorted(maps.Keys(h)) {
		vs := h[k]
		switch k = textproto.CanonicalMIMEHeaderKey(k); k {
		case "Date", "Content-Length", "Transfer-Encoding":
			continue
		case "Etag":
			if rewritten {
				continue
			}
		case "Connection":
			vs = unclosed(vs)
			if len(vs) == 0 {
				continue
			}
		}
		if prev, seen := out[k]; seen {
			vs = append([]string{prev}, vs...)
		}
		out[k] = strings.Join(vs, ", ")
	}
	return out
}

// unclosed is the tokens of a Connection header but close, which says only how the answer was framed.
func unclosed(lines []string) []string {
	var out []string
	for _, l := range lines {
		for t := range strings.SplitSeq(l, ",") {
			if t = strings.TrimSpace(t); t != "" && !strings.EqualFold(t, "close") {
				out = append(out, t)
			}
		}
	}
	return out
}
