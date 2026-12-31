// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json/jsontext"
	"iter"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/capture"
	"github.com/sineferro/roost/crawl"
	"github.com/sineferro/roost/format/capdir"

	"github.com/sineferro/roost/start/importer"
	"github.com/sineferro/tyto/controller"
)

// Bounds bound what Diff decodes of the bodies that came content-coded: each body to Body bytes, and all of them
// together to Total. A body that would pass either is held as it came.
type Bounds struct{ Body, Total int64 }

// Class is the kind of a difference.
type Class string

// The classes of difference, in the order a report counts them. Value, Type, Presence and Length are the comparison walk's
// own, at a JSON pointer of the body.
const (
	Failed   Class = "failed"   // a read got no whole answer however often it was tried, so nothing is held to it
	Missing  Class = "missing"  // the capture holds an answer that another links, and the crawl never read it
	Extra    Class = "extra"    // the crawl read a path the capture never held, and was answered other than 404
	Query    Class = "query"    // the crawl read a query of a path the capture holds, and the capture never held that query
	Unsteady Class = "unsteady" // a path the capture never held was answered otherwise when read again
	Status   Class = "status"
	Header   Class = "header" // at the header's name; at none, the same headers in another order
	Value    Class = "value"
	Type     Class = "type"
	Presence Class = "presence"
	Length   Class = "length"
	More     Class = "more" // changes of one body past the most it reports
	Form     Class = "form" // the bodies' bytes differ where their JSON does not, or one of them is no JSON
	// Outside is of the tree and not of an answer: its Path is the tree's hardware file, and its Where the definition of a
	// signal that draws from a range the captured value lies outside.
	Outside Class = "outside"
	// Cut is of a machine that the set lists beside its capture and not of an answer: its Path is a collection, of which its
	// Where, the machine's file, lists fewer members than belong to it by its own count or link, and the capture more.
	Cut Class = "cut"
)

// maxChanges is the most changes of one body a difference is reported for; More stands for the rest.
const maxChanges = 64

// Classes are the classes in the order a report counts them.
var Classes = []Class{Failed, Missing, Extra, Query, Unsteady, Status, Header, Value, Type, Presence, Length, More, Form,
	Outside, Cut}

// Difference is one way a served answer is not the captured one: the resource's path, the header's name or the body's
// JSON pointer where the class has one, and the class.
type Difference struct {
	Path, Where string
	Class       Class
}

// Read is one answer as a crawl read it: the path and the query string after its "?", the status, the head less its
// Date, and the body. Coding is the content coding a capture decoded the body from, whose Content-Encoding the head no
// longer gives; a body read as it came gives its coding in its head. A read that is Failed got no whole answer, and
// holds its path and query alone.
type Read struct {
	Path, Query string
	Status      int
	Head        []string
	Body        []byte
	Coding      string
	Failed      bool
}

// Live says what of the answer at path is live state, which no capture keeps, past the Date of every answer and the
// session collection and its members, which a crawl's own login makes. A nil Live holds no more.
type Live func(path string) Moving

// Moving is what of one answer moves: the whole of it, or the values of the headers named, each still given as often,
// and the body's changes that the func Body returns for the captured body says do.
type Moving struct {
	Whole bool
	Heads []string
	Body  func(captured []byte) func(jsondoc.Change) bool
}

// always is a Body that judges each change alone.
func always(moves func(jsondoc.Change) bool) func([]byte) func(jsondoc.Change) bool {
	return func([]byte) func(jsondoc.Change) bool { return moves }
}

// Served is what moves in a node served for a compare: its accounts are the run's own, never the captured unit's, and a
// metric report's times are those of its reading, its ETag and length moving with them; the ETag of either moves in its
// body too, where it repeats it. A clock is the controller's, which no ETag is of: each of clocks, the places
// of a node that show it, moves between dates of one form, and no other place does. Only a value or a length moves, but
// for the account list's entries: a live property dropped or of another type still differs.
func Served(clocks []controller.Place) Live {
	return func(path string) Moving { return servedAt(path, clocks) }
}

