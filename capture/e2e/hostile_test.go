// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// scripted serves logins from rules rather than the stub's session service: each login answers
// with location, and session1 is listed and deleted. Rules given first take precedence.
func scripted(location string, first ...stubbmc.Rule) func(*stubbmc.Script) {
	return func(sc *stubbmc.Script) {
		sc.Auth, sc.Sessions = nil, nil
		sc.Rules = append(sc.Rules, first...)
		sc.Rules = append(sc.Rules, loggedIn(coll, location),
			jsonAnswer("GET", coll, 0, `{"@odata.id":"`+coll+`","Members":[{"@odata.id":"`+session1+`"}]}`),
			answer("DELETE", session1, 0, 204, nil, ""))
	}
}

// raw answers with header lines written as given.
func raw(method, path string, ordinal, status int, lines ...string) stubbmc.Rule {
	headers := []wire.Header{}
	for _, l := range lines {
		headers = append(headers, wire.Header{Raw: l})
	}
	return answer(method, path, ordinal, status, append(headers, wire.Header{Name: "Content-Length", Value: "2"}), "{}")
}

// onlyRequests holds when the stub saw exactly want, in order.
func onlyRequests(t *testing.T, b *bmc, want ...stubbmc.Req) {
	t.Helper()
	if err := stubbmc.Exactly(b.Log(), want); err != nil {
		t.Fatal(err)
	}
}

func get(target string) stubbmc.Req    { return stubbmc.Req{Method: "GET", Target: target} }
func post(target string) stubbmc.Req   { return stubbmc.Req{Method: "POST", Target: target} }
func remove(target string) stubbmc.Req { return stubbmc.Req{Method: "DELETE", Target: target} }

