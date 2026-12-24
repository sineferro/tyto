// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
)

// exch is one request through the proxy. The goroutine that runs it reads the answer and writes it to the
// client; another sends the body upstream.
type exch struct {
	c       *conn
	s       *server
	req     *wire.Request
	seq     int
	arrival time.Time
	// path is the request's path with the scheme and the run's own authority of an absolute form cut: every
	// judgment of the path reads it, and the target goes upstream and into the record as sent.
	path   string
	cl     int64
	line   trace.Line
	reqRec *recorder
	copied chan struct{} // closed once the body's copy has ended
	read   atomic.Int64  // body bytes read from the client

	mu     sync.Mutex
	upErr  bool // the request could not be written upstream
	sentAt time.Time
	place  bool // the request holds a place in the queue for its bodies
}

func fields(hs []wire.Header) []trace.Field {
	out := make([]trace.Field, len(hs))
	for i, h := range hs {
		out[i] = trace.Field{Name: trace.Text(h.Name), Value: trace.Text(h.Value)}
	}
	return out
}

// AuthKind is how a request with headers hs authenticates, as a line records it: none, basic or session.
func AuthKind(hs []wire.Header) string {
	_, token := wire.Get(hs, "X-Auth-Token")
	_, cookie := wire.Get(hs, "Cookie")
	auth, has := wire.Get(hs, "Authorization")
	switch {
	case token || cookie:
		return "session"
	case has && len(auth) >= 6 && strings.EqualFold(auth[:6], "basic "):
		return "basic"
	case has:
		return "session"
	}
	return "none"
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// forwarded is req as it goes upstream: with the upstream's authority for its Host.
func forwarded(req *wire.Request, host string) *wire.Request {
	out := *req
	out.Headers = slices.Clone(req.Headers)
	for i, h := range out.Headers {
		if strings.EqualFold(h.Name, "Host") {
			out.Headers[i] = wire.Header{Name: h.Name, Value: host, Raw: h.Name + ": " + host}
		}
	}
	out.Body = nil
	return &out
}

// handle takes one request, which wire may have refused after its request line, and says whether the
// connection goes on.
func (c *conn) handle(req *wire.Request, rerr error) bool {
	s := c.s
	if req == nil {
		return c.refuse(nil)
	}
	x := &exch{c: c, s: s, req: req, arrival: s.clk.Now(), seq: int(s.seq.Add(1)), copied: make(chan struct{})}
	s.active.Add(1)
	defer s.active.Add(-1)
	sent, query, _ := strings.Cut(req.Target, "?")
	x.path, x.cl = ownPath(sent, s.authority), req.Length
	x.line = trace.Line{Seq: x.seq, T: x.arrival.Sub(s.start).Seconds(), Label: s.p.Label, Conn: c.id,
		Method: trace.Text(req.Method), Path: trace.Text(s.tm.Path(x.path)), RawPath: trace.Text(sent),
		RawQuery: trace.Text(query), Query: QueryParams(query), Auth: AuthKind(req.Headers),
		ReqHeaderList: fields(req.Headers), RespHeaderList: []trace.Field{}}
	_, x.line.ReqHeaders.IfMatch = wire.Get(req.Headers, "If-Match")
	_, x.line.ReqHeaders.IfNoneMatch = wire.Get(req.Headers, "If-None-Match")
	_, x.line.ReqHeaders.ODataVersion = wire.Get(req.Headers, "OData-Version")
	ct, _ := wire.Get(req.Headers, "Content-Type")
	x.line.ReqHeaders.ContentType = trace.Text(ct)
	hosts := 0
	for _, h := range req.Headers {
		if strings.EqualFold(h.Name, "Host") {
			hosts++
		}
	}
	if isRelay(req.Method, req.Target, s.authority) {
		return c.refuseRelay(x)
	}
	up := forwarded(req, s.hostHeader)
	if rerr != nil || hosts != 1 || wire.WriteRequestHead(io.Discard, up) != nil {
		return c.refuse(x)
	}
	if s.limited() && credentialed(req.Method, x.path, req.Headers) {
		return x.failed(trace.RefusedAuthLimit)
	}
	arrived(x.seq)
	switch {
	case c.ctx.Err() != nil:
		return x.failed(c.lost())
	case c.up == nil:
		if kind, _ := c.connect(); kind != "" {
			if kind != trace.TLSPin && c.ctx.Err() != nil {
				kind = c.lost()
			}
			return x.failed(kind)
		}
	case c.upstreamSpoke():
		// The kept upstream closed, or spoke out of turn, as the request came: it is never sent.
		return x.failed(trace.Reset)
	}
	return x.relay(up, ct)
}

// refuse answers a request the proxy will not pass on with a 400 and ends the connection; with a request line
// read, it is recorded.
func (c *conn) refuse(x *exch) bool {
	if x != nil {
		x.line.Status = trace.Status{Failure: trace.RefusedRequest}
		c.s.write(x.line)
	}
	return c.badRequest("")
}

// relayRefusal is what a refused relay is answered with, whatever it asked for: it never quotes the request.
const relayRefusal = "this proxy relays to its upstream alone\n"

// refuseRelay answers a request that asks the proxy to reach somewhere else with a 400 and ends the connection.
func (c *conn) refuseRelay(x *exch) bool {
	x.line.Status = trace.Status{Failure: trace.RefusedRelay}
	c.s.mu.Lock()
	c.s.policy = true
	c.s.mu.Unlock()
	c.s.write(x.line)
	return c.badRequest(relayRefusal)
}

func (c *conn) badRequest(body string) bool {
	h := []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(body))}, {Name: "Connection", Value: "close"}}
	if body != "" {
		h = append(h, wire.Header{Name: "Content-Type", Value: "text/plain"})
	}
	_ = wire.WriteResponse(c.tc, &wire.Response{Status: 400, Reason: "Bad Request", Headers: h, Body: []byte(body)})
	return false
}

