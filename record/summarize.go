// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
)

const (
	// slowMs is how long an answer takes for its path to be listed slow.
	slowMs = 1000
	// flowWindow is how many requests, polls aside, a flow takes before its first anchor and after its last.
	flowWindow = 3
	// maxPropertyBody is the largest stored PATCH body read for its property names.
	maxPropertyBody = 1 << 20
	// maxPropertyDepth and maxProperties bound the property names read from one body.
	maxPropertyDepth = 64
	maxProperties    = 512
)

// maxEndpoints and maxConnections bound the distinct endpoints and connections a summary holds; a trace past either
// is refused. Variables, so a test may lower them.
var (
	maxEndpoints   = 1 << 16
	maxConnections = 1 << 20
)

// Summarize is tyto record summarize, given its one argument, the trace directory.
func Summarize(env Env, args []string) error {
	if len(args) != 1 {
		return exit.Usagef("summarize takes one trace directory")
	}
	rep, err := summarize(args[0])
	if err != nil {
		return exit.Usagef("the trace is not one the proxy writes, or passes a summary's bounds")
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	_, err = env.Stdout.Write(append(data, '\n'))
	return err
}

type spread struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func spreadOf(v []float64) spread {
	if len(v) == 0 {
		return spread{}
	}
	slices.Sort(v)
	at := func(p float64) float64 { return v[int(math.Ceil(p/100*float64(len(v))))-1] }
	return spread{at(50), at(95), at(99), v[len(v)-1]}
}

type endpoint struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Count  int            `json:"count"`
	Status map[string]int `json:"status"`
	TTFB   spread         `json:"ttfb"`
	Dur    spread         `json:"dur"`
}

type cadence struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Count    int    `json:"count"`
	Interval spread `json:"interval"`
}

type counted struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Count  int    `json:"count"`
}

type patchedPath struct {
	Path       string   `json:"path"`
	Count      int      `json:"count"`
	Properties []string `json:"properties"`
}

type flowStep struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Kind   string `json:"kind,omitempty"`
	Count  int    `json:"count"`
}

type flow struct {
	Steps []flowStep `json:"steps"`
}