func TestHostileBMC(t *testing.T) {
	const secret = "stub-secret-9f2c"
	t.Run("bytes of a malformed answer reach neither the output nor stderr", func(t *testing.T) {
		for name, c := range map[string]struct {
			rule   stubbmc.Rule
			code   int
			stop   capdir.Stop
			logout string
		}{
			"the login's token": {raw("POST", coll, 0, 201, "X-Auth-Token : "+secret, "Location: "+session1),
				11, "auth", "failed"},
			"the login's cookie, with no colon": {raw("POST", coll, 0, 201, "Set-Cookie sid="+secret,
				"X-Auth-Token: stub-session-token-x", "Location: "+session1), 11, "auth", "failed"},
			"a seed's cookie": {raw("GET", "/redfish/v1/Registries", 0, 200, "Set-Cookie : sid="+secret), 0, "complete",
				"ok"},
			"the logout's cookie": {raw("DELETE", session1, 0, 204, "Set-Cookie : sid="+secret), 12, "complete", "failed"},
		} {
			t.Run(name, func(t *testing.T) {
				withCredentials(t)
				b := serve(t, addRules(c.rule))
				out := filepath.Join(t.TempDir(), "out")
				got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
				if got.code != c.code {
					t.Fatalf("command exited %d, want %d (stderr %q)", got.code, c.code, got.stderr)
				}
				recordedStop(t, out, c.code, c.stop)
				noSecrets(t, out, []string{secret, password})
				leaked(t, "stderr", []byte(got.stderr), []string{secret, password})
				lines := logLines(t, got.stderr)
				reported := slices.ContainsFunc(lines, func(l map[string]any) bool { return l["msg"] == "logout failed" })
				if reported != (c.logout == "failed") {
					t.Errorf("stderr %q: a logout failure reported %v, want %v", got.stderr, reported, c.logout == "failed")
				}
				if logout := captured(t, out).Logout; logout != c.logout {
					t.Errorf("capture.json logout %q, want %s", logout, c.logout)
				}
				if c.code == 11 && sent("DELETE", session1)(b.Log()) {
					t.Error("the run deleted a session it never took")
				}
			})
		}
	})

	t.Run("a malformed login answer that named its session before the bad line: the session deleted", func(t *testing.T) {
		withCredentials(t)
		b := serve(t, scripted(session1, raw("POST", coll, 0, 201, "X-Auth-Token: stub-session-token-x", "Location: "+session1,
			"Set-Cookie : sid="+secret)))
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
		if got.code != 11 {
			t.Fatalf("command exited %d, want 11 (stderr %q)", got.code, got.stderr)
		}
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
		if c := captured(t, out); c.Stop != "auth" || c.Logout != "ok" {
			t.Errorf("capture.json stop %q, logout %q; want auth, ok", c.Stop, c.Logout)
		}
		noSecrets(t, out, []string{secret, password})
		leaked(t, "stderr", []byte(got.stderr), []string{secret, password})
	})

	t.Run("a malformed answer is recorded with which rule it broke, and the run goes on", func(t *testing.T) {
		b := serve(t, addRules(raw("GET", "/redfish/v1/Registries", 0, 200, "Set-Cookie : sid="+secret)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		l := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Registries")
		if l.Status != 0 || l.Body != nil || !strings.Contains(l.Error, "malformed response") ||
			strings.Contains(l.Error, "sid") {
			t.Fatalf("line %+v; want status 0, no body, and the broken rule alone", l)
		}
	})

	t.Run("a body past --max-body: the bytes kept, the error, the connection closed, the run on", func(t *testing.T) {
		const max = 1024
		big := `"` + strings.Repeat("a", 4*max) + `"`
		b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/Registries", 0, big)))
		r, _ := newRun(t, b)
		r.Limits.MaxBody = max
		clean(t, complete(t, r))
		d := readOut(t, r.Out)
		l := lineFor(t, d, "GET", "/redfish/v1/Registries")
		body, err := d.Body(l)
		if err != nil || l.Status != 200 || !bytes.Equal(body, []byte(big[:max])) ||
			l.Error != fmt.Sprintf("body over %d bytes", max) {
			t.Fatalf("line %+v with a body of %d bytes (%v); want 200, the first %d bytes and the error", l, len(body), err, max)
		}
		if next := lineFor(t, d, "GET", "/redfish/v1/JsonSchemas"); next.Reused {
			t.Error("the request after the cut body reused the connection it was cut on")
		}
		if d.Capture.Limits.MaxBody != max {
			t.Errorf("capture.json limits.maxBody %d, want %d", d.Capture.Limits.MaxBody, max)
		}
	})

	t.Run("a body is kept to --max-body as written, its redactions included", func(t *testing.T) {
		const max = 1024
		scrubbed := func(body string) string { return strings.ReplaceAll(body, password, "<redacted:9>") }
		echoes := strings.Repeat(password+",", 90) // under the cap as read, past it as written
		for name, c := range map[string]struct {
			path, body string
			kept       string // the body as written, or a prefix of it when cut
			cut        bool
			closed     bool // cut as it was read, which leaves the connection unfit to reuse
		}{
			// The cut lands on the password's first byte, which the scrub redacts in case the rest followed.
			"cut on the wire within the password": {"/redfish/v1/Registries", `"` + strings.Repeat("a", max-2) + password + `"`,
				`"` + strings.Repeat("a", max-2), true, true},
			"whole on the wire, its redactions past the cap": {"/redfish/v1/Registries", `"` + echoes + `"`,
				scrubbed(`"` + echoes)[:max], true, false},
			"whole on the wire, its redactions bringing it to the cap": {"/redfish/v1/Registries",
				`"` + strings.Repeat("a", max-14) + password + `"`, scrubbed(`"` + strings.Repeat("a", max-14) + password + `"`),
				false, false},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, addRules(at(c.path, c.body)))
				r, _ := newRun(t, b)
				r.Limits.MaxBody = max
				clean(t, complete(t, r))
				d := readOut(t, r.Out)
				l := lineFor(t, d, "GET", c.path)
				body, err := d.Body(l)
				if err != nil || l.Body.Len > max || !strings.HasPrefix(string(body), c.kept) ||
					!c.cut && string(body) != c.kept || strings.Contains(string(body[len(c.kept):]), password[:1]) {
					t.Fatalf("a body of %d bytes (%v); want at most %d, the scrubbed body's first %d bytes and no more of it",
						l.Body.Len, err, max, len(c.kept))
				}
				if words := fmt.Sprintf("body over %d bytes", max); c.cut != (l.Error == words) {
					t.Fatalf("line error %q, cut %v", l.Error, c.cut)
				}
				if next := d.Requests[l.Seq]; next.Reused == c.closed {
					t.Fatalf("the request after reused the connection: %v; want %v", next.Reused, !c.closed)
				}
				if _, err := capdir.Check(r.Out.Path, len(d.Requests), max); err != nil {
					t.Fatalf("the capture does not check under its own --max-body: %v", err)
				}
			})
		}
	})

	t.Run("a root past --max-body, as read or as written, ends the run at the policy stop", func(t *testing.T) {
		const max = 1024
		scrubbed := func(body string) string { return strings.ReplaceAll(body, password, "<redacted:9>") }
		linked := `{"@odata.id":"/redfish/v1/","L0":{"@odata.id":"/redfish/v1/Chassis"},"D":"`
		toCap := strings.Repeat("a", max-len(scrubbed(linked+password+`"}`)))
		for name, c := range map[string]struct {
			body string
			past bool
		}{
			"as read":                          {linked + strings.Repeat("a", max) + `"}`, true},
			"as written, its redactions past":  {linked + strings.Repeat(password+",", 90) + `"}`, true},
			"as written, its redactions to it": {linked + toCap + password + `"}`, false},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, addRules(at("/redfish/v1/", c.body)))
				r, _ := newRun(t, b)
				r.Limits.MaxBody = max
				res := complete(t, r)
				d := readOut(t, r.Out)
				l := lineFor(t, d, "GET", "/redfish/v1/")
				crawled := slices.ContainsFunc(d.Requests, func(l capdir.Request) bool { return l.URL == "/redfish/v1/Chassis" })
				if c.past {
					ended(t, res, r.Out.Path, 4, capdir.StopPolicy)
					if _, err := os.Lstat(filepath.Join(r.Out.Path, "journal")); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the journal stands after the policy stop (%v)", err)
					}
				} else {
					clean(t, res)
				}
				words := fmt.Sprintf("body over %d bytes", max)
				if c.past != (l.Error == words) || l.Body.Len > max || !c.past && l.Body.Len != max || crawled == c.past {
					t.Errorf("root line error %q, body of %d bytes, the root's link crawled %v; want past %v", l.Error,
						l.Body.Len, crawled, c.past)
				}
				if _, err := capdir.Check(r.Out.Path, len(d.Requests), max); err != nil {
					t.Fatalf("the capture does not check under its own --max-body: %v", err)
				}
			})
		}
	})

	t.Run("a reason that is not UTF-8 is escaped and flagged", func(t *testing.T) {
		rule := answer("GET", "/redfish/v1/Registries", 0, 200, []wire.Header{{Name: "Content-Length", Value: "2"}}, "{}")
		rule.Respond.Reason = "caf\xe9 \\"
		b := serve(t, addRules(rule))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		if l := lineFor(t, readOut(t, r.Out), "GET", "/redfish/v1/Registries"); l.Reason != `caf\xe9 \\` || !l.RawReason {
			t.Fatalf("reason %q, rawReason %v; want it escaped and flagged", l.Reason, l.RawReason)
		}
	})

	t.Run("a session collection that is not a plain path under /redfish/v1/ ends the run before credentials", func(t *testing.T) {
		// Each refusal is the same under either auth, so the rows take turns.
		for i, collection := range []string{coll + "?x", "/cgi-bin/login", "https://bmc.example" + coll} {
			basic := i%2 == 1
			t.Run(fmt.Sprintf("%s, basic %v", collection, basic), func(t *testing.T) {
				b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/", 0,
					`{"@odata.id":"/redfish/v1/","Links":{"Sessions":{"@odata.id":"`+collection+`"}}}`)))
				r, _ := newRun(t, b)
				r.Auth.Basic = basic
				ended(t, complete(t, r), r.Out.Path, 11, "auth")
				onlyRequests(t, b, get("/redfish/v1/"))
				if _, ok := header(b.Log()[0], "Authorization"); ok {
					t.Fatal("the service root carried credentials")
				}
			})
		}
	})

	t.Run("a session Location that is not a direct child of the collection on the target ends the run", func(t *testing.T) {
		// The run's target is 127.0.0.1:4443, which its dial takes to the stub.
		const target = "127.0.0.1:4443"
		for _, location := range []string{session1 + "?x", session1 + "#x", session1 + "/x", coll, coll + "/..", "Sessions/1",
			"https://127.0.0.1:1" + session1, "http://" + target + session1, "https://admin@" + target + session1,
			"https:" + target + session1} {
			t.Run(location, func(t *testing.T) {
				b := serve(t, addRules(loggedIn(coll, location)))
				r, _ := newRun(t, b)
				r.Target.Host = target
				r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if addr != target {
						return nil, fmt.Errorf("dial %s: not the target", addr)
					}
					return (&net.Dialer{}).DialContext(ctx, network, b.Addr())
				}
				res := complete(t, r)
				ended(t, res, r.Out.Path, 11, "auth")
				onlyRequests(t, b, get("/redfish/v1/"), post(coll))
				if res.sum.Logout == nil || captured(t, r.Out.Path).Logout != "failed" {
					t.Errorf("logout %v; want the session the login made reported as left", res.sum.Logout)
				}
			})
		}
		t.Run("the same session on the target, absolute, is taken", func(t *testing.T) {
			b := serve(t, addRules(loggedIn(coll, "https://"+target+session1)))
			r, _ := newRun(t, b)
			r.Target.Host = target
			r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, b.Addr())
			}
			complete(t, r)
			if !sent("DELETE", session1)(b.Log()) {
				t.Fatalf("the session was not deleted: %+v", b.Log())
			}
		})
	})

	t.Run("443 is https's port, whether the target or the Location names it", func(t *testing.T) {
		for name, c := range map[string]struct {
			target, location string
			code             int
		}{
			"the Location names it":           {"https://127.0.0.1", "https://127.0.0.1:443" + session1, 0},
			"the target names it":             {"https://127.0.0.1:443", "https://127.0.0.1" + session1, 0},
			"neither, the scheme in capitals": {"https://127.0.0.1", "HTTPS://127.0.0.1" + session1, 0},
			"another port":                    {"https://127.0.0.1", "https://127.0.0.1:8443" + session1, 11},
		} {
			t.Run(name, func(t *testing.T) {
				b := serve(t, scripted(c.location))
				r, _ := newRun(t, b)
				target, err := url.Parse(c.target)
				if err != nil {
					t.Fatal(err)
				}
				r.Target = target
				r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if addr != "127.0.0.1:443" {
						return nil, fmt.Errorf("dial %s: not the target", addr)
					}
					return (&net.Dialer{}).DialContext(ctx, network, b.Addr())
				}
				res := complete(t, r)
				if res.sum.Exit != c.code {
					t.Fatalf("run = %v; want exit %d", res, c.code)
				}
				if deleted := sent("DELETE", session1)(b.Log()); deleted != (c.code == 0) {
					t.Fatalf("session deleted %v, want %v: %+v", deleted, c.code == 0, b.Log())
				}
			})
		}
	})

	t.Run("a re-login answered with the same session deletes nothing, and the next re-login is allowed",
		inBubble(func(t *testing.T) {
			const window = time.Minute
			unauthorised := []wire.Header{{Name: "Content-Length", Value: "0"}}
			b := serve(t, scripted(session1, answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, ""),
				delayed(answer("GET", "/redfish/v1/odata", 1, 401, unauthorised, ""), 2*window)))
			r, _ := newRun(t, b)
			r.Limits.Timeout = 10 * window
			w := launchWatched(t, t.Context(), r, b)
			held(t, b, w.done, 2*window)
			clean(t, w.finish(t))
			if n := count(b.Log(), "POST", coll); n != 3 {
				t.Errorf("%d logins, want the first and two re-logins", n)
			}
			if n := count(b.Log(), "DELETE", session1); n != 1 {
				t.Errorf("%d DELETEs of the one session, want the logout's alone", n)
			}
			lastIs(t, b, "DELETE", session1)
		}))

	t.Run("the Systems collection the service root names", func(t *testing.T) {
		const computers = "/redfish/v1/Computers"
		b := serve(t, addRules(
			jsonAnswer("GET", "/redfish/v1/", 0, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"`+computers+`"}}`),
			jsonAnswer("GET", computers, 0, `{"Members":[{"@odata.id":"`+computers+`/1"}]}`),
			jsonAnswer("GET", computers+"/1", 0, `{"PowerState":"Off"}`)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		d := readOut(t, r.Out)
		reads := 0
		for _, l := range d.Requests {
			if l.Phase == "host" && l.URL == computers {
				reads++
			}
		}
		if sent("GET", "/redfish/v1/Systems")(b.Log()) || reads != 1 {
			t.Fatalf("want %s read once for the host state and /redfish/v1/Systems never: %+v", computers, d.Requests)
		}
		state := map[string]string{computers + "/1": "Off"}
		if got := d.Capture.HostState; !reflect.DeepEqual(got.Start, state) || !reflect.DeepEqual(got.End, state) {
			t.Errorf("hostState %+v, want %v at both ends", got, state)
		}
		if from := lineFor(t, d, "GET", computers+"/1").From; from != computers {
			t.Errorf("the member's from is %q, want %s", from, computers)
		}
	})

	t.Run("a Systems link outside /redfish/ or with a fragment falls back to the standard one", func(t *testing.T) {
		for _, link := range []string{"/cgi-bin/reboot", "/redfish/v1/Systems#/x", "https://bmc.example/redfish/v1/Systems"} {
			b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/", 0,
				`{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"`+link+`"}}`)))
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			if !sent("GET", "/redfish/v1/Systems")(b.Log()) || sent("GET", link)(b.Log()) {
				t.Fatalf("Systems link %q: want /redfish/v1/Systems read instead: %+v", link, b.Log())
			}
		}
	})

	t.Run("a member id that is not a plain path is recorded empty, not fetched", func(t *testing.T) {
		foreign := []string{system + "#/Oem", "https://bmc.example" + system, "/redfish/v1/Systems/../Managers"}
		members := ""
		for _, id := range append(slices.Clone(foreign), system) {
			quoted, err := json.Marshal(id)
			if err != nil {
				t.Fatal(err)
			}
			members += `{"@odata.id":` + string(quoted) + `},`
		}
		b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/Systems", 0, `{"Members":[`+strings.TrimSuffix(members, ",")+`]}`)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		state := map[string]string{system: "On"}
		for _, id := range foreign {
			state[id] = ""
			if slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool {
				return strings.HasPrefix(e.Target, strings.Split(id, "#")[0]) && e.Target != system
			}) {
				t.Errorf("%s was fetched", id)
			}
		}
		got := readOut(t, r.Out).Capture.HostState
		if !reflect.DeepEqual(got.Start, state) || !reflect.DeepEqual(got.End, state) {
			t.Errorf("hostState %+v, want %v at both ends", got, state)
		}
		if n := count(b.Log(), "GET", system); n != 2 {
			t.Errorf("%s read %d times, want 2", system, n)
		}
	})
}

func TestConnectionReplaced(t *testing.T) {
	t.Run("a reused connection reset before the answer: the request sent again once, on a new connection", func(t *testing.T) {
		b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 1, stubbmc.FaultReset)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		var conns []int
		for _, e := range b.Log() {
			if e.Target == "/redfish/v1/odata" {
				conns = append(conns, e.ConnID)
			}
		}
		if len(conns) != 2 || conns[0] == conns[1] {
			t.Fatalf("odata reached connections %v, want twice, on two", conns)
		}
		d := readOut(t, r.Out)
		n := 0
		for _, q := range d.Requests {
			if q.URL == "/redfish/v1/odata" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("requests.jsonl has %d lines for odata, want one", n)
		}
		if l := lineFor(t, d, "GET", "/redfish/v1/odata"); l.Status != 200 || l.Reused || !l.Resent {
			t.Fatalf("line %+v; want the answer over the new connection, marked resent", l)
		}
		for _, l := range d.Requests {
			if l.Resent && l.URL != "/redfish/v1/odata" {
				t.Errorf("line %+v marked resent", l)
			}
		}
	})

	t.Run("the login reset on the reused connection is not sent again: a second POST could make a second session",
		func(t *testing.T) {
			b := serve(t, addRules(fault("POST", coll, 1, stubbmc.FaultReset)))
			r, _ := newRun(t, b)
			res := complete(t, r)
			ended(t, res, r.Out.Path, 3, "unreachable")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll))
			if logout := captured(t, r.Out.Path).Logout; logout != "failed" || res.sum.Logout == nil {
				t.Errorf("logout %q, %v; want failed, the session the login written whole may have made reported", logout,
					res.sum.Logout)
			}
		})

	t.Run("a kept connection the BMC closed unannounced after the root: the login goes once, on a new one",
		func(t *testing.T) {
			root := `{"@odata.id":"/redfish/v1/"}`
			b := serve(t, addRules(stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: "/redfish/v1/", Ordinal: 1},
				Raw: &stubbmc.Raw{End: stubbmc.RawClose, Bytes: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n" +
					"Content-Length: " + strconv.Itoa(len(root)) + "\r\n\r\n" + root)}}))
			r, d := newRun(t, b)
			first := true
			r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := d.dial(ctx, network, addr)
				if err == nil && first {
					first = false
					return closeSeen{conn}, nil
				}
				return conn, err
			}
			res := complete(t, r)
			clean(t, res)
			if logout := captured(t, r.Out.Path).Logout; logout != "ok" || res.sum.Logout != nil {
				t.Errorf("logout %q, %v; want ok, no session left", logout, res.sum.Logout)
			}
			var rootConn, logins []int
			for _, e := range b.Log() {
				switch {
				case e.Method == "GET" && e.Target == "/redfish/v1/":
					rootConn = append(rootConn, e.ConnID)
				case e.Method == "POST" && e.Target == coll:
					logins = append(logins, e.ConnID)
				}
			}
			if len(rootConn) == 0 || len(logins) != 1 || logins[0] == rootConn[0] {
				t.Fatalf("the root reached connections %v and the login %v; want one login, on a new connection",
					rootConn, logins)
			}
		})

	t.Run("a request that hangs on a reused connection is sent once", inBubble(func(t *testing.T) {
		b := serve(t, addRules(fault("GET", "/redfish/v1/odata", 0, stubbmc.FaultHang)))
		r, _ := newRun(t, b)
		r.Limits.Retries = 0
		w := launchWatched(t, t.Context(), r, b)
		w.reach(t, sent("GET", "/redfish/v1/odata"))
		clean(t, w.finish(t))
		if n := count(b.Log(), "GET", "/redfish/v1/odata"); n != 1 {
			t.Fatalf("odata sent %d times, want once", n)
		}
	}))
}

// closeSeen is a connection whose socket is looked at only once the BMC's close of it has reached the run, as when the
// BMC closed it a while before.
type closeSeen struct{ net.Conn }

func (c closeSeen) SyscallConn() (syscall.RawConn, error) {
	rc, err := c.Conn.(syscall.Conn).SyscallConn()
	if err != nil {
		return nil, err
	}
	return rc, rc.Read(func(fd uintptr) bool {
		_, _, err := syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		return !errors.Is(err, syscall.EAGAIN)
	})
}

func TestRunBranches(t *testing.T) {
	unauthorised := []wire.Header{{Name: "Content-Length", Value: "0"}}
	session2 := coll + "/2"

	t.Run("a cancel before the first request sends nothing and stops on the signal", func(t *testing.T) {
		b := serve(t, nil)
		r, d := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ended(t, finish(t, launch(ctx, r)), r.Out.Path, 10, "signal")
		if n := len(d.addrs()); n != 0 {
			t.Fatalf("dialled %d times", n)
		}
		if n := len(readOut(t, r.Out).Requests); n != 0 {
			t.Fatalf("requests.jsonl has %d lines, want none", n)
		}
	})

	t.Run("a 401 to the re-login's retry, then to what the run had read, ends the run there", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 0, 401, unauthorised, ""),
			answer("GET", coll, 2, 401, unauthorised, "")))
		r, _ := newRun(t, b)
		ended(t, complete(t, r), r.Out.Path, 11, "auth")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), post(coll),
			remove(session1), get("/redfish/v1/Systems"), get(coll), remove(session2))
	})

	t.Run("the request cap reached at the re-login's retry", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, "")))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 5
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), post(coll),
			remove(session1), remove(session2))
	})

	t.Run("a re-login whose login is refused ends the run, the old session deleted", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, ""),
			answer("POST", coll, 2, 403, unauthorised, "")))
		r, _ := newRun(t, b)
		ended(t, complete(t, r), r.Out.Path, 11, "auth")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), post(coll),
			remove(session1))
		loggedOut(t, b, r.Out.Path)
	})

	t.Run("a re-login answered without a token: the new session reported as left, the old one deleted", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, unauthorised, ""),
			answer("POST", coll, 2, 201, []wire.Header{{Name: "Location", Value: session2},
				{Name: "Content-Length", Value: "0"}}, "")))
		r, _ := newRun(t, b)
		res := complete(t, r)
		ended(t, res, r.Out.Path, 11, "auth")
		lastIs(t, b, "DELETE", session1)
		noneLive(t, b)
		if logout := captured(t, r.Out.Path).Logout; logout != "failed" || res.sum.Logout == nil {
			t.Errorf("logout %q, %v; want failed, with the session the re-login made reported", logout, res.sum.Logout)
		}
	})

	t.Run("a body cut short is recorded with the bytes that came and the error, and the run goes on", func(t *testing.T) {
		rule := jsonAnswer("GET", "/redfish/v1/Registries", 0, `"abcdefgh"`)
		rule.Fault = stubbmc.FaultResetMidBody
		b := serve(t, addRules(rule))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		d := readOut(t, r.Out)
		l := lineFor(t, d, "GET", "/redfish/v1/Registries")
		body, err := d.Body(l)
		if err != nil || l.Status != 200 || string(body) != `"abcd` || l.Error == "" {
			t.Fatalf("line %+v with body %q (%v); want 200, the half that came and the error", l, body, err)
		}
	})

	t.Run("a session snapshot not answered 200 counts nothing, and the run goes on", func(t *testing.T) {
		b := serve(t, addRules(answer("GET", coll, 1, 500, unauthorised, "")))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		want := capdir.Sessions{Start: &capdir.SessionCount{}, End: &capdir.SessionCount{Count: 1, Own: true}}
		if got := readOut(t, r.Out).Capture.Sessions; !reflect.DeepEqual(got, want) {
			t.Fatalf("sessions %+v, want %+v", got, want)
		}
	})

	t.Run("the request cap reached among the host-state reads", func(t *testing.T) {
		b := serve(t, addRules(jsonAnswer("GET", "/redfish/v1/Systems", 0,
			`{"Members":[{"@odata.id":"/redfish/v1/Systems/A"},{"@odata.id":"/redfish/v1/Systems/B"}]}`)))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 5
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"),
			get("/redfish/v1/Systems/A"), remove(session1))
		if c := captured(t, r.Out.Path); c.Sessions.Start == nil || c.HostState.Start != nil || c.HostState.Changed != nil {
			t.Errorf("capture.json sessions %+v, hostState %+v; want the start snapshot and no host state", c.Sessions,
				c.HostState)
		}
	})

	t.Run("the request cap reached at the start snapshot leaves out both snapshots and both host states", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 2
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
		data, err := os.ReadFile(filepath.Join(r.Out.Path, "capture.json"))
		if err != nil || !bytes.Contains(data, []byte(`"hostState":{},`)) || !bytes.Contains(data, []byte(`"sessions":{},`)) {
			t.Errorf("capture.json = %s (%v), want hostState and sessions empty", data, err)
		}
	})

	t.Run("the request cap reached at the end snapshot", func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = len(wholeRun(session1)) - 2
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		steps := wholeRun(session1)
		onlyRequests(t, b, append(reqs(steps[:len(steps)-2]), remove(session1))...)
		if c := captured(t, r.Out.Path); c.Sessions.End != nil || c.HostState.End == nil || c.HostState.Changed == nil {
			t.Errorf("capture.json sessions %+v, hostState %+v; want no end snapshot, the end host state", c.Sessions,
				c.HostState)
		}
	})

	t.Run("an answer read whole as the signal arrives is kept", inBubble(func(t *testing.T) {
		b := serve(t, addRules(delayed(jsonAnswer("GET", system, 1, `{"PowerState":"On"}`), time.Second)))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		// The exchange reads the clock at the first byte and once more at its end, after the body.
		late := &cancelling{Clock: b.runClock, from: epoch.Add(time.Second), at: 2, cancel: cancel}
		r.Clock = late
		w := launchWatched(t, ctx, r, b)
		held(t, b, w.done, time.Second)
		res := w.finish(t)
		ended(t, res, r.Out.Path, 10, "signal")
		if got := captured(t, r.Out.Path).HostState.Start; !reflect.DeepEqual(got, map[string]string{system: "On"}) {
			t.Errorf("hostState.start %v, want the state that came", got)
		}
	}))

	t.Run("a write error while recording the logout ends a complete run as write-error", inBubble(func(t *testing.T) {
		b := serve(t, addRules(delayed(answer("DELETE", session1, 0, 204, nil, ""), time.Second)))
		r, _ := newRun(t, b)
		res := bodiesUnwritable(t, r, b)
		ended(t, res, r.Out.Path, 10, "write-error")
		if logout := captured(t, r.Out.Path).Logout; logout != "ok" {
			t.Errorf("capture.json logout %q, want ok: the session was deleted", logout)
		}
	}))
}

