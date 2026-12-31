// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
)

// Reader is what a controller reads of the whole capture, beyond the answers it owns, to answer a query.
type Reader interface {
	// Resource is the captured 2xx resource at path, whichever controller answered it.
	Resource(path string) (Resource, bool)
	// NotReady is the body captured at path when it is the relay's not-ready error.
	NotReady(path string) ([]byte, bool)
	// Expands are this controller's captured answers to an $expand alone, by path.
	Expands() []QueryAnswer
	// Asked is the captured answer to path with the query raw, its parameters taken as a set.
	Asked(path, raw string) (Resource, bool)
	// Conditional is this controller's captured answer to a read of path with If-None-Match tag.
	Conditional(path, tag string) (Resource, bool)
}

// QueryAnswer is a captured answer to a path with a query.
type QueryAnswer struct {
	Path, Query string
	Answer      Resource
}

// Reads are how a controller answers queries.
type Reads struct {
	Queries profile.Queries
	From    Reader
	Bounds  redfish.ExpandLimits
	Bounded func() // called for an answer refused at Bounds or for want of a token
	// Expanding holds a token for each answer to a query built at once, from before it is built until it is written,
	// so that what they hold together stays bounded.
	Expanding *Tokens
}

// Tokens are the tokens answers to queries hold. A query waits for one beside at most waitersPerToken others per
// token, and for at most patience on wall, the time the socket guards run on: the node clock may stand still.
type Tokens struct {
	tokens   chan struct{}
	waiting  atomic.Int64
	wall     clock.Clock
	patience time.Duration
}

const waitersPerToken = 4

// NewTokens are n tokens, waited for at most patience on wall.
func NewTokens(n int, wall clock.Clock, patience time.Duration) *Tokens {
	return &Tokens{tokens: make(chan struct{}, n), wall: wall, patience: patience}
}

// checks are, by resource type, whether the captured expands of the type are each rebuilt from the bodies.
type checks struct {
	mu sync.Mutex
	by map[string]bool
}

const linkName = "Members@odata.nextLink"

// The most captured pages a window follows past the first.
const maxPages = 64

var errUnresolved = errors.New("controller: a reference the expansion takes has no captured body")

// unreadQuery answers a query that a level which reads none answers alike, after the profile's delay: with the capture's
// answer to that query where it holds one, else with the profile's. It is the exposing controller's, so it covers
// the relayed paths too.
func (s *Sim) unreadQuery(ctx context.Context, r *Request) (Answer, bool) {
	if s.reads == nil || r.Method != http.MethodGet || r.RawQuery == "" || s.reads.Queries.All.V.Status == 0 {
		return Answer{}, false
	}
	if d := s.reads.Queries.AllAfter.V; d > 0 {
		if !s.waits(ctx, r, d) {
			return Answer{Unanswered: true}, true
		}
		if s.Down() {
			return s.booting(r), true
		}
	}
	view := s.timing(s.view(r))
	a, ok := Answer{}, false
	if c, held := s.reads.From.Asked(r.Path, r.RawQuery); held && !InSessions(r.Path, s.sessions) {
		if _, _, mine := s.heldAt(r.Path, view); !mine {
			c, pinned, _, _ := s.asServed(r.Path, c, view)
			a, ok = answerOf(c), true
			a.Pinned = len(pinned) > 0
		}
	}
	if !ok {
		a = s.queryRefusal(s.reads.Queries.All.V, r, Answer{})
	}
	a.Header = Dated(a.Header, s.Time(view))
	return a, true
}

// waits waits d for r on the controller's clock, or less where ctx ends, and says whether r is still to be answered.
func (s *Sim) waits(ctx context.Context, r *Request, d time.Duration) bool {
	if r.Clocked == nil {
		_ = clock.Wait(ctx, s.clk, d)
		return true
	}
	both, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.Clocked, cancel)()
	return clock.Wait(both, s.clk, d) == nil || ctx.Err() != nil
}

// queryRefusal is the answer ref describes, or plain where it describes none.
func (s *Sim) queryRefusal(ref profile.Refusal, r *Request, plain Answer) Answer {
	var a Answer
	switch {
	case ref.Status == 0:
		return plain
	case ref.Form == profile.Page:
		a = s.absent(profile.Page, r.Path)
	case ref.Form == profile.Redfish:
		a = Answer{Header: s.errorHead(), Body: errorBody(s.errs, ref.Message)}
	default:
		a = Answer{Header: typed(s.src.Head(), profile.Empty)}
	}
	a.Status = ref.Status
	if ref.Location != "" {
		a.Header = append(a.Header, wire.Header{Name: "Location", Value: located(ref.Location, r)})
	}
	return a
}

