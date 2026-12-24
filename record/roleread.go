// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
)

type cred struct{ name, value, user string }

// open says whether a path asks for no credentials: the service root, its metadata and its OData service
// document.
func open(rawPath string) bool {
	switch rawPath {
	case "/redfish/v1", "/redfish/v1/", "/redfish/v1/$metadata", "/redfish/v1/odata":
		return true
	}
	return false
}

// credentials says whether an answer is the first sign the client's credentials are good, and what they are: a
// 201 to a session create, or a 2xx to a request with Basic credentials to a path that asks for them. With a token
// beside the Basic header, which of the two was taken is not known: the role is unknown, read with neither. A
// token whose create passed through the run started the read at that create.
func (x *exch) credentials(in *wire.Incoming) (cred, bool) {
	status, req := in.Head.Status, x.req
	if isCreate(req.Method, x.path) {
		if status != 201 {
			return cred{}, false
		}
		tokens := wire.Values(in.Head.Headers, "X-Auth-Token")
		if len(tokens) != 1 {
			return cred{}, true // which token the client took is not known
		}
		token := tokens[0]
		var user string
		if k := x.reqRec; k != nil && k.keep != nil && !k.keep.over {
			var body struct{ UserName string }
			if redfish.Strict(k.keep.b, len(k.keep.b), &body) == nil {
				user = body.UserName
			}
		}
		return cred{"X-Auth-Token", token, user}, true
	}
	lines := wire.Values(req.Headers, "Authorization")
	if len(lines) > 1 && status/100 == 2 && !open(x.path) {
		return cred{}, true // which line was taken is not known
	}
	auth, ok := wire.Get(req.Headers, "Authorization")
	scheme, rest, _ := strings.Cut(auth, " ")
	if !ok || status/100 != 2 || open(x.path) || !strings.EqualFold(scheme, "basic") {
		return cred{}, false
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	user, _, _ := strings.Cut(string(raw), ":")
	if _, ok := wire.Get(req.Headers, "X-Auth-Token"); ok {
		return cred{}, true
	}
	return cred{"Authorization", auth, user}, true
}

// startRole starts the role read, once in a run, if the answer is the first sign the credentials are good.
func (x *exch) startRole(in *wire.Incoming) {
	c, ok := x.credentials(in)
	if !ok {
		return
	}
	s := x.s
	s.mu.Lock()
	if s.roleStarted {
		s.mu.Unlock()
		return
	}
	s.roleStarted = true
	skip := s.stopping || s.authLimit || c.value == "" || c.user == ""
	if !skip {
		s.wg.Add(1)
	}
	s.mu.Unlock()
	if skip {
		s.q.pushRole(trace.RoleUnknown)
		return
	}
	go func() {
		defer s.wg.Done()
		s.q.pushRole(s.readRole(c))
	}()
	roleStarted()
}

// readRole reads the role of the account the client authenticated as, with its credentials and nothing else of
// its own: the Accounts collection, then its members, until the one named for the user. The unknown role is
// what any failure or bound gives.
func (s *server) readRole(c cred) string {
	r := &roleReader{s: s, cred: c}
	defer r.drop()
	obj, ok := r.get(AccountsPath)
	if !ok {
		return trace.RoleUnknown
	}
	links, ok := AccountMembers(bytes.NewReader(obj))
	if !ok {
		return trace.RoleUnknown
	}
	for _, link := range links {
		body, ok := r.get(link)
		if !ok {
			return trace.RoleUnknown
		}
		if role, match := AccountRole(bytes.NewReader(body), c.user); match {
			return role
		}
	}
	return trace.RoleUnknown
}

type roleReader struct {
	s    *server
	cred cred
	up   *upstream
	id   int
	stop func() bool
}

func (r *roleReader) drop() {
	if r.up == nil {
		return
	}
	r.stop()
	r.up.in.abort()
	_ = r.up.nc.Close()
	r.up = nil
}

// get reads path and records it as a line. Its body is nil when the answer is not a 2xx or is over the cap, and
// ok is false when the exchange failed, which ends the read.
func (r *roleReader) get(path string) (body []byte, ok bool) {
	if r.up != nil {
		roleRequest(path, r.up.in.poll)
	} else {
		roleRequest(path, nil)
	}
	s, ctx := r.s, r.s.roleCtx
	headers := []wire.Header{{Name: "Host", Value: s.hostHeader}, {Name: r.cred.name, Value: r.cred.value}}
	// Basic credentials go upstream only while the auth-failure limit is not reached.
	if r.cred.name == "Authorization" && s.limited() {
		return nil, false
	}
	if r.up != nil {
		// A BMC that closed the connection between answers is dialled again; a request is never sent on it.
		if ready, _ := r.up.in.poll(); ready || r.up.br.Buffered() > 0 {
			r.drop()
		}
	}
	// Each request dials at most once, so the read makes at most one connection per request it may send. None is
	// made once the run stops.
	if r.up == nil && ctx.Err() != nil {
		return nil, false
	}
	// Numbered only once it is to be sent: every number of the trace's is a line's.
	l := trace.Line{Seq: int(s.seq.Add(1)), T: s.clk.Now().Sub(s.start).Seconds(), Label: s.p.Label, Method: "GET",
		Path: trace.Text(s.tm.Path(path)), RawPath: trace.Text(path), Auth: AuthKind(headers), ReqHeaderList: fields(headers),
		RespHeaderList: []trace.Field{}, Origin: trace.OriginProxy}
	started := s.clk.Now()
	fail := func(kind string, sides ...*trace.Sidecar) ([]byte, bool) {
		l.Status = trace.Status{Failure: kind}
		if cause := context.Cause(ctx); errors.Is(cause, errDrain) {
			l.Status.Failure = trace.Timeout
		} else if cause != nil && kind != trace.TLSPin {
			l.Status.Failure = trace.Reset
		}
		s.write(l, sides...)
		r.drop()
		return nil, false
	}
	if r.up == nil {
		up, kind, _ := s.dialUpstream(ctx, nil)
		if kind != "" {
			l.Conn = int(s.connID.Add(1))
			return fail(kind)
		}
		r.up, r.id = up, int(s.connID.Add(1))
		r.stop = context.AfterFunc(ctx, func() {
			up.in.abort()
			_ = up.nc.Close()
		})
	}
	l.Conn = r.id
	u := r.up
	if wire.WriteRequestHead(u.c, &wire.Request{Method: "GET", Target: path, Proto: "HTTP/1.1", Headers: headers}) != nil {
		return fail(trace.Reset)
	}
	first := s.clk.Now()
	cnt := &counter{head: true}
	var in *wire.Incoming
	_, err := u.br.Peek(1)
	if err == nil {
		first = s.clk.Now()
		in, err = wire.RelayResponse(u.br, cnt, "GET")
	}
	cnt.head = false
	if err != nil {
		if errors.Is(err, wire.ErrMalformed) {
			return fail(trace.Malformed)
		}
		return fail(trace.Reset)
	}
	l.Status = trace.Status{Code: in.Head.Status}
	l.RespHeaderList = fields(in.Head.Headers)
	for _, i := range in.Interim {
		l.Interim = append(l.Interim, trace.Interim{Status: i.Status, Headers: fields(i.Headers)})
	}
	refused := in.Head.Status == 401 && r.cred.name == "Authorization"
	if refused {
		s.refusedLogin()
	}
	ctype, _ := wire.Get(in.Head.Headers, "Content-Type")
	// Stored to the cap, so that the line says an answer over it was cut.
	rec := s.store("bodies/"+strconv.Itoa(l.Seq)+".resp", min(s.lim.Body, MaxRoleBody), "")
	data, err := io.ReadAll(io.LimitReader(io.TeeReader(in.Body, rec), MaxRoleBody+1))
	over := len(data) > MaxRoleBody
	end := s.clk.Now()
	if err != nil {
		l.RespBody, l.RespBytes = rec.body(ctype), cnt.body
		return fail(trace.Reset, sidecars(rec)...)
	}
	l.RespBody, l.RespBytes = rec.body(ctype), cnt.body
	l.Trailers = fields(in.Trailers())
	l.TTFBMs, l.DurMs = ms(max(0, first.Sub(started))), ms(max(0, end.Sub(started)))
	s.write(l, sidecars(rec)...)
	if over || in.Close || refused {
		r.drop()
	}
	switch {
	case refused:
		return nil, false
	case over || in.Head.Status/100 != 2:
		return nil, true
	}
	return data, true
}

// counter counts the bytes of an answer's body as the relay copies them.
type counter struct {
	head bool
	body int64
}

func (c *counter) Write(p []byte) (int, error) {
	if !c.head {
		c.body += int64(len(p))
	}
	return len(p), nil
}