// answerDNS answers one query over c, framed as over TCP: as for an A query, and no answer for any other.
func answerDNS(c net.Conn, as ...netip.Addr) {
	defer c.Close()
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return
	}
	q := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(c, q); err != nil {
		return
	}
	end := 12 // the question's name starts after the header, and its type and class follow it
	for q[end] != 0 {
		end += int(q[end]) + 1
	}
	end += 5
	resp := append([]byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, q[12:end]...)
	if binary.BigEndian.Uint16(q[end-4:]) == 1 {
		resp[7] = byte(len(as))
		for _, a := range as {
			ip := a.As4()
			resp = append(resp, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
			resp = append(resp, ip[:]...)
		}
	}
	binary.BigEndian.PutUint16(size[:], uint16(len(resp)))
	_, _ = c.Write(append(size[:], resp...))
}

func TestLookup(t *testing.T) {
	named := func(t *testing.T, b *bmc) (*capture.Run, *dials) {
		t.Helper()
		r, d := newRun(t, b)
		r.Target.Host = "bmc.invalid:443"
		return r, d
	}
	t.Run("the lookup's time is the first request's dns, and no other's", inBubble(func(t *testing.T) {
		const took = 7 * time.Millisecond
		b := serve(t, nil)
		r, _ := newRun(t, b)
		host, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		r.Target.Host = net.JoinHostPort("bmc.test", port)
		// The resolver asks for each address family at once; a sleep under a lock would hold the other
		// family's dial on a mutex, which is no durable wait, so the bubble's clock would never move.
		var asked atomic.Bool
		r.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			if !asked.Swap(true) {
				time.Sleep(took)
			}
			near, far := net.Pipe()
			go answerDNS(far, netip.MustParseAddr(host))
			return near, nil
		}}
		clean(t, driven(t, r, b))
		lines := readOut(t, r.Out).Requests
		if lines[0].Timing.DNS != int(took.Milliseconds()) || slices.ContainsFunc(lines[1:], func(q capdir.Request) bool {
			return q.Timing.DNS != 0
		}) {
			t.Fatalf("dns %d ms on the first request, want %d and 0 after: %+v", lines[0].Timing.DNS, took.Milliseconds(), lines)
		}
	}))

	t.Run("a name is dialled at its addresses in the resolver's order until one connects, and sent as given", func(t *testing.T) {
		order, err := net.DefaultResolver.LookupNetIP(t.Context(), "ip", "localhost")
		if err != nil {
			t.Fatal(err)
		}
		if len(order) < 2 {
			t.Skipf("localhost resolves to %v alone here; trying addresses in order takes two", order)
		}
		b := serve(t, addRules(closing("/redfish")))
		r, _ := newRun(t, b)
		_, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		r.Target.Host = net.JoinHostPort("localhost", port)
		// The first address dialled refuses; any later one reaches the stub, which listens on one alone.
		var mu sync.Mutex
		var dialled []netip.Addr
		r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			dialled = append(dialled, ap.Addr().Unmap())
			first := len(dialled) == 1
			mu.Unlock()
			if first || strconv.Itoa(int(ap.Port())) != port {
				return nil, syscall.ECONNREFUSED
			}
			return (&net.Dialer{}).DialContext(ctx, network, b.Addr())
		}
		clean(t, complete(t, r))
		mu.Lock()
		defer mu.Unlock()
		if want := []netip.Addr{order[0].Unmap(), order[1].Unmap(), order[1].Unmap()}; !slices.Equal(dialled, want) {
			t.Errorf("dialled %v, want %v: the resolver's order until one connects, then that one for the second "+
				"connection, the stub having closed the first", dialled, want)
		}
		for _, e := range b.Log() {
			if host, _ := header(e, "Host"); host != r.Target.Host {
				t.Errorf("%s %s carries Host %q, want %s as given", e.Method, e.Target, host, r.Target.Host)
			}
		}
		out := readOut(t, r.Out)
		if out.Capture.Target != "https://"+r.Target.Host {
			t.Errorf("capture.json target %q, want the name as given", out.Capture.Target)
		}
		for _, req := range out.Requests {
			if req.Reused && req.Timing.DNS != 0 {
				t.Errorf("seq %d: dns %d ms on a reused connection, want 0", req.Seq, req.Timing.DNS)
			}
		}
	})

	t.Run("an address that never connects leaves the exchange time to dial the next", inBubble(func(t *testing.T) {
		b := serve(t, nil)
		r, _ := newRun(t, b)
		_, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		r.Target.Host = net.JoinHostPort("bmc.test", port)
		r.Limits.Timeout = failsafe / 2
		r.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			near, far := net.Pipe()
			go answerDNS(far, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"))
			return near, nil
		}}
		var mu sync.Mutex
		var dialled []string
		r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialled = append(dialled, addr)
			first := dialled[0] == addr
			mu.Unlock()
			if first {
				<-ctx.Done() // as a firewall that drops what it is sent
				return nil, ctx.Err()
			}
			return b.dial(ctx, network, b.Addr())
		}
		clean(t, complete(t, r))
		mu.Lock()
		defer mu.Unlock()
		if len(dialled) != 2 {
			t.Errorf("dialled %v, want the silent address once, then the other for the run", dialled)
		}
	}))

	t.Run("a name that does not resolve: exit 3, nothing dialled", func(t *testing.T) {
		b := serve(t, nil)
		r, d := named(t, b)
		ended(t, complete(t, r), r.Out.Path, 3, "unreachable")
		if n := len(d.addrs()); n != 0 {
			t.Fatalf("dialled %d times", n)
		}
	})
	t.Run("a signal during the lookup: exit 10, stop signal, nothing dialled", func(t *testing.T) {
		b := serve(t, nil)
		r, d := named(t, b)
		asked := make(chan struct{})
		var once sync.Once // the resolver asks for each address family at once
		r.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			once.Do(func() { close(asked) })
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		select {
		case <-asked:
		case res := <-done:
			t.Fatalf("the run ended before asking a name server: %v", res)
		case <-time.After(wallLimit(t)):
			t.Fatal("the run never asked a name server")
		}
		cancel()
		ended(t, finish(t, done), r.Out.Path, 10, "signal")
		if n := len(d.addrs()); n != 0 {
			t.Fatalf("dialled %d times", n)
		}
	})
}

