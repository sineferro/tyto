// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"time"

	"github.com/sineferro/tyto/internal/wire"
)

// route is what the head of a request decides: who answers it. The body is read before the
// answer is built, since the session service answers from it.
type route struct {
	idx       int            // the request's place in the log
	own       *wire.Response // the stub refuses it
	rule      *Rule
	service   bool // the session service answers
	wantsBody bool
	hold      time.Duration // the tree's answer waits this long before its status line
}

type answer struct {
	resp   *wire.Response // sent whole; a HEAD gets only its head
	hold   time.Duration  // waited out on the injected clock before resp is sent
	script *Respond       // played with its timing, cut short by fault
	fault  Fault
	raw    *Raw
}

// admit logs a request and routes it under one lock, so concurrent requests see ordinals in log
// order. A request the log has no room for is refused, with idx -1.
func (s *Server) admit(connID int, req *wire.Request) route {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	if !s.logRoom(req.Method, req.Target, req.Headers) {
		return route{idx: -1, own: plain(503)}
	}
	s.log = append(s.log, Entry{ConnID: connID, Method: req.Method, Target: req.Target, Headers: req.Headers, Arrived: now})
	s.logChanged()
	rt := route{idx: len(s.log) - 1}

	create := false
	if s.sessions != nil {
		s.sessions.expire(now)
		create = isCreate(req.Method, req.Target)
	}
	rules := s.script.Rules
	i := pickRule(rules, s.counts, req.Method, req.Target, req.Headers)
	if s.script.Auth != nil && !create && !openPath(req.Method, req.Target) && !s.authorised(req.Headers, now) &&
		(i < 0 || !rules[i].NoAuth) {
		rt.own = unauthorised()
		return rt
	}
	countMatches(rules, s.counts, req.Method, req.Target, req.Headers)
	switch {
	case i >= 0:
		rt.rule = &rules[i]
	case s.sessions != nil && inCollection(req.Target):
		rt.service, rt.wantsBody = true, create
	default:
		rt.hold = s.treeHold(now)
	}
	return rt
}

// logRoom counts a request against the log's bounds, or marks the overflow when it would pass one. It requires
// s.mu held.
func (s *Server) logRoom(method, target string, headers []wire.Header) bool {
	n := len(method) + len(target)
	for _, h := range headers {
		n += len(h.Name) + len(h.Value)
	}
	if len(s.log) >= s.lim.requests || n > s.lim.requestBytes-s.logBytes {
		s.overflow = true
		return false
	}
	s.logBytes += n
	return true
}

// treeHold is the delay of the last schedule entry whose time since Start has come; none before the first.
func (s *Server) treeHold(now time.Time) time.Duration {
	var hold time.Duration
	for _, e := range s.script.TreeDelay {
		if now.Sub(s.began) < e.From {
			break
		}
		hold = e.Delay
	}
	return hold
}

// authorised accepts a live session token or the Basic account, whichever the request offers. It
// requires s.mu held, since using a token restarts its idle time.
func (s *Server) authorised(headers []wire.Header, now time.Time) bool {
	if tok, ok := headerValue(headers, "X-Auth-Token"); ok && s.sessions != nil && s.sessions.use(tok, now) {
		return true
	}
	return s.script.Auth.authorised(headers)
}

// openPath is a read Redfish serves without credentials: GET or HEAD of one of its open paths, one
// trailing slash aside, the target as sent, so one with a query is none of them.
func openPath(method, target string) bool {
	if method != "GET" && method != "HEAD" {
		return false
	}
	switch trimSlash(target) {
	case "/redfish", rootPath, rootPath + "/$metadata", rootPath + "/odata":
		return true
	}
	return false
}

func unauthorised() *wire.Response {
	return plain(401, wire.Header{Name: "WWW-Authenticate", Value: `Basic realm="stubbmc"`})
}

func (s *Server) resolve(req *wire.Request, rt route, body []byte) answer {
	switch {
	case rt.own != nil:
		return answer{resp: rt.own}
	case rt.rule != nil && rt.rule.Raw != nil:
		return answer{raw: rt.rule.Raw}
	case rt.rule != nil && rt.rule.Func != nil:
		s.mu.Lock()
		e := s.log[rt.idx]
		s.mu.Unlock()
		r := rt.rule.Func(e)
		return answer{script: &r}
	case rt.rule != nil && rt.rule.Respond.Status != 0:
		return answer{script: &rt.rule.Respond, fault: rt.rule.Fault}
	case rt.rule != nil:
		return answer{fault: rt.rule.Fault}
	case rt.service:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.serveSessions(req.Method, req.Target, body, s.log[rt.idx].Arrived)
	}
	return answer{resp: serveTree(s.tree, req.Method, req.Target), hold: rt.hold}
}