// located is the redirect of r under scheme: its host, where it names one plainly, its path in the slash form, from
// one leading slash so that it can name no other host, and its query, each byte a URI does not hold written as an
// escape.
func located(scheme string, r *Request) string {
	host, n := header(r.Header, "Host")
	if n != 1 || strings.ContainsFunc(host, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune(".-:[]", c)
	}) {
		host = ""
	}
	target := strings.TrimSuffix("/"+strings.TrimLeft(r.Path, "/"), "/") + "/"
	if r.RawQuery != "" {
		target += "?" + r.RawQuery
	}
	var b strings.Builder
	b.WriteString(scheme + host)
	for _, c := range []byte(target) {
		if c > 0x20 && c < 0x7f && !strings.ContainsRune(`"<>\^`+"`{|}", rune(c)) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// header is the value of the last line of hs named name, and how many lines gave it.
func header(hs []wire.Header, name string) (string, int) {
	vs := wire.Values(hs, name)
	if len(vs) == 0 {
		return "", 0
	}
	return vs[len(vs)-1], len(vs)
}

// joined is every value of the header name, joined as one list, and how many lines gave it.
func joined(hs []wire.Header, name string) (string, int) {
	vs := wire.Values(hs, name)
	return strings.Join(vs, ","), len(vs)
}

func answerOf(res Resource) Answer {
	return Answer{Status: res.Status, Header: slices.Clone(res.Header), Body: res.Body, Coding: res.Coding}
}

// expansion is the rule q gives an expand of a resource of type typ.
func expansion(q profile.Queries, typ string) profile.Expansion {
	if e, ok := q.Expand[typ]; ok {
		return e.V
	}
	return q.Expand[""].V
}

// read answers a GET of the captured resource res: as captured, or as its query and its collection's paging make
// it. It reports whether the answer is another controller's, already dated by the relay.
//
// res is as the pins, the store and the binding make it, pinned the pointers of the pins applied, kept whether the
// store changed it and changed whether it is no longer the body captured. An answer that serves its bytes is marked,
// a $select only where it selects what a pin set; a refusal or a captured answer is not. A captured conditional
// answer stands for the captured body, so a body changed gets none; a captured answer to a query is served as the
// binding writes it, ahead of any refusal the rules make of the query, but for a body the pins or the store changed,
// which gets none.
func (s *Sim) read(ctx context.Context, r *Request, res Resource, pinned []string, kept, changed bool,
	view View) (Answer, bool) {
	rd, plain := s.reads, answerOf(res)
	plain.Pinned = len(pinned) > 0
	if r.RawQuery == "" {
		if inm, n := header(r.Header, "If-None-Match"); n == 1 && !changed {
			if c, ok := rd.From.Conditional(r.Path, inm); ok {
				return answerOf(c), false
			}
		}
		if len(rd.Queries.PerPage) == 0 {
			return plain, false
		}
	}
	// The family's rules say what the BMC does with a query it was never seen answering, so an answer captured for this
	// very query comes first, one the rules would refuse included.
	if r.RawQuery != "" && !InSessions(r.Path, s.sessions) && !kept && len(pinned) == 0 {
		if c, ok := rd.From.Asked(r.Path, r.RawQuery); ok {
			return answerOf(s.rendered(r.Path, c, view)), false
		}
	}
	q, err := redfish.ParseQuery(r.RawQuery)
	switch {
	case err != nil:
		return s.queryRefusal(rd.Queries.Malformed.V, r, plain), false
	case q.Unknown:
		return s.queryRefusal(rd.Queries.Unknown.V, r, plain), false
	}
	if q.Only && (q.Expand != nil || q.Select != nil || q.Top != nil || q.Skip != nil) ||
		q.Expand != nil && q.Select != nil {
		return s.queryRefusal(rd.Queries.Combination.V, r, plain), false
	}
	typ := ""
	if !res.Defect {
		typ = redfish.ResourceTypeOf(res.Body)
	}
	if r.RawQuery == "" && rd.Queries.PerPage[typ].V == 0 {
		return plain, false
	}
	release := func() {}
	if r.RawQuery != "" {
		var ok bool
		if release, ok = s.takeToken(ctx); !ok {
			rd.Bounded()
			return s.queryRefusal(expansion(rd.Queries, typ).Refusal, r, plain), false
		}
		if s.Down() {
			release()
			return s.booting(r), false
		}
	}
	var a Answer
	relayed := false
	if q.Only {
		a, relayed = s.only(ctx, r, res, plain, view, release)
	} else {
		a = s.derive(r, res, plain, pinned, q, typ, view)
	}
	if relayed {
		return a, true
	}
	a.Done = release
	return a, false
}

// queried is a, the answer to a GET of what the controller holds itself ahead of its capture, as the query of r and the paging
// of its collection make it, by the rules that a captured resource is read by. What the capture holds of that query is no
// answer to it.
func (s *Sim) queried(ctx context.Context, r *Request, a Answer, view View) Answer {
	if s.reads == nil || r.Method != http.MethodGet || a.Status != http.StatusOK || a.Feed != nil ||
		r.RawQuery == "" && len(s.reads.Queries.PerPage) == 0 {
		return a
	}
	view = s.timing(view)
	a, _ = s.read(ctx, r, Resource{Status: a.Status, Header: a.Header, Body: a.Body}, nil, true, true, view)
	a.Header = Dated(a.Header, s.Time(view))
	return a
}

// queriedLive is queried of a session or an account, which are answered ahead of the refusal of every query.
func (s *Sim) queriedLive(ctx context.Context, r *Request, a Answer, view View) Answer {
	if a.Status == http.StatusOK {
		if refused, ok := s.unreadQuery(ctx, r); ok {
			return refused
		}
	}
	return s.queried(ctx, r, a, view)
}

// heldAt is the body that the controller has at path as of view of what it holds itself, ahead of its capture: its sessions,
// its accounts, and where they are no longer as captured its logs, its Tasks and its subscriptions. held says whether there is
// one, and mine is false where the capture answers.
func (s *Sim) heldAt(path string, view View) (body []byte, held, mine bool) {
	if s.table != nil && InSessions(path, s.sessions) {
		body, held = s.live(path)
		return body, held, true
	}
	if s.inAccounts(path) {
		body, held = s.accountAt(path, view.Machine.Now())
		return body, held, true
	}
	if body, held, mine = s.logged(path, view); mine {
		return body, held, true
	}
	if body, held, mine = s.taskAt(path, view); mine {
		return body, held, true
	}
	res, held, mine := s.subscribedAt(path, view)
	return res.Body, held, mine
}

// only is the answer to ?only: the one member of a collection that holds one, in its own head, as the relay answers
// it where it is relayed, its token given back by release first.
func (s *Sim) only(ctx context.Context, r *Request, res Resource, plain Answer, view View,
	release func()) (Answer, bool) {
	rule := s.reads.Queries.Only.V
	switch rule.Support {
	case profile.Refused:
		return s.queryRefusal(rule.Refusal, r, plain), false
	case profile.Served:
	default:
		return plain, false
	}
	members, err := jsondoc.Members(res.Body)
	i := jsondoc.Index(members, "Members")
	switch {
	case err != nil:
		return plain, false
	case i < 0:
		return s.queryRefusal(rule.Refusal, r, plain), false
	}
	array := res.Body[members[i].Value.Start:members[i].Value.End]
	spans, err := jsondoc.Elements(array)
	if err != nil || len(spans) != 1 {
		return plain, false
	}
	member := array[spans[0].Start:spans[0].End]
	path, ok := redfish.Reference(member)
	if !ok {
		return s.derived(r.Path, plain, member), false
	}
	one, ok := s.reads.From.Resource(path)
	rl := s.relayOf(path)
	own, held, mine := s.heldAt(path, view)
	switch {
	case mine && !held:
		return plain, false
	case mine:
		return s.derived(path, plain, own), false
	case !ok:
		return plain, false
	case rl != nil && !rl.Open(view.Machine):
		return s.notReady(rl, view.Machine), false
	case rl != nil:
		release()
		return rl.Relay(ctx, &Request{Method: http.MethodGet, Path: path, frozen: r.frozen}, view), true
	}
	one, touched, _, _ := s.asServed(path, one, view)
	a := answerOf(one)
	a.Pinned = len(touched) > 0
	return a, false
}

// derived is plain, the answer at path, with body in place of its own, which is no longer the one its ETag names: the
// body repeats no tag either where the family says that a body repeats the tag its head gives.
func (s *Sim) derived(path string, plain Answer, body []byte) Answer {
	plain.Header = slices.DeleteFunc(plain.Header, func(h wire.Header) bool { return strings.EqualFold(h.Name, "ETag") })
	if s.inBody(path) {
		body = withoutMember(body, tagName)
	}
	plain.Body = body
	return plain
}

// derive applies the parameters of q, each by its rule in the profile, to the resource res of type typ. A body the
// readers refuse, a name given twice in it say, is answered as captured.
func (s *Sim) derive(r *Request, res Resource, plain Answer, pinned []string, q redfish.Query,
	typ string, view View) Answer {
	rules := s.reads.Queries
	ex := expansion(rules, typ)
	if q.Expand != nil && (ex.Levels == 0 || q.Expand.Levels > ex.Levels) {
		return s.queryRefusal(ex.Refusal, r, plain)
	}
	if q.Select != nil && rules.Select.V.Support == profile.Refused {
		return s.queryRefusal(rules.Select.V.Refusal, r, plain)
	}
	ts := rules.TopSkip.V
	asked := q.Top != nil || q.Skip != nil
	if asked && ts.Support == profile.Refused {
		return s.queryRefusal(ts.Refusal, r, plain)
	}
	windowed := asked && ts.Support == profile.Served
	if windowed && q.Top != nil && ts.Most > 0 && *q.Top > ts.Most {
		return s.queryRefusal(rules.Range.V, r, plain)
	}
	members, err := jsondoc.Members(res.Body)
	if err != nil {
		return plain
	}
	if windowed && jsondoc.Index(members, "Members") < 0 {
		return s.queryRefusal(ts.Refusal, r, plain)
	}
	body, applied, next := res.Body, windowed, -1 // next is where the next page starts, or -1 for none
	if size := rules.PerPage[typ].V; windowed || size > 0 {
		var changed bool
		body, next, changed = s.window(r, res.Body, members, q, windowed, size, view)
		applied = applied || changed
	}
	if q.Select != nil && rules.Select.V.Support == profile.Served {
		if body, err = selected(body, q.Select, rules.Select.V.Paths, true); err != nil {
			return plain
		}
		applied = true
		plain.Pinned = plain.Pinned && slices.ContainsFunc(pinned, func(p string) bool {
			return selects(q.Select, rules.Select.V.Paths, p)
		})
	}
	switch {
	case next >= 0:
		body = linked(body, own(res.Body, r.Path), next)
	case applied:
		body = withoutMember(body, linkName)
	}
	if r.RawQuery != "" && applied && len(body) > s.reads.Bounds.Bytes {
		s.reads.Bounded()
		return s.queryRefusal(ex.Refusal, r, plain)
	}
	if q.Expand != nil && q.Expand.Levels > 0 {
		return s.expanded(r, plain, body, *q.Expand, typ, ex, view)
	}
	if !applied && q.Expand == nil {
		return plain
	}
	return s.derived(r.Path, plain, body)
}

// expanded is the answer to the expand e of body, a resource of type typ, written in parts.
func (s *Sim) expanded(r *Request, plain Answer, body []byte, e redfish.Expand, typ string, ex profile.Expansion,
	view View) Answer {
	if ex.Checked && !s.checked(typ) {
		return s.queryRefusal(ex.Refusal, r, plain)
	}
	if s.inBody(r.Path) {
		body = withoutMember(body, tagName)
	}
	parts, inlined, err := s.inline(body, e, typ, ex.Checked, view)
	switch {
	case errors.Is(err, redfish.ErrExpandLimit):
		s.reads.Bounded()
		return s.queryRefusal(ex.Refusal, r, plain)
	case errors.Is(err, errUnresolved):
		return s.queryRefusal(ex.Refusal, r, plain)
	case err != nil:
		return plain
	}
	a := s.derived(r.Path, plain, nil)
	a.Parts, a.Pinned = parts, a.Pinned || inlined
	return a
}

// takeToken takes a token for an answer to a query, waiting for one while ctx and the slots' patience last, and gives
// what returns it.
func (s *Sim) takeToken(ctx context.Context) (func(), bool) {
	sl := s.reads.Expanding
	if sl == nil {
		return func() {}, true
	}
	release := sync.OnceFunc(func() { <-sl.tokens })
	select {
	case sl.tokens <- struct{}{}:
		return release, true
	default:
	}
	if sl.waiting.Add(1) > int64(waitersPerToken*cap(sl.tokens)) {
		sl.waiting.Add(-1)
		return nil, false
	}
	defer sl.waiting.Add(-1)
	t := sl.wall.NewTimer(sl.patience)
	defer t.Stop()
	select {
	case sl.tokens <- struct{}{}:
		return release, true
	case <-ctx.Done():
	case <-t.C():
	}
	return nil, false
}

// inline is body, a resource of type typ, with the references e takes inlined, a resource of a relayed
// controller expanded no further below it than its relay's profile serves for typ. Where checked is set, every
// reference taken must name a captured object. Where there is a view each body inlined is as the pins and then
// the machine as of view make it, and pinned says whether a pin applied to any; a resource a relay owns is inlined
// in that relay's not-ready form while it is shut.
func (s *Sim) inline(body []byte, e redfish.Expand, typ string, checked bool, view View) (parts [][]byte,
	pinned bool, err error) {
	rd := s.reads
	unresolved, shown := false, view.Machine != nil
	parts, err = redfish.Inline(body, e, func(path string, _ int) ([]byte, int, bool) {
		rl := s.relayOf(path)
		if shown && rl != nil && !rl.Open(view.Machine) {
			return s.notReady(rl, view.Machine).Body, 0, true
		}
		if shown {
			if b, held, mine := s.heldAt(path, view); mine {
				unresolved = unresolved || !held && checked
				return b, e.Levels, held
			}
		}
		res, ok := rd.From.Resource(path)
		if ok && shown {
			var touched []string
			res, touched, _, _ = s.asServed(path, res, view)
			pinned = pinned || len(touched) > 0
		}
		switch {
		case checked && (!ok || !jsondoc.IsObject(res.Body)):
			unresolved = true
			return nil, 0, false
		case !ok:
			b, ok := rd.From.NotReady(path)
			return b, 0, ok
		case rl != nil:
			return res.Body, expansion(rl.Queries(), typ).Levels, true
		}
		return res.Body, e.Levels, true
	}, rd.Bounds)
	if err == nil && unresolved {
		err = errUnresolved
	}
	return parts, pinned, err
}

// selects says whether a $select of names, which reach within members where paths is set, takes what the pointer
// names: the member it lies in, or a path within that member that holds it or that it holds. Annotations of the
// resource are always taken.
func selects(names []string, paths bool, pointer string) bool {
	tokens, ok := jsondoc.Tokens(pointer)
	if !ok || len(tokens) == 0 {
		return false
	}
	if strings.HasPrefix(tokens[0], "@odata.") {
		return true
	}
	for _, n := range names {
		want := []string{n}
		if paths {
			want = strings.Split(n, "/")
		}
		k := min(len(want), len(tokens))
		if slices.Equal(want[:k], tokens[:k]) {
			return true
		}
	}
	return false
}

// checked says whether the expands of resources of type typ this controller's capture holds are each the one its
// resource's bodies build, with counters that may have advanced, and there is one.
func (s *Sim) checked(typ string) bool {
	s.checks.mu.Lock()
	defer s.checks.mu.Unlock()
	if ok, known := s.checks.by[typ]; known {
		return ok
	}
	if s.checks.by == nil {
		s.checks.by = map[string]bool{}
	}
	ok := s.rebuilt(typ)
	s.checks.by[typ] = ok
	return ok
}

func (s *Sim) rebuilt(typ string) bool {
	held := 0
	for _, c := range s.reads.From.Expands() {
		res, ok := s.reads.From.Resource(c.Path)
		q, err := redfish.ParseQuery(c.Query)
		if !ok || res.Defect || c.Answer.Status/100 != 2 || redfish.ResourceTypeOf(res.Body) != typ || err != nil ||
			q.Expand == nil {
			continue
		}
		parts, _, err := s.inline(res.Body, *q.Expand, typ, true, View{}) // the bodies as captured, as the expand was
		if errors.Is(err, redfish.ErrExpandLimit) {
			s.reads.Bounded()
		}
		if err != nil || !reproduces(slices.Concat(parts...), c.Answer.Body) {
			return false
		}
		held++
	}
	return held > 0
}

// window is body, a collection with members, with its Members cut to those $skip and $top take, counting the
// members of the captured pages its nextLink leads to, when the profile serves them, and to the page size where
// it pages the collection, those left out as of view left out of them. It gives where the next page starts when the
// page size left members out, else -1, and whether it changed the body or took a window. A skip past the end of a
// paged collection leaves its last member.
func (s *Sim) window(r *Request, body []byte, members []jsondoc.Member, q redfish.Query, windowed bool,
	page int, view View) ([]byte, int, bool) {
	i := jsondoc.Index(members, "Members")
	if i < 0 {
		return body, -1, false
	}
	array := members[i].Value
	spans, err := jsondoc.Elements(body[array.Start:array.End])
	if err != nil || len(spans) == 0 {
		return body, -1, false
	}
	items := make([][]byte, len(spans))
	for k, sp := range spans {
		items[k] = body[array.Start+sp.Start : array.Start+sp.End]
	}
	if l := jsondoc.Index(members, linkName); windowed && l >= 0 {
		// The link counts the members captured before it, those the binding left out of this page among them.
		before := len(items)
		if c, ok := s.src.Captured(r.Path); ok && s.binding != nil && s.binding.Drops {
			before = len(memberItems(c.Body))
		}
		link := body[members[l].Value.Start:members[l].Value.End]
		joined := s.pages(r.Path, own(body, r.Path), link, slices.Clip(items), before)
		for _, it := range joined[len(items):] {
			if s.unlisting(memberID(it), view.Machine) == 0 {
				items = append(items, it)
			}
		}
	}
	n := len(items)
	skip, size := 0, n
	if windowed && q.Skip != nil {
		skip = *q.Skip
	}
	if windowed && q.Top != nil {
		size = *q.Top
	}
	if page > 0 {
		size = min(size, page)
	}
	from := min(skip, n)
	if page > 0 && skip >= n {
		from, size = n-1, 1
	}
	to := from + min(size, n-from)
	next := -1
	if page > 0 && to < n {
		next = to
	}
	if from == 0 && to == n && n == len(spans) {
		return body, next, windowed || next >= 0
	}
	var kept []byte
	switch {
	case to <= from:
	case to <= len(spans):
		kept = body[array.Start+spans[from].Start : array.Start+spans[to-1].End]
	default:
		sep := []byte(",")
		if len(spans) > 1 {
			sep = body[array.Start+spans[0].End : array.Start+spans[1].Start]
		}
		kept = bytes.Join(items[from:to], sep)
	}
	first, last := array.Start+spans[0].Start, array.Start+spans[len(spans)-1].End
	return slices.Concat(body[:first], kept, body[last:]), next, true
}

// pages are items followed by the members of each captured page link leads to in turn: a page of the collection at
// own, captured at path with $skip alone, at the count of the members captured before it, before of them before the
// first. They stop at the first link that is not one, and within the bounds of an expansion.
func (s *Sim) pages(path, own string, link []byte, items [][]byte, before int) [][]byte {
	if InSessions(path, s.sessions) {
		return items
	}
	size := 0
	for _, it := range items {
		size += len(it)
	}
	for range maxPages {
		tok, err := jsontext.NewDecoder(bytes.NewReader(link)).ReadToken()
		if err != nil || tok.Kind() != '"' {
			break
		}
		target, raw, _ := strings.Cut(tok.String(), "?")
		q, err := redfish.ParseQuery(raw)
		if strings.TrimSuffix(target, "/") != strings.TrimSuffix(own, "/") || err != nil || q.Skip == nil ||
			*q.Skip != before || strings.Contains(raw, "&") {
			break
		}
		res, ok := s.reads.From.Asked(path, raw)
		if !ok || res.Status/100 != 2 {
			break
		}
		more := memberItems(res.Body)
		if len(more) == 0 || len(items)+len(more) > s.reads.Bounds.Bodies {
			break
		}
		for _, it := range more {
			size += len(it)
		}
		items = append(items, more...)
		before += len(more)
		if size > s.reads.Bounds.Bytes {
			break
		}
		if link, ok = topLevel(res.Body, linkName); !ok {
			break
		}
	}
	return items
}

// chain is the members of the collection captured at path, those of its first page and of each captured page its link
// leads to in turn, and whether it was captured in more than one page.
func (s *Sim) chain(path string) ([][]byte, bool) {
	res, ok := s.src.Captured(path)
	if !ok || res.Status/100 != 2 || s.reads == nil {
		return nil, false
	}
	link, ok := topLevel(res.Body, linkName)
	if !ok {
		return nil, false
	}
	first := memberItems(res.Body)
	all := s.pages(path, own(res.Body, path), link, first, len(first))
	return all, len(all) > len(first)
}

// own is the path a collection names itself by, which its next-page link starts with.
func own(body []byte, path string) string {
	if f, err := jsondoc.Fields(body, "/@odata.id"); err == nil && f["/@odata.id"].Count == 1 &&
		strings.HasPrefix(f["/@odata.id"].Text, "/") {
		return f["/@odata.id"].Text
	}
	return strings.TrimSuffix(path, "/")
}

// linked is body with a nextLink to the page of the collection at path that starts at member next, in place of the
// one it holds or else after its count or, without one, after its Members.
func linked(body []byte, path string, next int) []byte {
	members, err := jsondoc.Members(body)
	if err != nil {
		return body
	}
	link, err := jsontext.AppendQuote(nil, path+"?$skip="+strconv.Itoa(next))
	if err != nil {
		return body
	}
	if i := jsondoc.Index(members, linkName); i >= 0 {
		v := members[i].Value
		return slices.Concat(body[:v.Start], link, body[v.End:])
	}
	i := jsondoc.Index(members, "Members@odata.count")
	if i < 0 {
		i = jsondoc.Index(members, "Members")
	}
	if i < 0 {
		return body
	}
	end := members[i].Value.End
	return slices.Concat(body[:end], []byte(`,"`+linkName+`":`), link, body[end:])
}

// withoutMember is body without its top-level member name, where it has one, and the comma that set it off.
func withoutMember(body []byte, name string) []byte {
	members, err := jsondoc.Members(body)
	i := jsondoc.Index(members, name)
	if err != nil || i < 0 {
		return body
	}
	from, to := members[i].Key.Start, members[i].Value.End
	switch {
	case i > 0:
		from = members[i-1].Value.End
	case len(members) > 1:
		to = members[1].Key.Start
	}
	return slices.Concat(body[:from], body[to:])
}

// selected is body with the members named and, at the top, the @odata ones, in the order and the bytes written,
// joined without space. Where paths is set, a name a/b keeps b within a, an object. The body is read once, in place.
func selected(body []byte, names []string, paths, top bool) ([]byte, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(body))
	out, err := pick(dec, body, selectionOf(names, paths), top)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, jsondoc.ErrShape
	}
	return out, nil
}

