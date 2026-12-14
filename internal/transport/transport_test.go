// SPDX-License-Identifier: BSD-3-Clause

package transport_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/transport"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	coll  = "/redfish/v1/SessionService/Sessions"
	token = "stub-token-1"
)

// wireTo is a wire client to addr over dial, on a driven clock.
func wireTo(addr string, dial func(context.Context, string, string) (net.Conn, error)) *wire.Client {
	return &wire.Client{Addr: addr, Dial: dial, Clock: clock.NewDriven(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)),
		Timeout: time.Hour, MaxBody: 1 << 10}
}

// loggedIn is a guard that has named the collection, seen coll/1 created and been given token.
func loggedIn(t testing.TB) *transport.Guard {
	t.Helper()
	var g transport.Guard
	if err := errors.Join(g.SetCollection(coll), g.Created(coll+"/1")); err != nil {
		t.Fatal(err)
	}
	g.SetToken(token)
	return &g
}

func discard(_ *wire.Response, body io.Reader) error { _, err := io.Copy(io.Discard, body); return err }

func refusedByPolicy(t *testing.T, what string, err error) {
	t.Helper()
	var e *exit.Error
	if !errors.As(err, &e) || e.Kind != exit.Policy || exit.Code(err) != 4 {
		t.Errorf("%s: %v, want a refusal by policy (exit 4)", what, err)
	}
}

func allowed(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v, want it allowed", what, err)
	}
}

