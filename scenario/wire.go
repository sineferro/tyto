// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/format/scenariofile"
)

// reply is an answer to judge: a Redfish answer, or a run of the client, which alone has an exit.
type reply struct {
	status, exit int
	head         http.Header
	body         []byte
}

// sess is a logged-in session of a run, and the ETags it has read.
type sess struct {
	r         *play
	token, at string
	etags     map[string]string
}

// maxAnswer is the most bytes of one answer the engine reads.
const maxAnswer = 1 << 20

const sessions = "/redfish/v1/SessionService/Sessions"

var (
	// ErrOverCap is the error of an answer past the cap on what is read of one.
	ErrOverCap = errors.New("scenario: an answer is over its cap")
	// ErrUnread is the error of an answer whose body could not be read.
	ErrUnread = errors.New("scenario: an answer could not be read")
	// ErrTimeout is what a client returns, wrapped or not, when its run outlived its time.
	ErrTimeout = errors.New("scenario: a client run timed out")
)

// Answer is what a service answered: its status, headers and body.
type Answer struct {
	Status int
	Head   http.Header
	Body   []byte
}

// Send is one request and its answer, the body read under the cap.
func Send(ctx context.Context, c *http.Client, base, method, path, body string, h http.Header) (Answer, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return Answer{}, err
	}
	for k, vs := range h {
		req.Header[k] = vs
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return Answer{}, ErrUnread
	case len(b) > maxAnswer:
		return Answer{}, ErrOverCap
	}
	return Answer{Status: resp.StatusCode, Head: resp.Header, Body: b}, nil
}

// wire is the failure of a send: an answer over its cap, or any other, which says nothing of what it was.
func wire(err error) Failure {
	if errors.Is(err, ErrOverCap) {
		return bad("bound exceeded")
	}
	return bad("transport")
}

// open reads the root unauthenticated, as the consumers do, and logs in.
func (r *play) open(ctx context.Context, l Login) (*sess, Failure) {
	c, base := r.t.Client, r.t.Redfish
	if _, err := Send(ctx, c, base, "GET", "/redfish/v1/", "", nil); err != nil {
		return nil, wire(err)
	}
	body, err := json.Marshal(map[string]string{"UserName": l.User, "Password": l.Password})
	if err != nil {
		return nil, bad("login")
	}
	a, err := Send(ctx, c, base, "POST", sessions, string(body), nil)
	if err != nil {
		return nil, wire(err)
	}
	token, at := a.Head.Get("X-Auth-Token"), a.Head.Get("Location")
	if a.Status != http.StatusCreated || token == "" || !scenariofile.PathOK(at) {
		if a.Status == http.StatusCreated {
			abandon(ctx, c, base, l, a, token, at)
		}
		return nil, bad("login")
	}
	return &sess{r: r, token: token, at: at, etags: map[string]string{}}, Failure{}
}

// abandon ends a session the service made but the engine cannot use: a created one with no token or no usable
// Location. It is found by its Location, else by the id of its answer, and ended with its token, else with the login.
func abandon(ctx context.Context, c *http.Client, base string, l Login, a Answer, token, at string) {
	if !scenariofile.PathOK(at) {
		var created struct {
			ID string `json:"@odata.id"`
		}
		if json.Unmarshal(a.Body, &created) != nil || !scenariofile.PathOK(created.ID) {
			return
		}
		at = created.ID
	}
	h := http.Header{}
	if token != "" {
		h.Set("X-Auth-Token", token)
	} else {
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(l.User+":"+l.Password)))
	}
	ended(ctx, c, base, at, h)
}

// close logs out, whatever ended the session, a cancelled context and a panic included.
func (s *sess) close(ctx context.Context) {
	ended(ctx, s.r.t.Client, s.r.t.Redfish, s.at, http.Header{"X-Auth-Token": {s.token}})
}

// logoutTime is how long a session's end may take. It outlives the run's context, so that a cancelled run still logs
// out, and so needs a bound of its own: a service that takes the request and never answers would hold the run for good.
const logoutTime = time.Second

// ended deletes the session at, within logoutTime, whatever ended the run.
func ended(ctx context.Context, c *http.Client, base, at string, h http.Header) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logoutTime)
	defer cancel()
	_, _ = Send(ctx, c, base, "DELETE", at, "", h)
}

// pathText substitutes into a path and checks it.
func (r *play) pathText(p string) (string, bool) {
	s, ok := r.text(p)
	return s, ok && scenariofile.PathOK(s)
}