// failed records a request that got no answer, or a broken one, and resets the client.
func (x *exch) failed(kind string) bool {
	x.line.Status = trace.Status{Failure: kind}
	x.cut()
	x.s.write(x.line)
	x.c.reset()
	return false
}

// sendBody copies the request's body upstream as the client sends it.
func (x *exch) sendBody(u *upstream) {
	defer close(x.copied)
	body := &trackRead{r: x.req.Body, n: &x.read}
	_, err := io.CopyBuffer(u.c, io.TeeReader(body, x.reqRec), make([]byte, 32<<10))
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case body.err != nil:
		return
	case err != nil:
		x.upErr = true
		return
	}
	x.sentAt = x.s.clk.Now()
	stamped(x.seq, "sent")
}

type trackRead struct {
	r   io.Reader
	n   *atomic.Int64
	err error
}

func (t *trackRead) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n.Add(int64(n))
	if err != nil && err != io.EOF {
		t.err = err
	}
	return n, err
}

// emptyBody is what a line records of an answer that has no body.
var emptyBody = func() string {
	sum := sha256.Sum256(nil)
	return hex.EncodeToString(sum[:])
}()

// relay sends the request upstream and the answer back, records it, and says whether the connection goes on.
func (x *exch) relay(up *wire.Request, contentType string) bool {
	c, s, req, u := x.c, x.s, x.req, x.c.up
	started := s.clk.Now()
	if err := wire.WriteRequestHead(u.c, up); err != nil {
		return x.failed(c.lost())
	}
	if x.cl > 0 {
		x.reqRec = x.requestRecorder(contentType)
		if isCreate(req.Method, x.path) {
			x.reqRec.keep = &head{}
		}
		go x.sendBody(u)
	} else {
		x.sentAt = s.clk.Now()
		stamped(x.seq, "sent")
	}
	// Whether the answer came before the whole body is settled as its final head comes, before any of it reaches
	// the client, who may then send the rest: that is never read, and the connection ends with the answer. An
	// interim answer, a 100 Continue above all, comes before the body by design.
	early := false
	rw := &relayOut{c: c.tc, authority: s.authority, head: true, final: func() {
		if early = x.read.Load() < x.cl; early {
			c.in.abort()
		}
		stamped(x.seq, "answer")
	}}
	var first time.Time
	_, err := u.br.Peek(1)
	var in *wire.Incoming
	if err == nil {
		first = s.clk.Now()
		stamped(x.seq, "first")
		in, err = wire.RelayResponse(u.br, rw, req.Method)
	}
	rw.head = false
	var respRec *recorder
	var respType string
	if in != nil {
		x.answered(in, rw)
		s.countRefusal(x.req, x.path, in.Head.Status)
		respType, _ = wire.Get(in.Head.Headers, "Content-Type")
		if req.Method != "HEAD" && in.Head.Status != 204 && in.Head.Status != 304 {
			respRec = x.responseRecorder(in, respType)
			if err == nil {
				_, err = io.CopyBuffer(respRec, in.Body, make([]byte, 32<<10))
			}
		}
	}
	end := s.clk.Now()
	failure := x.classify(err, rw, in != nil)
	kept := failure == "" && in != nil && !in.Close && !s.isStopping() && !wire.Closes(req.Proto, req.Headers)
	if x.cl > 0 {
		if early || x.read.Load() < x.cl || !kept {
			// The answer came before the body, or the connection ends here: the rest of the body is never
			// read, and the copy may wait on either side, so both are ended, and the connection with them.
			kept = false
			c.in.abort()
			_ = u.nc.Close()
		}
		// A copy that has read the whole body may still be writing its last bytes: the client leaving, or the
		// run cutting the connection, closes the upstream, which ends that write. A client that fills its
		// read-ahead can no longer be seen to leave, so the upstream is closed then, and the connection ends.
		for waiting := true; waiting; {
			full, changed := c.in.full()
			if full {
				kept = false
				c.in.abort()
				_ = u.nc.Close()
				<-x.copied
				break
			}
			select {
			case <-x.copied:
				waiting = false
			case <-changed:
			}
		}
	}
	x.mu.Lock()
	upErr, sentAt := x.upErr, x.sentAt
	x.mu.Unlock()
	gone := rw.err != nil || errors.Is(context.Cause(c.ctx), errGone)

	if x.reqRec != nil {
		x.line.ReqBytes = x.reqRec.n
	}
	switch {
	case respRec != nil:
		x.line.RespBytes = rw.body
	case in != nil:
		x.line.RespBody = &trace.Body{SHA256: emptyBody, Type: trace.Text(respType)}
	}
	if in != nil {
		x.line.Trailers = fields(in.Trailers())
		if failure == "" && respRec != nil && respRec.scan != nil && !respRec.scan.noTargets {
			s.learn(respRec.scan.Paths())
		}
	}
	if respRec != nil && respRec.scan != nil {
		x.line.AbsIDs = respRec.scan.abs
	}
	x.line.Rewrites = rw.rewrites
	if !first.IsZero() && !sentAt.IsZero() {
		x.line.TTFBMs = ms(max(0, first.Sub(sentAt)))
	}
	dur := max(0, end.Sub(started))
	x.line.DurMs = ms(dur)
	x.line.ProxyMs = ms(max(0, end.Sub(x.arrival)-dur))
	if failure != "" {
		x.line.Status = trace.Status{Failure: failure}
		x.cut()
	}
	x.task(in)
	// The line takes its place before the role read starts, so the read's lines follow the answer that started it.
	x.complete(respRec, respType, contentType)
	if failure == "" && in != nil {
		x.startRole(in)
	}
	if failure != "" && !gone {
		c.reset()
		return false
	}
	return kept && !gone && !upErr
}