func servedAt(path string, clocks []controller.Place) Moving {
	moved := func(c jsondoc.Change) bool { return c.Kind == string(Value) || c.Kind == string(Length) }
	heads := []string{"ETag", "Content-Length"}
	switch kept := strings.TrimSuffix(path, "/"); {
	case strings.HasPrefix(kept, accountsAt+"/"):
		return Moving{Whole: true}
	case kept == accountsAt:
		return Moving{Heads: heads, Body: always(func(c jsondoc.Change) bool {
			return strings.HasPrefix(c.Pointer, "/Members/") ||
				moved(c) && (c.Pointer == "/Members" || c.Pointer == "/Members@odata.count" || c.Pointer == "/@odata.etag")
		})}
	case strings.HasPrefix(kept, reportsAt+"/"):
		return Moving{Heads: heads, Body: always(func(c jsondoc.Change) bool {
			value, ok := strings.CutPrefix(c.Pointer, "/MetricValues/")
			_, rest, _ := strings.Cut(value, "/")
			return moved(c) && (c.Pointer == "/Timestamp" || c.Pointer == "/@odata.etag" || ok && rest == "Timestamp")
		})}
	}
	return Moving{Body: func(captured []byte) func(jsondoc.Change) bool {
		var ids map[string]string
		// shown says whether the controller writes its clock at pointer: in the resource at path, exactly as asked
		// for, or in an object that holds a clock's resource whole, as a collection that inlines
		// its members does.
		shown := func(pointer string) bool {
			if slices.Contains(clocks, controller.Place{Path: path, Pointer: pointer}) {
				return true
			}
			if ids == nil {
				ids = map[string]string{}
				_ = jsondoc.VisitScalars(captured, math.MaxInt, func(p []byte, _ byte, at jsondoc.Span) error {
					if prefix, ok := strings.CutSuffix(string(p), "/@odata.id"); ok {
						if id, err := jsontext.AppendUnquote(nil, captured[at.Start:at.End]); err == nil {
							ids[prefix] = string(id)
						}
					}
					return nil
				})
			}
			return slices.ContainsFunc(clocks, func(c controller.Place) bool {
				prefix, ok := strings.CutSuffix(pointer, c.Pointer)
				return ok && prefix != "" && ids[prefix] == c.Path
			})
		}
		return func(c jsondoc.Change) bool {
			form := dateForm(c.Was)
			return form != "" && form == dateForm(c.Now) && shown(c.Pointer)
		}
	}}
}

// dateForm is the form of a date and time, alike for any two with as many decimals that both give their zone as Z or both as
// an offset; empty for what is none.
func dateForm(s string) string {
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		return ""
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9':
			return '0'
		case r == '-':
			return '+'
		}
		return r
	}, s)
}

