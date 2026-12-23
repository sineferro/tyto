// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// redfishRoot is the service root.
const redfishRoot = "/redfish/v1"

const (
	standardSessions = redfishRoot + "/SessionService/Sessions"
	systems          = redfishRoot + "/Systems/"
)

// answer is one answered request of the input: a record in memory, n its index, or a capture directory's line.
type answer struct {
	rec *answerer.Record
	n   int
	req *capdir.Request
}

// place is where a refusal of the answer points: its record's index, or its request's seq.
func (a answer) place() string {
	if a.rec != nil {
		return "record index " + strconv.Itoa(a.n)
	}
	return "request seq " + strconv.Itoa(a.req.Seq)
}

func (a answer) url() string {
	if a.rec != nil {
		return a.rec.Path
	}
	return a.req.URL
}

func (a answer) status() int {
	if a.rec != nil {
		return a.rec.Status
	}
	return a.req.Status
}

func (a answer) headers() []answerer.Header {
	if a.rec != nil {
		return slices.Clone(a.rec.Headers)
	}
	out := make([]answerer.Header, len(a.req.RespHeaders))
	for i, h := range a.req.RespHeaders {
		out[i] = answerer.Header{Name: h[0], Value: h[1]}
	}
	return out
}

// merged says whether a header arrived more than once.
func (a answer) merged(headers []answerer.Header) bool { return repeated(headers) }

func repeated(headers []answerer.Header) bool {
	seen := make(map[string]bool, len(headers))
	for _, h := range headers {
		name := strings.ToLower(h.Name)
		if seen[name] {
			return true
		}
		seen[name] = true
	}
	return false
}

// probeLine is a probe of a capture directory and, if it was sent and answered, its line.
type probeLine struct {
	id      capdir.ProbeID
	target  string
	outcome capdir.Outcome
	req     *capdir.Request
}

type builder struct {
	family, label string
	families      profile.Table // the families the rules come from; none, those built into tyto
	lim           Limits
	dir           *capdir.Dir // nil for records
	answers       []answer
	probes        []probeLine
	made          map[answer]Resource      // what each answer made, so its body is read and its headers held once
	defects       map[string]redfish.Fault // the declared defects, by path and, for one answer alone, query
	broke         map[string]bool          // each declaration an answer broke the declared way
	keep          bool                     // whether an undeclared broken body is kept, as Options.Undeclared
	undeclared    map[queryKey]redfish.Fault
}

// probeLines holds each probe to the line it names: a sent probe's line is a probe line of its own, aimed at its
// target, that no other probe names.
func (b *builder) probeLines() error {
	taken := map[int]bool{}
	for n, p := range b.dir.Probes {
		at := "probes.jsonl line " + strconv.Itoa(n+1)
		line := probeLine{id: p.ID, target: p.Target, outcome: p.Outcome}
		if p.Seq != nil {
			i, ok := slices.BinarySearchFunc(b.dir.Requests, *p.Seq, func(r capdir.Request, seq int) int {
				return cmp.Compare(r.Seq, seq)
			})
			if !ok || taken[*p.Seq] {
				return placed(ErrProbeSeq, at)
			}
			r := &b.dir.Requests[i]
			if path, _, _ := Split(r.URL); r.Phase != capdir.PhaseProbe || path != p.Target {
				return placed(ErrProbeLine, at)
			}
			taken[*p.Seq] = true
			if r.Status != 0 {
				line.req = r
			}
		}
		b.probes = append(b.probes, line)
	}
	return nil
}

// facts are the members a kept resource is read for, by its kept path.
type facts map[string]map[string]redfish.Field