// complete records the bodies and hands the line to the writer, in the place its completion takes in the queue.
// A body stored waits for the disk, which no client waits on: that is done in a goroutine of its own, which the
// stop waits for.
func (x *exch) complete(respRec *recorder, respType, contentType string) {
	x.mu.Lock()
	held := x.place
	x.mu.Unlock()
	q, reqRec, cl := x.s.q, x.reqRec, x.cl
	// The place is sized for the bodies the line will name, so the trace's bytes it holds cover them. The copy has
	// ended, so the parts the splitter has closed are those it names.
	sized := x.line
	if reqRec != nil {
		sized.ReqBody = &trace.Body{Type: trace.Text(contentType)}
		if reqRec.parts != nil {
			sized.ReqBody.Parts = reqRec.parts.parts
		}
	}
	if respRec != nil {
		sized.RespBody = &trace.Body{Type: trace.Text(respType)}
	}
	place := q.reserve(x.line.T, size(&sized), held)
	// A line with no place, or a place past the queue's bytes or the trace's, is lost: what waits for its bodies
	// keeps of it only what the debug log says.
	kept := place != nil && place.gap == nil
	l := trace.Line{Seq: x.line.Seq, Conn: x.line.Conn, Status: x.line.Status}
	if kept {
		l = x.line
	}
	finish := func() {
		var req, resp *trace.Body
		if reqRec != nil {
			req = reqRec.body(contentType)
			if reqRec.n < cl {
				// Cut short: recorded at the length it declared, and flagged when any of it is stored.
				req.Len, req.Truncated = cl, req.File != ""
			}
		}
		if respRec != nil {
			resp = respRec.body(respType)
		}
		if kept {
			if req != nil {
				l.ReqBody = req
			}
			if resp != nil {
				l.RespBody = resp
			}
		}
		sides := sidecars(reqRec, respRec)
		if place == nil {
			drop(sides)
			return
		}
		q.fill(place, l, sides...)
	}
	if !reqRec.pending() && !respRec.pending() {
		finish()
		return
	}
	wg := &x.s.wg
	wg.Add(1)
	go func() {
		defer wg.Done()
		finish()
	}()
}