// Diff holds reads, a crawl of a node serving s in the order it read them, to s, and returns the differences sorted. An
// answer s holds at the path read, through an alias or in either slash form, and at its query where it has one, matched
// as serve matches it, must be read as captured, but for what live says moves; a body that came content-coded is held
// decoded within b, as a capture writes it, and its coding beside the head. A query of a path s holds that s never held
// is a difference of its own. A path s never held must answer 404, the same on every read and on one more, which get
// makes of the path and query read. An answer s holds that no crawl read, a query's included, is missing where another
// answer s holds links it, and read by get otherwise, since a crawl has no way to it; a read of one of a path's queries
// is no read of the path. A query a probe asked is no crawl's to read.
//
// A read of reads that failed is made again by get, which tries as often as it will: one it gives back as Failed is a
// difference of that class. What s links only below a read that failed was not the crawl's to reach, so it is read by get
// too, and is missing only where that answers 404 and s holds another status.
func Diff(s *importer.Store, reads iter.Seq2[Read, error], get func(path string) (Read, error), live Live,
	b Bounds) ([]Difference, error) {
	moving := func(path string) Moving {
		switch {
		case strings.HasPrefix(strings.TrimSuffix(path, "/"), sessionsAt+"/"):
			return Moving{Whole: true}
		case live == nil:
			return Moving{}
		}
		return live(path)
	}
	failures := map[string]importer.Resource{}
	for _, f := range s.Failures() {
		failures[f.Path] = f
	}
	queries := map[string]importer.Resource{}
	for _, q := range s.Queries() {
		queries[keyOf(q.Path, q.Query)] = q
	}
	left := b.Total
	// Each body is decoded within what the run has left, so that a broken unit's coded bodies hold no more in all than
	// the sanitizer lets a run decode.
	decode := func(head []string, body []byte) (string, []string, []byte) {
		coding, h, plain := uncoded(head, body, min(b.Body, left))
		if coding != "" {
			left -= int64(len(plain))
		}
		return coding, h, plain
	}
	// The crawl's read comes decoded and one by get coded, so each is heard as a capture writes it.
	hear := func(r Read) heard {
		if r.Coding == "" {
			r.Coding, r.Head, r.Body = decode(r.Head, r.Body)
		}
		return digested(r)
	}
	var out []Difference
	reached := map[string]bool{}
	// A path never held is kept as its first answer's status and digest alone: its body is no capture's, and may be large.
	absent := map[string]heard{}
	var order []string
	var lost []importer.Resource
	for q, err := range reads {
		if err != nil {
			return nil, err
		}
		want, ok := held(s, failures, queries, q.Path, q.Query)
		if q.Failed {
			if ok {
				lost = append(lost, want)
			}
			again, err := get(targetOf(q.Path, q.Query))
			switch {
			case err != nil:
				return nil, err
			case again.Failed:
				if ok {
					reached[targetOf(want.Path, want.Query)] = true
				}
				if !moving(q.Path).Whole {
					out = append(out, Difference{Path: targetOf(q.Path, q.Query), Class: Failed})
				}
				continue
			}
			q.Status, q.Head, q.Body, q.Coding, q.Failed = again.Status, again.Head, again.Body, again.Coding, false
		}
		if !ok {
			target := targetOf(q.Path, q.Query)
			if _, page := held(s, failures, queries, q.Path, ""); page && q.Query != "" {
				out = append(out, Difference{Path: target, Class: Query})
				continue
			}
			if moving(q.Path).Whole {
				continue
			}
			first, seen := absent[target]
			switch {
			case !seen:
				absent[target], order = hear(q), append(order, target)
			case first != hear(q):
				out = append(out, Difference{Path: target, Class: Unsteady})
			}
			continue
		}
		reached[targetOf(want.Path, want.Query)] = true
		if m := moving(want.Path); strings.TrimSuffix(want.Path, "/") != sessionsAt && !m.Whole {
			out = append(out, answer(q, want, m, decode)...)
		}
	}
	for _, p := range order {
		first := absent[p]
		if first.status != 404 {
			out = append(out, Difference{Path: p, Class: Extra})
			continue
		}
		again, err := get(p)
		if err != nil {
			return nil, err
		}
		switch {
		case again.Failed:
			out = append(out, Difference{Path: p, Class: Failed})
		case hear(again) != first:
			out = append(out, Difference{Path: p, Class: Unsteady})
		}
	}
	unread, err := unreadOf(s, reached, lost, get, moving, decode)
	if err != nil {
		return nil, err
	}
	out = slices.Concat(out, unread)
	slices.SortStableFunc(out, func(a, b Difference) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Where, b.Where),
			slices.Index(Classes, a.Class)-slices.Index(Classes, b.Class))
	})
	return slices.Compact(out), nil
}

// The collections whose members are the node's own: the sessions a crawl's login makes, and the accounts it is served
// with; and the metric reports, whose times are those of their reading.
const (
	sessionsAt = "/redfish/v1/SessionService/Sessions"
	accountsAt = "/redfish/v1/AccountService/Accounts"
	reportsAt  = "/redfish/v1/TelemetryService/MetricReports"
)

// heard is an answer as a status and a digest of its coding, head and body.
type heard struct {
	status int
	sum    [sha256.Size]byte
}

func digested(r Read) heard {
	h := sha256.New()
	h.Write([]byte(r.Coding))
	h.Write([]byte{0})
	for _, line := range r.Head {
		h.Write([]byte(line))
		h.Write([]byte{0})
	}
	h.Write([]byte{1})
	h.Write(r.Body)
	return heard{status: r.Status, sum: [sha256.Size]byte(h.Sum(nil))}
}

// targetOf is the target a read of path with query asks for.
func targetOf(path, query string) string {
	if query == "" {
		return path
	}
	return path + "?" + query
}