// filled is the body v as encoded, its placeholders filled in.
func (r *play) filled(v any) ([]byte, Failure) {
	b, settled, err := scenariofile.EncodeBody(v, r.lookup)
	switch {
	case errors.Is(err, scenariofile.ErrBodyBound):
		return nil, bad("bound exceeded")
	case !settled:
		return nil, bad("substitution")
	}
	return b, Failure{}
}

// login is what a step logs in with, its placeholders filled in.
func (r *play) login(l scenariofile.Login) (Login, bool) {
	if l.Admin {
		return r.t.Admin, true
	}
	user, ok1 := r.text(l.User)
	pass, ok2 := r.text(l.Password)
	return Login{User: user, Password: pass}, ok1 && ok2 && len(user) <= maxText && len(pass) <= maxText
}

func (r *play) session(ctx context.Context, se *scenariofile.Session) Failure {
	l, ok := r.login(se.Login)
	if !ok {
		return bad("substitution")
	}
	s, f := r.open(ctx, l)
	if f.Why != "" {
		return f
	}
	defer s.close(ctx)
	for i := range se.Requests {
		if f := r.request(ctx, s, &se.Requests[i]); f.Why != "" {
			f.Request = i
			return f
		}
	}
	return Failure{}
}

// request sends one request, or one for each element of its each.
func (r *play) request(ctx context.Context, s *sess, rq *scenariofile.Request) Failure {
	items := []*string{nil}
	if rq.Each != nil {
		list, f := r.items(rq.Each)
		if f.Why != "" {
			return f
		}
		items = items[:0]
		for i := range list {
			items = append(items, &list[i])
		}
	}
	for _, it := range items {
		r.item = it
		a, own, f := r.exchange(ctx, s, rq)
		if f.Why == "" {
			// A request with no expect must be answered ok: an answer that is not is not passed over unseen.
			want := rq.Expect
			if want == nil {
				want = &scenariofile.Expect{Outcome: "ok"}
			}
			if why, idx := r.judge(ctx, want, a, own); why != "" {
				f = failed(why, idx)
			} else {
				f = r.save(rq.Save, a)
			}
		}
		r.item = nil
		if f.Why != "" {
			return f
		}
	}
	return Failure{}
}

// items are the strings of an each: the saved list's elements, or what the pointer picks out of each.
func (r *play) items(e *scenariofile.Each) ([]string, Failure) {
	sv, ok := r.saved[e.In]
	if !ok || sv.raw == nil {
		return nil, bad("substitution")
	}
	spans, err := jsondoc.Elements(sv.raw)
	if err != nil {
		return nil, bad("substitution")
	}
	if len(spans) > maxEach {
		return nil, bad("bound exceeded")
	}
	out := make([]string, 0, len(spans))
	for _, sp := range spans {
		v := sv.raw[sp.Start:sp.End]
		if e.Pick != "" {
			if v, ok = valueAt(v, e.Pick); !ok {
				return nil, bad("substitution")
			}
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			return nil, bad("substitution")
		}
		out = append(out, s)
	}
	return out, Failure{}
}

// exchange sends a request and returns its answer and the path it went to. Each request, each element of an each and
// each poll counts against the run's bound.
func (r *play) exchange(ctx context.Context, s *sess, rq *scenariofile.Request) (reply, string, Failure) {
	if r.requests++; r.requests > maxRunRequests {
		return reply{}, "", bad("bound exceeded")
	}
	path, ok := r.pathText(rq.Path)
	if !ok {
		return reply{}, "", bad("substitution")
	}
	var body []byte
	if rq.Body.Set {
		var f Failure
		if body, f = r.filled(rq.Body.V); f.Why != "" {
			return reply{}, "", f
		}
	}
	h := http.Header{"X-Auth-Token": {s.token}}
	switch {
	case rq.Match.Own || rq.Match.Path != "":
		of := path
		if rq.Match.Path != "" {
			if of, ok = r.pathText(rq.Match.Path); !ok {
				return reply{}, "", bad("substitution")
			}
		}
		if s.etags[of] == "" {
			return reply{}, "", bad("match")
		}
		h.Set("If-Match", s.etags[of])
	case rq.Method != http.MethodDelete:
		h.Set("If-None-Match", "1")
	}
	a, err := Send(ctx, r.t.Client, r.t.Redfish, rq.Method, path, string(body), h)
	if err != nil {
		return reply{}, "", wire(err)
	}
	// A read keeps the tag of the resource; so does a write that was taken and answers with the one it left.
	if tag := a.Head.Get("ETag"); tag != "" && (rq.Method == http.MethodGet || a.Status/100 == 2) {
		s.etags[path] = tag
	}
	return reply{status: a.Status, head: a.Head, body: a.Body}, path, Failure{}
}