// selection is what a $select keeps of an object: the members it names whole, and what it keeps within others.
type selection struct {
	whole  map[string]bool
	within map[string]*selection
}

func selectionOf(names []string, paths bool) *selection {
	fresh := func() *selection { return &selection{whole: map[string]bool{}, within: map[string]*selection{}} }
	root := fresh()
	for _, n := range names {
		segs := []string{n}
		if paths {
			segs = strings.Split(n, "/")
		}
		at := root
		for _, seg := range segs[:len(segs)-1] {
			if at.within[seg] == nil {
				at.within[seg] = fresh()
			}
			at = at.within[seg]
		}
		at.whole[segs[len(segs)-1]] = true
	}
	return root
}

// pick reads the object dec is at, within body, as what sel keeps of it, and at the top its @odata members too.
func pick(dec *jsontext.Decoder, body []byte, sel *selection, top bool) ([]byte, error) {
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return nil, jsondoc.ErrShape
	}
	out := []byte{'{'}
	for dec.PeekKind() != '}' {
		before := int(dec.InputOffset())
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, jsondoc.ErrShape
		}
		keyEnd := int(dec.InputOffset())
		key := body[before+bytes.IndexByte(body[before:keyEnd], '"') : keyEnd]
		name := tok.String()
		var v []byte
		switch {
		case sel.whole[name] || top && strings.HasPrefix(name, "@odata."):
			raw, err := dec.ReadValue()
			if err != nil {
				return nil, jsondoc.ErrShape
			}
			end := int(dec.InputOffset())
			v = body[end-len(raw) : end]
		case sel.within[name] != nil && dec.PeekKind() == '{':
			if v, err = pick(dec, body, sel.within[name], false); err != nil {
				return nil, err
			}
			if len(v) == 2 {
				continue
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return nil, jsondoc.ErrShape
			}
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(out, key...)
		out = append(out, ':')
		out = append(out, v...)
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, jsondoc.ErrShape
	}
	return append(out, '}'), nil
}