// keyOf is path and query as one, the path without its trailing slash and the query canonical, so that every spelling
// serve answers alike is one; a query that cannot be read is kept as it is, and matches only itself.
func keyOf(path, query string) string {
	path = strings.TrimSuffix(path, "/")
	if query == "" {
		return path
	}
	if c, ok := redfish.CanonicalQuery(query); ok {
		return path + "?\x00" + c
	}
	return path + "?" + query
}

// held is the answer s holds at path, through an alias or in either slash form, as an answer or a failure; with a query,
// the answer s holds to that query, among queries by keyOf.
func held(s *importer.Store, failures, queries map[string]importer.Resource, path, query string) (importer.Resource,
	bool) {
	kept := path
	if k, aliased := s.Alias(path); aliased {
		kept = k
	}
	for _, p := range []string{kept, strings.TrimSuffix(kept, "/"), kept + "/"} {
		if query != "" {
			if r, ok := queries[keyOf(p, query)]; ok {
				return r, true
			}
			continue
		}
		if r, ok := s.Resource(p); ok {
			return r, true
		}
		if r, ok := failures[p]; ok {
			return r, true
		}
	}
	return importer.Resource{}, false
}

// unreadOf is what differs of the answers s holds that no read reached, each by its target, a query's answers among
// them but for those a probe asked. One that another held body links, or that a crawl seeds, should have been crawled.
// One that nothing links, such as a failure reached from a log entry the sanitizer dropped, is read by get, by its
// target. So is one linked below lost, the answers whose reads failed.
func unreadOf(s *importer.Store, reached map[string]bool, lost []importer.Resource,
	get func(string) (Read, error), moving func(string) Moving, decode coder) ([]Difference, error) {
	probed := map[string]bool{}
	for _, p := range s.Probes() {
		if p.Answer != nil && p.Answer.Query != "" {
			probed[targetOf(p.Answer.Path, p.Answer.Query)] = true
		}
	}
	all := append(s.Resources(), s.Failures()...)
	for _, q := range s.Queries() {
		if !probed[targetOf(q.Path, q.Query)] {
			all = append(all, q)
		}
	}
	linked := linkedIn(all)
	for _, p := range crawl.Seeds {
		linked[strings.TrimSuffix(p, "/")] = true
	}
	byKey := map[string]importer.Resource{}
	for _, res := range all {
		byKey[keyOf(res.Path, res.Query)] = res
	}
	below := map[string]bool{}
	for i := 0; i < len(lost); i++ {
		for key := range linkedIn(lost[i : i+1]) {
			res, ok := byKey[key]
			if target := targetOf(res.Path, res.Query); ok && !reached[target] && !below[target] {
				below[target], lost = true, append(lost, res)
			}
		}
	}
	var out []Difference
	for _, res := range all {
		target := targetOf(res.Path, res.Query)
		switch {
		case reached[target], moving(res.Path).Whole:
		case linked[keyOf(res.Path, res.Query)] && !below[target]:
			out = append(out, Difference{Path: target, Class: Missing})
		default:
			a, err := get(target)
			if err != nil {
				return nil, err
			}
			switch {
			case a.Failed:
				out = append(out, Difference{Path: target, Class: Failed})
			case below[target] && a.Status == 404 && res.Status != 404:
				out = append(out, Difference{Path: target, Class: Missing})
			default:
				out = append(out, answer(a, res, moving(res.Path), decode)...)
			}
		}
	}
	return out, nil
}

// linkedIn is the key of each target a body of all links, by keyOf, that a crawl follows from it.
func linkedIn(all []importer.Resource) map[string]bool {
	linked := map[string]bool{}
	for _, res := range all {
		doc, err := redfish.ReadResource(res.Body, math.MaxInt, math.MaxInt64)
		if err != nil {
			continue
		}
		for _, l := range doc.Links {
			// A body's own @odata.id is no way in to it, and a link the crawl never follows is no way in at all: nor is
			// the next page of a page of no members, which a capture caps.
			if doc.EmptyMembers && (l.Pointer == "/Members@odata.nextLink" || l.Pointer == "/@odata.nextLink") {
				continue
			}
			ref := redfish.ParseRef(l.Raw)
			path, query, _ := strings.Cut(ref.Key, "?")
			if key := keyOf(path, query); l.Kind == redfish.ToResource && !ref.External && key != keyOf(res.Path, res.Query) {
				linked[key] = true
			}
		}
	}
	return linked
}