// save keeps what a request or a run of the client saved of its answer, within the bounds on what a run holds.
func (r *play) save(list []scenariofile.Save, a reply) Failure {
	for _, sv := range list {
		var s saved
		size := 0
		switch {
		case sv.At != "":
			raw, ok := valueAt(a.body, sv.At)
			if !ok {
				return bad("save")
			}
			s.raw, size = slices.Clone(raw), len(raw)
		case sv.Header != "":
			if a.head.Get(sv.Header) == "" {
				return bad("save")
			}
			s.raw, _ = json.Marshal(a.head.Get(sv.Header))
			size = len(s.raw)
		default:
			s.answer, size = &reply{status: a.status, body: slices.Clone(a.body)}, len(a.body)
		}
		if f := r.keep(sv.Name, s, size); f.Why != "" {
			return f
		}
	}
	return Failure{}
}

// keep saves s of size bytes under name.
func (r *play) keep(name string, s saved, size int) Failure {
	if size > maxSaved || r.kept+size > maxSavedAll {
		return bad("bound exceeded")
	}
	r.kept += size
	r.saved[name] = s
	return Failure{}
}

// tool runs the client its step names once.
func (r *play) tool(ctx context.Context, t *scenariofile.Client) Failure {
	client := r.t.Clients[t.Name]
	if t.Tool != "" {
		client = r.t.Tools[t.Tool]
	}
	if client == nil || r.t.ClientAddr == "" {
		return bad("unavailable")
	}
	args := make([]string, len(t.Args))
	for i, a := range t.Args {
		s, ok := r.arg(a)
		if !ok {
			return bad("substitution")
		}
		args[i] = s
	}
	call := Call{Addr: r.t.ClientAddr, Login: r.t.Admin, Auth: "Basic"}
	if t.Data.Set {
		b, f := r.filled(t.Data.V)
		if f.Why != "" {
			return f
		}
		call.Data = string(b)
	}
	switch t.Auth {
	case "session":
		call.Auth = "Session"
	case "token":
		tok, ok := r.tokenArg(t.Token)
		if !ok {
			return bad("substitution")
		}
		call.Token = tok
	}
	if t.Login != nil {
		var ok bool
		if call.Login, ok = r.login(*t.Login); !ok {
			return bad("substitution")
		}
	}
	ran, err := client.Run(ctx, call, args...)
	switch {
	case errors.Is(err, ErrTimeout):
		return bad("timeout")
	case err != nil:
		return bad("transport")
	case ran.Cut || len(ran.Out) > maxRan || len(ran.Err) > maxRan:
		return bad("bound exceeded")
	}
	a := reply{exit: ran.Exit, status: ran.Status, body: ran.Out}
	// A run with no expect must succeed, as a request with none must be answered ok.
	want := t.Expect
	if want == nil {
		want = &scenariofile.Expect{Exit: "0"}
	}
	if why, idx := r.judge(ctx, want, a, ""); why != "" {
		return failed(why, idx)
	}
	return r.save(t.Save, a)
}

// word is a substituted positional that is no path: a name or an id.
var word = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)

// arg substitutes into an argument of the client. A literal one was checked when the scenario was read. One that held
// a placeholder must not now begin with a dash, hold a URL, or be anything but a path under /redfish or a word: a saved
// value must never become an option, or send the client, and the login it carries, to another service.
func (r *play) arg(a string) (string, bool) {
	s, ok := r.text(a)
	if !ok || s == "" || len(s) > maxText || strings.Contains(s, "://") {
		return "", false
	}
	return s, s == a || !strings.HasPrefix(s, "-") && (scenariofile.PathOK(s) || word.MatchString(s))
}

// tokenArg substitutes into a session token, which is any text but a dash-led one or a URL.
func (r *play) tokenArg(a string) (string, bool) {
	s, ok := r.text(a)
	return s, ok && s != "" && len(s) <= maxText && !strings.Contains(s, "://") && (s == a || !strings.HasPrefix(s, "-"))
}