func (b *builder) build() (*Store, Report, error) {
	last, queries, err := b.index()
	if err != nil {
		return nil, Report{}, err
	}
	s := &Store{aliases: map[string]string{}, queries: map[queryKey]Resource{}, family: b.family}
	if err := b.pair(last, s.aliases); err != nil {
		return nil, Report{}, err
	}
	paths := make([]string, 0, len(last))
	for p := range last {
		if _, aliased := s.aliases[p]; !aliased {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var rep Report
	found := facts{}
	for _, p := range paths {
		r, err := b.resource(last[p])
		if err != nil {
			return nil, Report{}, err
		}
		if r.Status/100 != 2 {
			s.failures = append(s.failures, r)
			continue
		}
		if r.Controller == answerer.Unknown {
			rep.Unknown++
		}
		if ptrs := b.pointersFor(p); ptrs != nil && r.Defect == "" {
			if f, err := redfish.Fields(r.Body, ptrs...); err == nil {
				found[p] = f
			}
		}
		s.resources = append(s.resources, r)
	}
	for _, k := range slices.SortedFunc(maps.Keys(queries), byQuery) {
		r, err := b.resource(queries[k])
		if err != nil {
			return nil, Report{}, err
		}
		if r.Status/100 == 2 && r.Controller == answerer.Unknown {
			rep.Unknown++
		}
		s.queries[k] = r
	}
	for _, p := range b.probes {
		probe := Probe{ID: p.id, Target: p.target, Outcome: p.outcome}
		if p.req != nil {
			probe.Tag = sentTag(p.req.ReqHeaders)
			r, err := b.resource(answer{req: p.req})
			if err != nil {
				return nil, Report{}, err
			}
			probe.Answer = &r
		}
		s.probes = append(s.probes, probe)
	}
	s.hostState = hostState(found)
	if b.dir != nil {
		rep.Stop, rep.Taken = b.dir.Capture.Stop, b.dir.Capture.Start
		if rep.Stop != capdir.StopComplete {
			rep.Warnings = append(rep.Warnings, Warning{Kind: Incomplete, Stop: rep.Stop})
		}
	}
	if w, ok := b.platformKey(s, found); ok {
		rep.Warnings = append(rep.Warnings, w)
	}
	for at := range b.defects {
		if !b.broke[at] {
			return nil, Report{}, ErrDefect
		}
	}
	rep.Undeclared = b.needed()
	s.defects = maps.Clone(b.defects)
	return s, rep, nil
}

func byQuery(a, b queryKey) int {
	return cmp.Or(strings.Compare(a.path, b.path), strings.Compare(a.query, b.query))
}

// sentTag is the one If-None-Match among a request's headers, or none.
func sentTag(hs [][2]string) string {
	tag, n := "", 0
	for _, h := range hs {
		if strings.EqualFold(h[0], "If-None-Match") {
			tag, n = h[1], n+1
		}
	}
	if n != 1 {
		return ""
	}
	return tag
}

// index is the last answer of each path the drop rules keep, and of each path with a query. A fragment is no
// resource, and nor is a session the crawler made, which is dead by the time the capture is read.
func (b *builder) index() (last map[string]answer, queries map[queryKey]answer, err error) {
	last, queries = map[string]answer{}, map[queryKey]answer{}
	for _, a := range b.answers {
		u := a.url()
		if strings.Contains(u, "#") {
			continue
		}
		if path, query, ok := Split(u); ok {
			queries[queryKey{path, query}] = a
		} else {
			last[u] = a
		}
	}
	collections, err := b.sessions(last)
	if err != nil {
		return nil, nil, err
	}
	dead := func(u string) bool {
		return slices.ContainsFunc(collections, func(c string) bool { return redfish.SessionChild(u, c) })
	}
	maps.DeleteFunc(last, func(p string, _ answer) bool { return dead(p) })
	maps.DeleteFunc(queries, func(_ queryKey, a answer) bool { return dead(a.url()) })
	return last, queries, nil
}

// maxPath is the longest path an answer may be kept under.
const maxPath = 1024

// sessions are the collections whose direct children are the sessions the crawler made: the standard one, and the one
// the root's Links.Sessions names as redfish.NamedSessions judges it.
func (b *builder) sessions(last map[string]answer) ([]string, error) {
	out := []string{standardSessions}
	a, ok := rootAnswer(last)
	if !ok {
		return out, nil
	}
	root, err := b.resource(a)
	if err != nil {
		return out, err
	}
	if root.Defect != "" {
		// A defect is served as captured and read for nothing else, and the root's links are read.
		return out, placed(ErrRoot, a.place())
	}
	var failed error
	named, ok := redfish.NamedSessions(root.Body, func(p string) ([]byte, bool) {
		c, ok := last[p]
		if !ok || c.status()/100 != 2 || failed != nil {
			return nil, false
		}
		r, err := b.resource(c)
		failed = err
		return r.Body, err == nil && r.Defect == ""
	})
	if failed != nil || !ok {
		return out, failed
	}
	return append(out, named), nil
}

// rootAnswer is the service root's answer: its unslashed form's when that answered, else its slashed form's.
func rootAnswer(last map[string]answer) (answer, bool) {
	for _, p := range []string{redfishRoot, redfishRoot + "/"} {
		if a, ok := last[p]; ok && a.status()/100 == 2 {
			return a, true
		}
	}
	return answer{}, false
}

// pair finds the paths answered, both with and without a trailing slash, and records the form it drops as an alias of
// the form it keeps. The service root keeps its unslashed form; another pair keeps the form the root's links use, the
// unslashed one when they use both or neither. A form that failed beside one that answered is no pair.
func (b *builder) pair(last map[string]answer, aliases map[string]string) error {
	var plain []string
	for p, a := range last {
		if base, ok := strings.CutSuffix(p, "/"); ok && base != "" && !strings.HasSuffix(base, "/") && a.status()/100 == 2 {
			if other, ok := last[base]; ok && other.status()/100 == 2 {
				plain = append(plain, base)
			}
		}
	}
	if len(plain) == 0 {
		return nil
	}
	var slashed, unslashed map[string]bool
	for _, base := range plain {
		if base == redfishRoot {
			aliases[base+"/"] = base
			continue
		}
		if slashed == nil {
			var err error
			if slashed, unslashed, err = b.rootLinks(last); err != nil {
				return err
			}
		}
		if slashed[base] && !unslashed[base] {
			aliases[base] = base + "/"
		} else {
			aliases[base+"/"] = base
		}
	}
	return nil
}

// rootCaps are the importer's own caps on the service root's links, and the bytes of them it holds.
var rootCaps = struct {
	links int
	bytes int64
}{redfish.DefaultMaxLinks, redfish.DefaultMaxLinkBytes}

// rootLinks are the targets the service root links, by whether it writes each with a trailing slash. The root's own
// @odata.id is no link of it. A link to another service names no path here, so needs no test. The root is read under
// the caps its capture recorded, counted as the capture tool counts them, and one passing them is refused: so is a
// capture that stopped at its link caps with the root alone over them. A cap recorded above the importer's own is
// read as the importer's.
func (b *builder) rootLinks(last map[string]answer) (slashed, unslashed map[string]bool, err error) {
	slashed, unslashed = map[string]bool{}, map[string]bool{}
	a, ok := rootAnswer(last)
	if !ok {
		return slashed, unslashed, nil
	}
	r, err := b.resource(a)
	if err != nil {
		return nil, nil, err
	}
	most, room := rootCaps.links, rootCaps.bytes
	if b.dir != nil {
		// The caps a capture records never raise the importer's own, which bound what it holds of the root.
		recorded := b.dir.Capture.Limits
		most, room = min(cmp.Or(recorded.MaxLinks, most), most), min(cmp.Or(recorded.MaxLinkBytes, room), room)
	}
	// One past the caps, so that a root passing them shows.
	doc, err := redfish.Parse(r.Body, most+1, room+1)
	if err != nil {
		return nil, nil, placed(ErrRoot, a.place())
	}
	var held int64
	for _, l := range doc.Links {
		held += int64(len(l.Pointer) + len(l.Raw) + len(redfish.ParseRef(l.Raw).Key))
	}
	if len(doc.Links) > most || held > room {
		return nil, nil, ErrLimit
	}
	for _, l := range doc.Links {
		if ref := redfish.ParseRef(l.Raw); l.Pointer != "/@odata.id" {
			key, _, _ := Split(ref.Key)
			if ref.Slash {
				slashed[key] = true
			} else {
				unslashed[key] = true
			}
		}
	}
	return slashed, unslashed, nil
}

// resource is the answer as the store keeps it, made once however many places keep it. A record gives up
// its headers to it, so they are held once.
func (b *builder) resource(a answer) (Resource, error) {
	if r, ok := b.made[a]; ok {
		return r, nil
	}
	path, query, _ := Split(a.url())
	r := Resource{Path: path, Query: query, Status: a.status(), Headers: a.headers()}
	for _, h := range r.Headers {
		if !wire.Writable(h.Name, h.Value) {
			return Resource{}, placed(ErrHeader, a.place())
		}
	}
	r.Merged = a.merged(r.Headers)
	switch {
	case a.rec != nil:
		r.Body = a.rec.Body
	case a.req.Body != nil:
		var err error
		if r.Body, err = b.dir.Body(*a.req); errors.Is(err, capdir.ErrLimit) {
			return Resource{}, err
		} else if err != nil {
			return Resource{}, placed(ErrBodyFile, a.place())
		}
		r.Coding = a.req.Body.Coding
	}
	if a.req != nil {
		t := a.req.Timing
		r.Timing = &t
		r.Escaped = slices.Clone(a.req.RawHeaders)
	}
	var err error
	if r.Defect, err = b.strict(path, query, r.Body); errors.Is(err, ErrStrict) {
		return Resource{}, placed(err, a.place())
	} else if err != nil {
		return Resource{}, err
	}
	fp := b.rules().Fingerprint
	r.Controller = answerer.Answering(fp, r.Headers)
	switch {
	case r.Defect != "":
		r.Form = FormOther
		if r.Status/100 == 2 {
			r.Form = ""
		}
	case r.Status/100 == 2:
		r.Generated = answerer.Generated(fp, path, r.Headers, r.Body)
		r.Truncated = truncated(path, r.Body)
	default:
		r.Form = formOf(r.Headers, r.Body)
	}
	if b.made == nil {
		b.made = map[answer]Resource{}
	}
	b.made[a] = r
	if a.rec != nil {
		a.rec.Headers = nil
	}
	return r, nil
}

// strict is the fault of the answer at path with query, as strictBody holds its body to the declaration that covers it,
// and marks that declaration held by an answer broken the declared way. Where undeclared bodies are kept, one that no
// declaration covers and that breaks one way alone is that fault, noted for needed.
func (b *builder) strict(path, query string, body []byte) (redfish.Fault, error) {
	at, declared := covering(path, query, b.defects)
	if !declared && b.keep && redfish.Refused(body) {
		f, ok := redfish.StrictFault(body, b.lim.Body)
		if !ok {
			return "", ErrStrict
		}
		if b.undeclared == nil {
			b.undeclared = map[queryKey]redfish.Fault{}
		}
		b.undeclared[queryKey{path, query}] = f
		return f, nil
	}
	f, err := strictBody(body, b.defects[at], b.lim.Body)
	if declared && f != "" {
		if b.broke == nil {
			b.broke = map[string]bool{}
		}
		b.broke[at] = true
	}
	return f, err
}

// needed is the declarations the undeclared broken answers need: one of the path where its bare answer is broken, which
// covers its queries broken the same way, and one of each other answer alone, as a query's names it before the path's.
func (b *builder) needed() []Undeclared {
	byAt := map[string]*Undeclared{}
	for k, f := range b.undeclared {
		at := k.path
		if bare, ok := b.undeclared[queryKey{k.path, ""}]; !ok || bare != f {
			at += "?" + k.query
		}
		if byAt[at] == nil {
			byAt[at] = &Undeclared{At: at, Breaks: f}
		}
		byAt[at].Answers++
	}
	var out []Undeclared
	for _, at := range slices.Sorted(maps.Keys(byAt)) {
		out = append(out, *byAt[at])
	}
	return out
}

// covering is the declaration that covers the answer at path with query: the one that names its query, else the one
// that names its path. One that names a query covers that answer alone, as a parent's expand that inlines a broken
// member is named.
func covering(path, query string, declared map[string]redfish.Fault) (string, bool) {
	if query != "" {
		if _, ok := declared[path+"?"+query]; ok {
			return path + "?" + query, true
		}
	}
	_, ok := declared[path]
	return path, ok
}

// strictBody refuses a body that is JSON but that the strict decode refuses: a name given twice at any depth, or text
// that is not UTF-8. A body that is no JSON is kept as it is, for a BMC's error page is one. A body a declaration of
// the fault want covers may break that way alone, and that fault is returned; the decode that tells it reads nothing
// out of the body.
func strictBody(body []byte, want redfish.Fault, most int) (redfish.Fault, error) {
	switch {
	case !redfish.Refused(body):
		return "", nil
	case want == "":
		// The fault, where the body has one alone, is the defect a declaration would name.
		if got, ok := redfish.StrictFault(body, most); ok {
			return "", fmt.Errorf("%w, the fault %s", ErrStrict, got)
		}
		return "", ErrStrict
	}
	if got, ok := redfish.StrictFault(body, most); ok && got == want {
		return want, nil
	}
	return "", ErrDefect
}

func logPath(path string) bool {
	seg := strings.Split(strings.TrimSuffix(path, "/"), "/")
	n := len(seg)
	return n >= 3 && seg[n-1] == "Entries" && seg[n-3] == "LogServices"
}

func truncated(path string, body []byte) bool {
	byPath := logPath(path)
	if !byPath && !bytes.Contains(body, []byte("LogEntryCollection")) {
		return false
	}
	doc, err := redfish.Parse(body, 0, 0)
	if err != nil {
		return false
	}
	return (byPath || strings.HasPrefix(doc.Type, "#LogEntryCollection.")) && doc.Count != nil && *doc.Count > doc.Members
}

// formOf is the class of a failure's body, by its media type, read the same whatever the body claims to be.
func formOf(headers []answerer.Header, body []byte) BodyClass {
	if len(bytes.TrimSpace(body)) == 0 {
		return FormEmpty
	}
	var media string
	for _, h := range headers {
		if strings.EqualFold(h.Name, "Content-Type") {
			media, _, _ = strings.Cut(h.Value, ";")
			media = strings.ToLower(strings.TrimSpace(media))
			break
		}
	}
	switch {
	case media == "text/html":
		return FormHTML
	case media == "text/plain":
		return FormText
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		if f, err := redfish.Fields(body, "/error"); err == nil && f["/error"].Count > 0 {
			return FormRedfish
		}
	}
	return FormOther
}

// pointersFor are the members a resource at path is read for: a system's PowerState, and the members the family's key
// is read from.
func (b *builder) pointersFor(path string) []string {
	path = strings.TrimSuffix(path, "/")
	var out []string
	if rest, ok := strings.CutPrefix(path, systems); ok && rest != "" && !strings.Contains(rest, "/") {
		out = append(out, "/PowerState")
	}
	for _, s := range b.sources() {
		if p, ok := b.rules().Roles[s.Role]; ok && p == path {
			out = append(out, s.Pointer)
		}
	}
	return out
}

// powerStates are the values of PowerState the schema defines.
var powerStates = []string{"On", "Off", "PoweringOn", "PoweringOff", "Paused"}

// hostState maps each system to its PowerState, given once as one of the schema's values.
func hostState(found facts) map[string]string {
	out := map[string]string{}
	for p, f := range found {
		if ps := f["/PowerState"]; ps.Count == 1 && ps.IsText && slices.Contains(powerStates, ps.Text) {
			out[p] = ps.Text
		}
	}
	return out
}