// cut notes the request as one the drain's end cut, when that is why it failed.
func (x *exch) cut() {
	if x.line.Status.Failure != trace.Timeout || !errors.Is(context.Cause(x.c.ctx), errDrain) {
		return
	}
	x.s.mu.Lock()
	x.s.cutSeqs = append(x.s.cutSeqs, x.seq)
	x.s.mu.Unlock()
}

// classify says how an exchange failed, "" when it did not. A client that left after the answer began leaves
// the answer's status; one that left before it is a timeout, its own. A connection the run cut is a reset.
func (x *exch) classify(err error, rw *relayOut, answered bool) string {
	cause := context.Cause(x.c.ctx)
	switch {
	case err == nil:
		return ""
	case errors.Is(cause, errCut):
		return trace.Reset
	case errors.Is(cause, errDrain):
		return trace.Timeout
	case rw.err != nil || errors.Is(cause, errGone):
		if answered {
			return ""
		}
		return trace.Timeout
	case errors.Is(err, wire.ErrMalformed):
		return trace.Malformed
	}
	return trace.Reset
}

func (x *exch) answered(in *wire.Incoming, rw *relayOut) {
	l := &x.line
	l.Status = trace.Status{Code: in.Head.Status}
	l.RespHeaderList = fields(in.Head.Headers)
	for _, i := range in.Interim {
		l.Interim = append(l.Interim, trace.Interim{Status: i.Status, Headers: fields(i.Headers)})
	}
	_, l.RespHeaders.ETag = wire.Get(in.Head.Headers, "ETag")
	ra, _ := wire.Get(in.Head.Headers, "Retry-After")
	l.RespHeaders.RetryAfter = trace.Text(ra)
	if loc, ok := wire.Get(in.Head.Headers, "Location"); ok {
		l.RespHeaders.Location = trace.Text(x.s.tm.Path(LocationPath(loc)))
	}
}

// LocationPath is a Location value without its authority, query or fragment.
func LocationPath(v string) string {
	if _, rest, ok := afterAuthority(v); ok {
		v = rest
	}
	if i := strings.IndexAny(v, "?#"); i >= 0 {
		v = v[:i]
	}
	return v
}

func (x *exch) task(in *wire.Incoming) {
	s := x.s
	s.mu.Lock()
	defer s.mu.Unlock()
	x.line.TaskOf = s.tasks.of(x.path)
	if in == nil || in.Head.Status != 202 || x.line.TaskOf != 0 {
		return
	}
	if loc, ok := wire.Get(in.Head.Headers, "Location"); ok {
		s.tasks.add(LocationPath(loc), x.seq)
	}
}

// maxTaskPath is the longest task monitor linked: a Location longer is no BMC's.
const maxTaskPath = 2 << 10

// taskTable links task monitors to the requests that made them, by a hash of the monitor's path, so a
// hostile Location costs the table no more than any other. Its zero value is empty.
type taskTable struct {
	m map[[sha256.Size]byte]int
}

func (t *taskTable) of(path string) int {
	if len(path) > maxTaskPath {
		return 0
	}
	return t.m[sha256.Sum256([]byte(path))]
}

// add links the monitor at path to seq, unless the path is too long or the table full.
func (t *taskTable) add(path string, seq int) {
	if len(path) > maxTaskPath || len(t.m) >= MaxTokens {
		return
	}
	if t.m == nil {
		t.m = map[[sha256.Size]byte]int{}
	}
	t.m[sha256.Sum256([]byte(path))] = seq
}

// responseRecorder is the recorder of an answer's body: stored to the run's cap, and scanned for links, and
// for upload targets when it is a JSON answer to a GET.
func (x *exch) responseRecorder(in *wire.Incoming, contentType string) *recorder {
	r := x.store("bodies/"+strconv.Itoa(x.seq)+".resp", x.s.lim.Body)
	media, _, _ := mime.ParseMediaType(contentType)
	json := strings.HasSuffix(media, "json")
	if contentType == "" || json {
		ok := x.req.Method == "GET" && in.Head.Status/100 == 2 && json
		r.scan = &uploadScanner{noTargets: !ok}
	}
	return r
}