func TestGuard(t *testing.T) {
	t.Run("allows GET of any path and query, and no other method", func(t *testing.T) {
		var g transport.Guard
		allowed(t, "GET with a query", g.Check("GET", "/redfish/v1/Systems?$expand=.($levels=1)"))
		allowed(t, "GET outside /redfish", g.Check("GET", "/notredfish/x"))
		for _, m := range []string{"PATCH", "PUT", "HEAD", "OPTIONS", "POST", "DELETE", "TRACE", "CONNECT", "get"} {
			refusedByPolicy(t, m, g.Check(m, "/redfish/v1/Systems"))
		}
	})

	t.Run("names as the session collection only a plain path under /redfish/v1/", func(t *testing.T) {
		for _, p := range []string{coll, coll + "/", "/redfish/v1/AccountService/Logins", "/redfish/v1/x"} {
			var g transport.Guard
			allowed(t, "naming "+p, g.SetCollection(p))
			allowed(t, "POST to "+p, g.Check("POST", p))
			if !transport.PlainPath(p) {
				t.Errorf("PlainPath(%q) = false", p)
			}
		}
		for _, p := range []string{"", "/redfish/v1/", "/redfish/v1", "/redfish/v2/Sessions", "/redfish/v1x/Sessions",
			"/cgi-bin/reboot", "https://bmc/redfish/v1/Sessions", "//bmc/redfish/v1/Sessions", "redfish/v1/Sessions",
			coll + "?x", coll + "?", coll + "#x", coll + "#", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
			"/redfish/v1/Actions", "/redfish/v1/../../cgi-bin/x", "/redfish/v1/./Sessions", "/redfish/v1/x/..",
			"/redfish/v1//Sessions", "/redfish/v1/%2e%2e/x", "/redfish/v1/a b", "/redfish/v1/a\x7f", "/redfish/v1/\xe9",
			`/redfish/v1/a\..\b`, `/redfish/v1/Sessions\`} {
			var g transport.Guard
			if err := g.SetCollection(p); err == nil {
				t.Errorf("SetCollection(%q) accepted", p)
			}
			if transport.PlainPath(p) {
				t.Errorf("PlainPath(%q) = true", p)
			}
			refusedByPolicy(t, "POST to the refused "+p, g.Check("POST", p))
		}
	})

	t.Run("names the session collection once", func(t *testing.T) {
		var g transport.Guard
		allowed(t, "naming the collection", g.SetCollection(coll))
		if err := g.SetCollection("/redfish/v1/AccountService/Logins"); err == nil {
			t.Fatal("a second collection accepted")
		}
		refusedByPolicy(t, "POST to the second", g.Check("POST", "/redfish/v1/AccountService/Logins"))
		allowed(t, "POST to the first", g.Check("POST", coll))
	})

	t.Run("allows one POST to the named collection for each session created", func(t *testing.T) {
		var g transport.Guard
		refusedByPolicy(t, "POST before the collection is named", g.Check("POST", coll))
		allowed(t, "naming the collection", g.SetCollection(coll))
		refusedByPolicy(t, "POST to another path", g.Check("POST", "/redfish/v1/Systems"))
		refusedByPolicy(t, "POST to a member of the collection", g.Check("POST", coll+"/1"))
		for _, near := range []string{coll + "?x", coll + "/", coll + "X"} {
			refusedByPolicy(t, "POST to "+near, g.Check("POST", near))
		}
		allowed(t, "the login POST", g.Check("POST", coll))
		refusedByPolicy(t, "a second POST before a session was created", g.Check("POST", coll))
		allowed(t, "the first session", g.Created(coll+"/1"))
		allowed(t, "the re-login POST", g.Check("POST", coll))
		allowed(t, "the same session again", g.Created(coll+"/1"))
		allowed(t, "a re-login after one answered with the same session", g.Check("POST", coll))
		refusedByPolicy(t, "a POST past the sessions created", g.Check("POST", coll))
	})

	t.Run("allows DELETE only of a session this run created", func(t *testing.T) {
		var g transport.Guard
		allowed(t, "naming the collection", g.SetCollection(coll))
		refusedByPolicy(t, "DELETE before any session", g.Check("DELETE", coll+"/1"))
		allowed(t, "the session", g.Created(coll+"/1"))
		allowed(t, "DELETE of the created session", g.Check("DELETE", coll+"/1"))
		refusedByPolicy(t, "DELETE of a session another client made", g.Check("DELETE", coll+"/2"))
		for _, near := range []string{coll + "/10", coll + "/1/x", coll + "/1?x"} {
			refusedByPolicy(t, "DELETE of "+near, g.Check("DELETE", near))
		}
		refusedByPolicy(t, "DELETE of the collection", g.Check("DELETE", coll))
		refusedByPolicy(t, "DELETE of a resource", g.Check("DELETE", "/redfish/v1/Systems/1"))
	})

	t.Run("takes as a session only a direct child of the collection", func(t *testing.T) {
		var unnamed transport.Guard
		for _, p := range []string{coll + "/1", "/1"} {
			if err := unnamed.Created(p); err == nil {
				t.Errorf("the session %s accepted before the collection was named", p)
			}
			refusedByPolicy(t, "DELETE of it", unnamed.Check("DELETE", p))
		}
		for _, named := range []string{coll, coll + "/"} {
			var g transport.Guard
			allowed(t, "naming "+named, g.SetCollection(named))
			allowed(t, "a plain child", g.Created(coll+"/abc-DEF_1.x~"))
			for _, p := range []string{coll, coll + "/", coll + "//1", coll + "/1/", coll + "/1/x", coll + "/1?x", coll + "/1?",
				coll + "/1#x", coll + "/1#", coll + "/.", coll + "/..", coll + "/%2e%2e", coll + "/a b", coll + "/a\x00",
				coll + "/\xe9", coll + "X/1", "/redfish/v1/Systems/1", "/redfish/v1/SessionService/1",
				"https://bmc" + coll + "/1", coll + "/1/Actions", coll + `/1\..`, coll + `/\`} {
				if err := g.Created(p); err == nil {
					t.Errorf("Created(%q) accepted under %s", p, named)
				}
				refusedByPolicy(t, "DELETE of the refused "+p, g.Check("DELETE", p))
			}
		}
	})
}

// tappedConn hands its tap every byte the client writes, taken or not: the far end may hang up partway.
type tappedConn struct {
	net.Conn
	tap *wireTap
}

func (c tappedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.tap.mu.Lock()
	c.tap.written += len(p)
	c.tap.out = append(c.tap.out, p...)
	c.tap.mu.Unlock()
	return n, err
}

// wireTap counts dials and written bytes, so a test can see that a refusal sent nothing, and keeps the
// bytes until taken, so it can read what was sent.
type wireTap struct {
	mu             sync.Mutex
	dials, written int
	out            []byte
	// pipes answers one request on each connection, over a pipe, in place of a dial: a fuzz run's many
	// connections would use up loopback's ports.
	pipes bool
}

func (w *wireTap) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	w.mu.Lock()
	w.dials++
	w.mu.Unlock()
	if w.pipes {
		ours, theirs := net.Pipe()
		go answerOnce(theirs)
		return tappedConn{Conn: ours, tap: w}, nil
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return tappedConn{Conn: c, tap: w}, nil
}

func (w *wireTap) counts() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dials, w.written
}

// take returns the bytes written since it last did.
func (w *wireTap) take() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.out
	w.out = nil
	return out
}

// answerEveryRequest serves 200 to each request on each connection.
func answerEveryRequest(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go answerAll(c)
		}
	}()
	return ln.Addr().String()
}

// answerOnce answers the request on c with 200 once its head is read, then closes c, so a body that does
// not match its framing cannot leave either end waiting; the body is read only to let the client finish
// writing it.
func answerOnce(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	if _, err := wire.ReadRequest(br); err != nil {
		return
	}
	go func() { _, _ = io.Copy(io.Discard, br) }()
	_ = wire.WriteResponse(c, &wire.Response{Status: 200, Reason: "OK", Body: []byte("{}"),
		Headers: []wire.Header{{Name: "Connection", Value: "close"}, {Name: "Content-Length", Value: "2"}}})
}

// answerAll serves 200 to each request on c until it ends.
func answerAll(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	for {
		r, err := wire.ReadRequest(br)
		if err != nil {
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		if wire.WriteResponse(c, &wire.Response{Status: 200, Reason: "OK", Body: []byte("{}"),
			Headers: []wire.Header{{Name: "Content-Length", Value: "2"}}}) != nil {
			return
		}
	}
}

func TestTransport(t *testing.T) {
	t.Run("T-CAP-002", func(t *testing.T) {
		tap := &wireTap{}
		var g transport.Guard
		if err := g.SetCollection(coll); err != nil {
			t.Fatal(err)
		}
		c := &transport.Client{Guard: &g, Wire: wireTo(answerEveryRequest(t), tap.dial)}
		var sunk []string
		sink := func(r *wire.Response, body io.Reader) error {
			b, err := io.ReadAll(body)
			sunk = append(sunk, string(b))
			return err
		}
		resp, _, err := c.Do(t.Context(), &wire.Request{Method: "GET", Target: "/redfish/v1/", Proto: "HTTP/1.1",
			Headers: []wire.Header{{Name: "Host", Value: "bmc"}}}, sink)
		if err != nil || resp.Status != 200 || !reflect.DeepEqual(sunk, []string{"{}"}) {
			t.Fatalf("GET: %+v, %v, body %q; want it sent and answered, its body to the sink", resp, err, sunk)
		}
		dials, written := tap.counts()
		for _, r := range []struct{ method, target string }{
			{"PATCH", "/redfish/v1/Systems/1"},
			{"PUT", "/redfish/v1/Systems/1"},
			{"HEAD", "/redfish/v1/Systems/1"},
			{"OPTIONS", "/redfish/v1/Systems/1"},
			{"POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"},
			{"DELETE", coll + "/99"},
		} {
			_, _, err := c.Do(t.Context(), &wire.Request{Method: r.method, Target: r.target, Proto: "HTTP/1.1",
				Headers: []wire.Header{{Name: "Host", Value: "bmc"}}}, sink)
			refusedByPolicy(t, r.method+" "+r.target, err)
			if d, w := tap.counts(); d != dials || w != written || len(sunk) != 1 {
				t.Errorf("%s %s: %d dials and %d bytes after it, want %d and %d: nothing sent",
					r.method, r.target, d, w, dials, written)
			}
		}

		t.Run("on a resume, only a DELETE of a journal-held child of the collection", func(t *testing.T) {
			tap := &wireTap{}
			var g transport.Guard
			if err := g.SetCollection(coll); err != nil {
				t.Fatal(err)
			}
			c := &transport.Client{Guard: &g, Wire: wireTo(answerEveryRequest(t), tap.dial)}
			var unnamed transport.Guard
			if err := unnamed.Stale(coll + "/7"); err == nil {
				t.Error("a guard that knows no collection holds a session of it")
			}
			for _, path := range []string{"/redfish/v1/Systems/1", coll, coll + "/7/x", coll + "/..", coll + "/a%2fb",
				strings.TrimPrefix(coll, "/") + "/7", "/7"} {
				if err := g.Stale(path); err == nil {
					t.Errorf("the guard holds %s as an earlier run's session", path)
				}
			}
			if err := g.Stale(coll + "/7"); err != nil {
				t.Fatalf("the guard refuses %s/7, a direct child of the collection: %v", coll, err)
			}
			send := func(method, target string) error {
				_, _, err := c.Do(t.Context(), &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1",
					Headers: []wire.Header{{Name: "Host", Value: "bmc"}}}, discard)
				return err
			}
			for _, target := range []string{coll + "/99", "/redfish/v1/Systems/1"} {
				dials, written := tap.counts()
				refusedByPolicy(t, "DELETE "+target, send("DELETE", target))
				if d, w := tap.counts(); d != dials || w != written {
					t.Errorf("DELETE %s: sent, though the journal holds no such session", target)
				}
			}
			if err := send("DELETE", coll+"/7"); err != nil {
				t.Errorf("DELETE %s/7, the journal's: %v; want it sent", coll, err)
			}
			if err := send("POST", coll); err != nil {
				t.Errorf("the login after a stale session is held: %v", err)
			}
			refusedByPolicy(t, "a second POST", send("POST", coll))
		})
	})
}

func TestHeaders(t *testing.T) {
	host := wire.Header{Name: "Host", Value: "bmc"}
	auth := func(v string) wire.Header { return wire.Header{Name: "X-Auth-Token", Value: v} }
	conditional := wire.Header{Name: "If-None-Match", Value: `"e1"`}
	request := func(method, target string, h ...wire.Header) *wire.Request {
		return &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1", Headers: append([]wire.Header{host}, h...)}
	}
	login := func(t *testing.T) (*transport.Client, *transport.Guard, *wireTap) {
		t.Helper()
		tap, g := &wireTap{}, loggedIn(t)
		return &transport.Client{Guard: g, Wire: wireTo(answerEveryRequest(t), tap.dial)}, g, tap
	}
	sent := func(t *testing.T, what string, resp *wire.Response, err error) {
		t.Helper()
		if err != nil || resp.Status != 200 {
			t.Errorf("%s: %+v, %v; want it sent and answered", what, resp, err)
		}
	}
	nothingWritten := func(t *testing.T, tap *wireTap, dials, written int) {
		t.Helper()
		if d, w := tap.counts(); d != dials || w != written {
			t.Errorf("%d dials and %d bytes after the refusals, want %d and %d: nothing sent", d, w, dials, written)
		}
	}

	t.Run("a probe sends a GET with the token and If-None-Match, another token, or none", func(t *testing.T) {
		c, _, _ := login(t)
		for what, h := range map[string][]wire.Header{
			"the token and If-None-Match": {auth(token), conditional},
			"another token":               {auth("not-a-token")},
			"no token":                    nil,
		} {
			resp, _, err := c.Probe(t.Context(), request("GET", "/redfish/v1/", h...), discard)
			sent(t, "a probe with "+what, resp, err)
		}
	})

	t.Run("neither sends a header given only as a raw line", func(t *testing.T) {
		c, _, tap := login(t)
		dials, written := tap.counts()
		for what, send := range map[string]func(context.Context, *wire.Request,
			func(*wire.Response, io.Reader) error) (*wire.Response, wire.Exchange, error){"Do": c.Do, "Probe": c.Probe} {
			for _, raw := range [][]wire.Header{{{Raw: "If-None-Match: *"}}, {{Raw: "X-Auth-Token: not-a-token"}},
				{{Raw: "X-Auth-Token: " + token}, {Raw: "X-Auth-Token: " + token}}, {{Raw: "X-Other: 1"}}} {
				_, _, err := send(t.Context(), request("GET", "/redfish/v1/", raw...), discard)
				refusedByPolicy(t, what+" with "+raw[0].Raw, err)
			}
		}
		nothingWritten(t, tap, dials, written)
	})

	t.Run("a POST refused for its headers spends no POST the collection allows", func(t *testing.T) {
		c, _, tap := login(t)
		dials, written := tap.counts()
		for range 2 {
			_, _, err := c.Do(t.Context(), request("POST", coll, conditional), discard)
			refusedByPolicy(t, "a POST with If-None-Match", err)
		}
		nothingWritten(t, tap, dials, written)
		resp, _, err := c.Do(t.Context(), request("POST", coll), discard)
		sent(t, "the POST after them", resp, err)
	})

	t.Run("a probe with two tokens, or not a GET, sends nothing", func(t *testing.T) {
		c, _, tap := login(t)
		second := wire.Header{Name: "x-auth-token", Value: "x"}
		resp, _, err := c.Probe(t.Context(), request("GET", "/redfish/v1/"), discard)
		sent(t, "a probe", resp, err)
		dials, written := tap.counts()
		for what, r := range map[string]*wire.Request{
			"two tokens":                         request("GET", "/redfish/v1/", auth(token), second),
			"a POST to the session collection":   request("POST", coll, wire.Header{Name: "Content-Length", Value: "0"}),
			"a DELETE of the session it created": request("DELETE", coll+"/1", auth(token)),
		} {
			_, _, err := c.Probe(t.Context(), r, discard)
			refusedByPolicy(t, "a probe with "+what, err)
		}
		nothingWritten(t, tap, dials, written)
		resp, _, err = c.Do(t.Context(), request("DELETE", coll+"/1", auth(token)), discard)
		sent(t, "the DELETE sent as any request", resp, err)
	})

	t.Run("any other request sends neither If-None-Match nor a token but the one named last", func(t *testing.T) {
		c, g, tap := login(t)
		resp, _, err := c.Do(t.Context(), request("GET", "/redfish/v1/", auth(token)), discard)
		sent(t, "a GET with the token", resp, err)
		dials, written := tap.counts()
		g.SetToken("stub-token-2")
		for what, h := range map[string][]wire.Header{
			"If-None-Match":                   {auth("stub-token-2"), conditional},
			"if-none-match":                   {{Name: "if-none-match", Value: "*"}},
			"another token":                   {auth("not-a-token")},
			"the token with a byte more":      {auth("stub-token-2" + "1")},
			"the token named before the last": {auth(token)},
			"the token and another":           {auth("stub-token-2"), auth("x")},
		} {
			_, _, err := c.Do(t.Context(), request("GET", "/redfish/v1/", h...), discard)
			refusedByPolicy(t, what, err)
		}
		nothingWritten(t, tap, dials, written)
		var unnamed transport.Guard
		fresh := &transport.Client{Guard: &unnamed, Wire: c.Wire}
		for _, v := range []string{token, ""} {
			_, _, err := fresh.Do(t.Context(), request("GET", "/redfish/v1/", auth(v)), discard)
			refusedByPolicy(t, "a token "+strconv.Quote(v)+" before any is named", err)
		}
		nothingWritten(t, tap, dials, written)
	})
}

// staleAfterOne answers the first request on each connection and closes it at the next, unanswered,
// as a keep-alive the server dropped; it counts every request it reads.
func staleAfterOne(t *testing.T) (addr string, requests func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", testkit.Loopback())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	n := 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for first := true; ; first = false {
					if _, err := wire.ReadRequest(br); err != nil {
						return
					}
					mu.Lock()
					n++
					mu.Unlock()
					if !first || wire.WriteResponse(c, &wire.Response{Status: 200, Reason: "OK", Body: []byte("{}"),
						Headers: []wire.Header{{Name: "Content-Length", Value: "2"}}}) != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestProbeOnce(t *testing.T) {
	get := &wire.Request{Method: "GET", Target: "/redfish/v1/", Proto: "HTTP/1.1", Headers: []wire.Header{{Name: "Host",
		Value: "bmc"}}}
	for _, probe := range []bool{false, true} {
		addr, requests := staleAfterOne(t)
		c := &transport.Client{Guard: new(transport.Guard), Wire: wireTo(addr, (&net.Dialer{}).DialContext)}
		if _, _, err := c.Do(t.Context(), get, discard); err != nil {
			t.Fatal(err)
		}
		send, want := c.Do, 3
		if probe {
			send, want = c.Probe, 2
		}
		resp, ex, err := send(t.Context(), get, discard)
		if n := requests(); n != want || probe != (err != nil) || ex.Resent == probe {
			t.Errorf("probe %v over a dropped keep-alive: %+v, %+v, %v after %d requests; want %d, resent only by Do",
				probe, resp, ex, err, n, want)
		}
	}
}

func TestRecord(t *testing.T) {
	t.Run("replaces each secret value with its length in bytes, names and order as received", func(t *testing.T) {
		in := []wire.Header{
			{Name: "Server", Value: "y", Raw: "Server: y"},
			{Name: "X-Auth-Token", Value: "stub-token-1", Raw: "X-Auth-Token: stub-token-1"},
			{Name: "authorization", Value: "Basic YWRtaW46ZmFrZS1wYXNz"},
			{Name: "Set-Cookie", Value: "a=1; Secure"},
			{Name: "set-cookie", Value: "b=22"},
			{Name: "Cookie", Value: "\u00e9"},
			{Name: "x-auth-token", Value: ""},
			{Name: "WWW-Authenticate", Value: `Basic realm="bmc"`},
			{Name: "Proxy-Authenticate", Value: `Digest realm="r", nonce="n0nce99"`},
			{Name: "Proxy-Authorization", Value: "Basic eHg6eXk="},
			{Name: "X-CSRF-Token", Value: "csrf123"},
			{Name: "ETag", Value: `"x"`},
			{Name: "X-Auth-Token-Hint", Value: "none"}, {Name: "Proxy-Status", Value: "x"},
			{Name: "WWW-Authenticate", Value: "Bearer s3cretTok x"},
			{Name: "Authentication-Info", Value: "s3cretInfo"},
			{Name: "X-Api-Key", Value: "k3yApi"},
		}
		before := slices.Clone(in)
		want := [][2]string{
			{"Server", "y"},
			{"X-Auth-Token", "<redacted:12>"},
			{"authorization", "<redacted:26>"},
			{"Set-Cookie", "<redacted:11>"},
			{"set-cookie", "<redacted:4>"},
			{"Cookie", "<redacted:2>"},
			{"x-auth-token", "<redacted:0>"},
			{"WWW-Authenticate", `Basic realm="<redacted:3>"`},
			{"Proxy-Authenticate", `Digest realm="<redacted:1>", nonce="<redacted:7>"`},
			{"Proxy-Authorization", "<redacted:14>"},
			{"X-CSRF-Token", "<redacted:7>"},
			{"ETag", `"x"`},
			{"X-Auth-Token-Hint", "none"}, {"Proxy-Status", "x"},
			{"WWW-Authenticate", "Bearer <redacted:9> <redacted:1>"},
			{"Authentication-Info", "<redacted:10>"},
			{"X-Api-Key", "<redacted:6>"},
		}
		if got := transport.Record(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("Record =\n%q\nwant\n%q", got, want)
		}
		if !reflect.DeepEqual(in, before) {
			t.Fatalf("Record changed its input to %q", in)
		}
	})
}
