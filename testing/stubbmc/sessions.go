// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/wire"
)

const (
	sessionColl = rootPath + "/SessionService/Sessions"
	tokenPrefix = "stub-session-token-"
)

// sessionStore holds the live sessions; the server's lock guards it.
type sessionStore struct {
	cfg    *Sessions
	issued int // sessions created so far, which numbers the next
	live   []*session
}

type session struct {
	id       string
	lastUsed time.Time
}

// expire removes every session not used within the idle time; with none set, sessions stay.
func (st *sessionStore) expire(now time.Time) {
	if st.cfg.Idle == 0 {
		return
	}
	st.live = slices.DeleteFunc(st.live, func(x *session) bool { return now.Sub(x.lastUsed) >= st.cfg.Idle })
}

// use restarts the idle time of the session a token belongs to, and reports whether it is live.
func (st *sessionStore) use(token string, now time.Time) bool {
	id, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok {
		return false
	}
	x := st.find(id)
	if x != nil {
		x.lastUsed = now
	}
	return x != nil
}

func (st *sessionStore) find(id string) *session {
	for _, x := range st.live {
		if x.id == id {
			return x
		}
	}
	return nil
}

func isCreate(method, target string) bool {
	p, _ := splitTarget(target)
	return method == "POST" && trimSlash(p) == sessionColl
}

func inCollection(target string) bool {
	p, _ := splitTarget(target)
	p = trimSlash(p)
	return p == sessionColl || strings.HasPrefix(p, sessionColl+"/")
}

type sessionDoc struct {
	ODataID  string `json:"@odata.id"`
	ID       string `json:"Id"`
	UserName string
}

func (s *Server) doc(x *session) sessionDoc {
	return sessionDoc{ODataID: sessionColl + "/" + x.id, ID: x.id, UserName: s.script.Auth.User}
}

// serveSessions answers a request under the session collection that no rule took. It requires
// s.mu held.
func (s *Server) serveSessions(method, target string, body []byte, arrived time.Time) answer {
	p, _ := splitTarget(target)
	p = trimSlash(p)
	readOnly := method == "GET" || method == "HEAD"
	if p == sessionColl {
		switch {
		case method == "POST":
			return s.createSession(body, arrived)
		case readOnly:
			return s.listSessions()
		}
		return answer{resp: plain(405, wire.Header{Name: "Allow", Value: "GET, HEAD, POST"})}
	}
	x := s.sessions.find(strings.TrimPrefix(p, sessionColl+"/"))
	switch {
	case x == nil:
		return answer{resp: plain(404)}
	case readOnly:
		return answer{resp: jsonResponse(200, s.doc(x))}
	case method != "DELETE":
		return answer{resp: plain(405, wire.Header{Name: "Allow", Value: "GET, HEAD, DELETE"})}
	}
	switch s.sessions.cfg.Delete {
	case DeleteOK:
		s.sessions.live = slices.DeleteFunc(s.sessions.live, func(y *session) bool { return y == x })
		return answer{resp: plain(204)}
	case DeleteFail:
		return answer{resp: plain(500)}
	}
	return answer{fault: FaultHang}
}

func (s *Server) listSessions() answer {
	type member struct {
		ID string `json:"@odata.id"`
	}
	coll := struct {
		ODataID string `json:"@odata.id"`
		Members []member
	}{ODataID: sessionColl, Members: []member{}}
	for _, x := range s.sessions.live {
		coll.Members = append(coll.Members, member{sessionColl + "/" + x.id})
	}
	return answer{resp: jsonResponse(200, coll)}
}

// createSession starts the idle time at the request's arrival, as every later use does.
func (s *Server) createSession(body []byte, arrived time.Time) answer {
	st, a := s.sessions, s.script.Auth
	// Keys are matched exactly: encoding/json would accept "username", which a BMC need not.
	var fields map[string]any
	_ = json.Unmarshal(body, &fields)
	if fields["UserName"] != a.User || fields["Password"] != a.Password {
		return answer{resp: unauthorised()}
	}
	if st.cfg.Cap != nil && len(st.live) >= *st.cfg.Cap {
		return answer{script: st.cfg.Refusal}
	}
	st.issued++
	x := &session{id: strconv.Itoa(st.issued), lastUsed: arrived}
	st.live = append(st.live, x)
	location := sessionColl + "/" + x.id
	if st.cfg.Location == LocationAbsolute {
		location = "https://" + s.addr + location
	}
	resp := jsonResponse(201, s.doc(x))
	resp.Headers = append([]wire.Header{
		{Name: "X-Auth-Token", Value: tokenPrefix + x.id},
		{Name: "Location", Value: location},
	}, resp.Headers...)
	return answer{resp: resp}
}

func jsonResponse(status int, v any) *wire.Response {
	body, _ := json.Marshal(v) // the values are plain structs of strings
	return resource(status, "application/json", body)
}