// unparsable is a leaf the TLS library refuses to parse, quoting the URI it holds in its error.
func unparsable(t *testing.T, uri string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	san, err := asn1.Marshal([]asn1.RawValue{{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(uri)}})
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "bmc"},
		NotBefore: epoch.Add(-time.Hour), NotAfter: epoch.Add(24 * time.Hour),
		ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 17}, Value: san}}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestErrorWords(t *testing.T) {
	t.Run("a leaf the TLS library cannot parse is recorded and reported in fixed words, quoting none of it", func(t *testing.T) {
		const quoted = "QUOTED-BY-THE-LIBRARY"
		bad := unparsable(t, "http://[::1/"+quoted)
		withCredentials(t)
		// The end snapshot closes the connection, and the logout's new one meets the leaf.
		b := serve(t, func(sc *stubbmc.Script) {
			sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Cert: &bad, Ordinal: len(wholeRun(session1))}}
			sc.Rules = append(sc.Rules, closing(coll))
		})
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
		if got.code != 12 {
			t.Fatalf("command exited %d, want 12 (stderr %q)", got.code, got.stderr)
		}
		leaked(t, "stderr", []byte(got.stderr), []string{quoted})
		noSecrets(t, out, []string{quoted})
		if !slices.ContainsFunc(logLines(t, got.stderr), func(l map[string]any) bool {
			return l["msg"] == "logout failed" && mentions(l, "tls handshake failed")
		}) {
			t.Errorf("stderr %q; want the logout's failure in fixed words", got.stderr)
		}
		d, err := capdir.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if l := lineFor(t, d, "DELETE", session1); l.Error != "tls handshake failed" {
			t.Errorf("the logout's line has error %q, want tls handshake failed", l.Error)
		}
	})
}

// cancelling is a run's clock that calls cancel at its at-th reading at or after from.
type cancelling struct {
	clock.Clock
	from   time.Time
	cancel func()
	mu     sync.Mutex
	at     int
}

func (c *cancelling) Now() time.Time {
	now := c.Clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !now.Before(c.from) {
		if c.at--; c.at == 0 {
			c.cancel()
		}
	}
	return now
}