type errorCount struct {
	Status int    `json:"status"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Count  int    `json:"count"`
}

type slowPath struct {
	Method string  `json:"method"`
	Path   string  `json:"path"`
	MaxMs  float64 `json:"maxMs"`
}

// summary is the report summarize writes. Lines the proxy sent itself are left out of every figure.
type summary struct {
	Summary     int              `json:"summary"`
	Marked      bool             `json:"marked"`
	Sanitized   *trace.Sanitized `json:"sanitized"`
	Endpoints   []endpoint       `json:"endpoints"`
	Cadence     []cadence        `json:"cadence"`
	Actions     []counted        `json:"actions"`
	Patched     []patchedPath    `json:"patched"`
	Flows       []flow           `json:"flows"`
	Concurrency struct {
		MaxConnections  int `json:"maxConnections"`
		SessionsCreated int `json:"sessionsCreated"`
		SessionRequests int `json:"sessionRequests"`
		BasicRequests   int `json:"basicRequests"`
	} `json:"concurrency"`
	Protocol struct {
		Expand        int       `json:"expand"`
		Conditional   int       `json:"conditional"`
		ETags         int       `json:"etags"`
		SSE           int       `json:"sse"`
		Subscriptions int       `json:"subscriptions"`
		AbsoluteLinks []counted `json:"absoluteLinks"`
	} `json:"protocol"`
	Errors []errorCount `json:"errors"`
	Slow   []slowPath   `json:"slow"`
}

// arrival is what a request leaves behind once its line is read: a few figures, never the line.
type arrival struct {
	t    float64
	seq  int
	ep   int
	kind uint8
}

const (
	kindNone uint8 = iota
	kindUpload
	kindAction
	kindPoll
)

var kindNames = [...]string{"", "upload", "action", "poll"}

// tally is one endpoint's figures as the lines are read.
type tally struct {
	method, path string
	count, abs   int
	status       map[string]int
	ttfb, dur    []float64
	maxDur       float64
	props        map[string]bool
	patches      int
}

type survey struct {
	root     *os.Root
	sum      *summary
	index    map[[2]string]int
	eps      []*tally
	arrivals []arrival
	spans    map[int][2]float64
	errs     map[errorCount]int
}

func summarize(dir string) (*summary, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := atrest.OpenRegular(root, trace.File, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rd, err := trace.NewReader(f, trace.DefaultLimits)
	if err != nil {
		return nil, err
	}
	s := &survey{root: root, sum: &summary{Summary: 1, Sanitized: rd.Header().Sanitized},
		index: map[[2]string]int{}, spans: map[int][2]float64{}, errs: map[errorCount]int{}}
	if info, err := root.Lstat(marker.Name); err == nil && !info.IsDir() {
		s.sum.Marked = true
	}
	for {
		l, err := rd.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := s.add(l); err != nil {
			return nil, err
		}
	}
	s.finish()
	return s.sum, nil
}

func (s *survey) add(l trace.Line) error {
	if err := s.sidecarsWhole(l); err != nil {
		return err
	}
	if l.Origin == trace.OriginProxy {
		return nil
	}
	k := [2]string{string(l.Method), string(l.Path)}
	i, ok := s.index[k]
	if !ok {
		if len(s.eps) == maxEndpoints {
			return errors.New("record: the trace holds more endpoints than a summary takes")
		}
		i = len(s.eps)
		s.index[k] = i
		s.eps = append(s.eps, &tally{method: k[0], path: k[1], status: map[string]int{}})
	}
	e := s.eps[i]
	e.count++
	e.abs += l.AbsIDs
	if l.Status.Failure != "" {
		e.status[l.Status.Failure]++
	} else {
		e.status[strconv.Itoa(l.Status.Code)]++
		e.ttfb, e.dur = append(e.ttfb, l.TTFBMs), append(e.dur, l.DurMs)
		e.maxDur = max(e.maxDur, l.DurMs)
		if l.Status.Code >= 400 {
			s.errs[errorCount{Status: l.Status.Code, Method: k[0], Path: k[1]}]++
		}
	}
	if k[0] == "PATCH" {
		if err := s.patched(e, l); err != nil {
			return err
		}
	}
	s.arrivals = append(s.arrivals, arrival{t: l.T, seq: l.Seq, ep: i, kind: lineKind(l)})
	end := l.T + l.DurMs/1000
	if sp, ok := s.spans[l.Conn]; ok {
		s.spans[l.Conn] = [2]float64{min(sp[0], l.T), max(sp[1], end)}
	} else if len(s.spans) == maxConnections {
		return errors.New("record: the trace holds more connections than a summary takes")
	} else {
		s.spans[l.Conn] = [2]float64{l.T, end}
	}
	s.protocol(l)
	return nil
}

// sidecarsWhole refuses a line whose sidecar is not of the length the line says.
func (s *survey) sidecarsWhole(l trace.Line) error {
	whole := func(file string, n int64) error {
		info, err := s.root.Lstat(file)
		if err != nil || info.Size() != n {
			return errors.New("record: a sidecar is not as its line says")
		}
		return nil
	}
	for _, b := range []*trace.Body{l.ReqBody, l.RespBody} {
		if b == nil {
			continue
		}
		if b.File != "" {
			if err := whole(b.File, b.Stored); err != nil {
				return err
			}
		}
		for _, p := range b.Parts {
			if p.File != "" {
				if err := whole(p.File, p.Len); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// patched counts a PATCH, and takes the property names of its body when it is stored whole and within bounds.
func (s *survey) patched(e *tally, l trace.Line) error {
	e.patches++
	if e.props == nil {
		e.props = map[string]bool{}
	}
	b := l.ReqBody
	if b == nil || b.File == "" || b.Stored != b.Len || b.Len > maxPropertyBody {
		return nil
	}
	data, err := trace.ReadBody(s.root, b, maxPropertyBody)
	if err != nil {
		return errors.New("record: a sidecar is not as its line says")
	}
	for _, p := range propertyPaths(data) {
		if len(e.props) < maxProperties && !e.props[p] {
			e.props[p] = true
		}
	}
	return nil
}

// propertyPaths are the paths of a JSON body's members whose values are not objects, member names joined by "/",
// arrays entered without an index; none for a body that is not JSON. They are bounded in depth and count.
func propertyPaths(data []byte) []string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	out := map[string]bool{}
	var walk func(v any, prefix string, top bool, depth int)
	walk = func(v any, prefix string, top bool, depth int) {
		if depth > maxPropertyDepth {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				p := k
				if !top {
					p = prefix + "/" + k
				}
				if _, nested := x[k].(map[string]any); !nested && len(out) < maxProperties {
					out[p] = true
				}
				walk(x[k], p, false, depth+1)
			}
		case []any:
			for _, e := range x {
				walk(e, prefix, top, depth+1)
			}
		}
	}
	walk(v, "", true, 0)
	return slices.Sorted(maps.Keys(out))
}

func lineKind(l trace.Line) uint8 {
	switch {
	case l.ReqBody != nil && (l.ReqBody.Reason == trace.ReasonUpload || len(l.ReqBody.Parts) > 0):
		return kindUpload
	case isAction(l):
		return kindAction
	case l.TaskOf != 0:
		return kindPoll
	}
	return kindNone
}

func isAction(l trace.Line) bool {
	return string(l.Method) == "POST" && slices.Contains(strings.Split(string(l.Path), "/"), "Actions")
}

func (s *survey) protocol(l trace.Line) {
	c, p := &s.sum.Concurrency, &s.sum.Protocol
	answered2xx := l.Status.Failure == "" && l.Status.Code >= 200 && l.Status.Code <= 299
	path, ours := judgedPath(string(l.RawPath))
	if string(l.Method) == "POST" && ours && strings.TrimSuffix(path, "/") == sessionPath && answered2xx {
		c.SessionsCreated++
	}
	switch l.Auth {
	case "session":
		c.SessionRequests++
	case "basic":
		c.BasicRequests++
	}
	if slices.ContainsFunc(l.Query, func(q trace.Param) bool { return q.Name == "$expand" }) {
		p.Expand++
	}
	if l.ReqHeaders.IfMatch || l.ReqHeaders.IfNoneMatch {
		p.Conditional++
	}
	if l.RespHeaders.ETag {
		p.ETags++
	}
	if b := l.RespBody; b != nil {
		media, _, _ := strings.Cut(string(b.Type), ";")
		if strings.EqualFold(strings.TrimSpace(media), "text/event-stream") {
			p.SSE++
		}
	}
	if string(l.Method) == "POST" && strings.HasSuffix(strings.TrimSuffix(string(l.Path), "/"), "/EventService/Subscriptions") &&
		answered2xx {
		p.Subscriptions++
	}
}

func (s *survey) finish() {
	r := s.sum
	r.Endpoints, r.Cadence, r.Actions, r.Patched = []endpoint{}, []cadence{}, []counted{}, []patchedPath{}
	r.Errors, r.Slow, r.Protocol.AbsoluteLinks = []errorCount{}, []slowPath{}, []counted{}
	slices.SortStableFunc(s.arrivals, func(a, b arrival) int { return cmp.Or(cmp.Compare(a.t, b.t), cmp.Compare(a.seq, b.seq)) })
	times := make([][]float64, len(s.eps))
	for _, a := range s.arrivals {
		times[a.ep] = append(times[a.ep], a.t)
	}
	actions := map[int]int{}
	for _, a := range s.arrivals {
		if a.kind == kindAction {
			actions[a.ep]++
		}
	}
	for i, e := range s.eps {
		r.Endpoints = append(r.Endpoints, endpoint{e.method, e.path, e.count, e.status, spreadOf(e.ttfb), spreadOf(e.dur)})
		if t := times[i]; len(t) > 1 {
			iv := make([]float64, len(t)-1)
			for j := range iv {
				iv[j] = t[j+1] - t[j]
			}
			r.Cadence = append(r.Cadence, cadence{e.method, e.path, e.count, spreadOf(iv)})
		}
		if n := actions[i]; n > 0 {
			r.Actions = append(r.Actions, counted{e.method, e.path, n})
		}
		if e.patches > 0 {
			r.Patched = append(r.Patched, patchedPath{e.path, e.patches, slices.Sorted(maps.Keys(e.props))})
			if r.Patched[len(r.Patched)-1].Properties == nil {
				r.Patched[len(r.Patched)-1].Properties = []string{}
			}
		}
		if e.abs > 0 {
			r.Protocol.AbsoluteLinks = append(r.Protocol.AbsoluteLinks, counted{e.method, e.path, e.abs})
		}
		if e.maxDur >= slowMs {
			r.Slow = append(r.Slow, slowPath{e.method, e.path, e.maxDur})
		}
	}
	byKey := func(m1, p1, m2, p2 string) int { return cmp.Or(strings.Compare(p1, p2), strings.Compare(m1, m2)) }
	slices.SortFunc(r.Endpoints, func(a, b endpoint) int { return byKey(a.Method, a.Path, b.Method, b.Path) })
	slices.SortFunc(r.Cadence, func(a, b cadence) int { return byKey(a.Method, a.Path, b.Method, b.Path) })
	slices.SortFunc(r.Actions, func(a, b counted) int { return byKey(a.Method, a.Path, b.Method, b.Path) })
	slices.SortFunc(r.Patched, func(a, b patchedPath) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(r.Protocol.AbsoluteLinks, func(a, b counted) int { return byKey(a.Method, a.Path, b.Method, b.Path) })
	slices.SortFunc(r.Slow, func(a, b slowPath) int { return byKey(a.Method, a.Path, b.Method, b.Path) })
	for e, n := range s.errs {
		e.Count = n
		r.Errors = append(r.Errors, e)
	}
	slices.SortFunc(r.Errors, func(a, b errorCount) int {
		return cmp.Or(cmp.Compare(a.Status, b.Status), strings.Compare(a.Method, b.Method), strings.Compare(a.Path, b.Path))
	})
	r.Concurrency.MaxConnections = maxOverlap(s.spans)
	r.Flows = s.flows()
}

// maxOverlap is the most connection spans open at once; a span that ends as another begins does not overlap it.
func maxOverlap(spans map[int][2]float64) int {
	type edge struct {
		t     float64
		delta int
	}
	var edges []edge
	for _, sp := range spans {
		edges = append(edges, edge{sp[0], 1}, edge{sp[1], -1})
	}
	slices.SortFunc(edges, func(a, b edge) int { return cmp.Or(cmp.Compare(a.t, b.t), cmp.Compare(a.delta, b.delta)) })
	most, open := 0, 0
	for _, e := range edges {
		open += e.delta
		most = max(most, open)
	}
	return most
}

// flows are the requests around each upload or action: flowWindow requests, polls aside, before the first anchor
// and after the last anchor or poll, anchors within each other's window making one flow; consecutive requests to
// one endpoint of one kind are one step.
func (s *survey) flows() []flow {
	out := []flow{}
	as := s.arrivals
	last := -1
	for i, a := range as {
		if i <= last || a.kind != kindUpload && a.kind != kindAction {
			continue
		}
		start, n := i, 0
		for j := i - 1; j > last && n < flowWindow; j-- {
			start = j
			if as[j].kind != kindPoll {
				n++
			}
		}
		end, n := i, 0
		for j := i + 1; j < len(as) && n < flowWindow; j++ {
			end = j
			if as[j].kind == kindNone {
				n++
			} else {
				n = 0
			}
		}
		var steps []flowStep
		for _, x := range as[start : end+1] {
			e := s.eps[x.ep]
			if k := len(steps) - 1; k >= 0 && steps[k].Method == e.method && steps[k].Path == e.path &&
				steps[k].Kind == kindNames[x.kind] {
				steps[k].Count++
				continue
			}
			steps = append(steps, flowStep{e.method, e.path, kindNames[x.kind], 1})
		}
		out = append(out, flow{steps})
		last = end
	}
	return out
}