// seedsOf are the seeds a crawl of a node serving s takes past the common ones: family's, then each path s holds an
// answer at that no body s holds links, no common seed names and a seed may be, in the order s holds them. A capture
// reached such a path only from a seed its family named then, which the family it is read as now may not, so the crawl
// reads what the capture read.
func seedsOf(s *importer.Store, family []string) []string {
	all := append(s.Resources(), s.Failures()...)
	linked := linkedIn(all)
	for _, p := range slices.Concat(crawl.Seeds, family) {
		linked[keyOf(p, "")] = true
	}
	out := slices.Clone(family)
	for _, r := range all {
		if !linked[keyOf(r.Path, "")] && crawl.Seedable(r.Path) {
			out = append(out, r.Path)
		}
	}
	return out
}

// answer is what differs of got from the answer want holds, but for what m says moves. Each body is held as a capture
// writes it, decoded from the content coding it came in, which is compared beside the head; a coded body's length is
// not compared.
func answer(got Read, want importer.Resource, m Moving, decode coder) []Difference {
	var out []Difference
	name := targetOf(want.Path, want.Query)
	at := func(where string, c Class) { out = append(out, Difference{Path: name, Where: where, Class: c}) }
	if got.Status != want.Status {
		at("", Status)
	}
	wantLines := make([]string, len(want.Headers))
	for i, h := range want.Headers {
		wantLines[i] = h.Name + ": " + h.Value
	}
	wantCoding, wantBody := want.Coding, want.Body
	if wantCoding == "" {
		wantCoding, wantLines, wantBody = decode(wantLines, want.Body)
	}
	gotCoding, gotLines, gotBody := got.Coding, got.Head, got.Body
	if gotCoding == "" {
		gotCoding, gotLines, gotBody = decode(got.Head, got.Body)
	}
	if gotCoding != wantCoding {
		at("Content-Encoding", Header)
	}
	// A coded body's length is the coder's: one coded again, as a node codes what a capture decoded, is another. Where
	// either side came chunked alone, its framing is the transport's, which a client reads either way, as a node frames
	// every answer by length; the body is compared whole all the same. Another coding, or an answer framed both
	// ways, is not the transport's, so it is compared.
	length := func(h string) bool { return named(h, "Content-Length") }
	chunked := func(h string) bool {
		_, v, _ := strings.Cut(h, ": ")
		return named(h, "Transfer-Encoding") && strings.EqualFold(strings.TrimSpace(v), "chunked")
	}
	twice := func(lines []string) bool {
		return slices.ContainsFunc(lines, chunked) && slices.ContainsFunc(lines, length)
	}
	unframed := func(h string) bool { return length(h) || chunked(h) }
	switch {
	case slices.ContainsFunc(slices.Concat(wantLines, gotLines), chunked) && !twice(wantLines) && !twice(gotLines):
		wantLines = slices.DeleteFunc(slices.Clone(wantLines), unframed)
		gotLines = slices.DeleteFunc(slices.Clone(gotLines), unframed)
	case wantCoding != "" || gotCoding != "":
		wantLines = slices.DeleteFunc(slices.Clone(wantLines), length)
		gotLines = slices.DeleteFunc(slices.Clone(gotLines), length)
	}
	// A moving header is held out of the order and values compared, since a node may give it anew in another place, and
	// is held only to being given as often.
	given := make([]int, len(m.Heads))
	still := func(lines []string, count int) []string {
		return slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
			i := slices.IndexFunc(m.Heads, func(h string) bool { return named(line, h) })
			if i >= 0 {
				given[i] += count
			}
			return i >= 0 || named(line, "Date")
		})
	}
	wantHead, gotHead := still(wantLines, 1), still(gotLines, -1)
	for i, n := range given {
		if n != 0 {
			at(m.Heads[i], Header)
		}
	}
	if !slices.Equal(gotHead, wantHead) {
		names := headers(gotHead, wantHead)
		for _, n := range names {
			at(n, Header)
		}
		if len(names) == 0 {
			at("", Header)
		}
	}
	if bytes.Equal(gotBody, wantBody) {
		return out
	}
	a, aerr := jsondoc.ReadTree(wantBody, capture.DefaultMaxLinks, capture.DefaultMaxLinkBytes)
	b, berr := jsondoc.ReadTree(gotBody, capture.DefaultMaxLinks, capture.DefaultMaxLinkBytes)
	if aerr != nil || berr != nil {
		at("", Form)
		return out
	}
	// Every change is found before the live ones are dropped, so that they take no place from the rest; the walk already
	// bounds how many there can be.
	changes, _ := jsondoc.Compare(a, b, math.MaxInt)
	if len(changes) == 0 {
		at("", Form)
	}
	if m.Body != nil {
		changes = slices.DeleteFunc(changes, m.Body(wantBody))
	}
	for _, c := range changes[:min(len(changes), maxChanges)] {
		at(c.Pointer, Class(c.Kind))
	}
	if len(changes) > maxChanges {
		at("", More)
	}
	return out
}

// named says whether the header line h is of the header name.
func named(h, name string) bool {
	hn, _, _ := strings.Cut(h, ": ")
	return strings.EqualFold(hn, name)
}

// coder is a head, given as lines, and its body as a capture writes them, with the coding the body came in, as uncoded
// gives them.
type coder func(head []string, body []byte) (string, []string, []byte)

// uncoded is a head, given as lines, and its body as a capture writes them: the body decoded from the content coding the
// head gives, to no more than limit bytes, with that coding, and the head without its Content-Encoding. One that does
// not decode within limit is as it came.
func uncoded(head []string, body []byte, limit int64) (string, []string, []byte) {
	fields := make([]wire.Header, len(head))
	for i, h := range head {
		fields[i].Name, fields[i].Value, _ = strings.Cut(h, ": ")
	}
	coding, plain := capture.Decoded(fields, body, limit)
	if coding == "" {
		return "", head, body
	}
	return coding, slices.DeleteFunc(slices.Clone(head), func(h string) bool { return named(h, "Content-Encoding") }), plain
}

// headers are the names of the headers whose values, in order, differ between two heads, each once, sorted.
func headers(a, b []string) []string {
	values := func(head []string) map[string][]string {
		m := map[string][]string{}
		for _, h := range head {
			name, v, _ := strings.Cut(h, ": ")
			m[name] = append(m[name], v)
		}
		return m
	}
	va, vb := values(a), values(b)
	names := slices.AppendSeq(slices.Collect(maps.Keys(va)), maps.Keys(vb))
	slices.Sort(names)
	return slices.DeleteFunc(slices.Compact(names), func(n string) bool { return slices.Equal(va[n], vb[n]) })
}

// Crawled is the reads of the capture directory d: each GET of its crawl, its login and its host reads that was
// answered, in order, with its query and the coding its body was decoded from, its body read as it is reached. A GET
// that got no whole answer is a Failed read.
func Crawled(d *capdir.Dir) iter.Seq2[Read, error] {
	return func(yield func(Read, error) bool) {
		for _, q := range d.Requests {
			if !slices.Contains([]capdir.Phase{"crawl", "session", "host"}, q.Phase) || q.Method != "GET" {
				continue
			}
			path, query, _ := importer.Split(q.URL)
			if failedRead(q.Error) {
				if !yield(Read{Path: path, Query: query, Failed: true}, nil) {
					return
				}
				continue
			}
			if q.Status == 0 {
				continue
			}
			body := []byte{}
			if q.Body != nil {
				var err error
				if body, err = d.Body(q); err != nil {
					yield(Read{}, err)
					return
				}
			}
			r := Read{Path: path, Query: query, Status: q.Status, Body: body}
			if q.Body != nil {
				r.Coding = q.Body.Coding
			}
			for _, h := range q.RespHeaders {
				if !strings.EqualFold(h[0], "Date") {
					r.Head = append(r.Head, h[0]+": "+h[1])
				}
			}
			if !yield(r, nil) {
				return
			}
		}
	}
}

// failedRead says whether a capture line's error is of a read that got no whole answer: of the transport, of a request that
// could not be written, or of bytes that broke the protocol. One of an answer the capture declines, such as an event
// stream, is the node's answer.
func failedRead(words string) bool {
	switch words {
	case "timeout", "reset", "refused", "EOF", "connection failed", "tls handshake failed":
		return true
	}
	return strings.HasPrefix(words, wire.ErrMalformed.Error()) || strings.HasPrefix(words, wire.ErrInvalid.Error())
}
