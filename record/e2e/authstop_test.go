// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// staleToken is a session token the stub never issued: a lapsed session.
const staleToken = "X-Auth-Token: stub-session-token-999"

// limited checks raw is reset with nothing sent back.
func limited(t *testing.T, r *rig, raw string) {
	t.Helper()
	got, err := r.exchange(raw)
	if !isReset(err) || len(got) != 0 {
		t.Errorf("%q past the limit: %q (%v), want a reset and nothing", firstLine(raw), firstLine(string(got)), err)
	}
}

// answered checks raw is forwarded and answered with status.
func answered(t *testing.T, r *rig, raw string, status int) {
	t.Helper()
	if got := statusOf(t, okExchange(t, r, raw)); got != status {
		t.Errorf("%q: %d, want %d", firstLine(raw), got, status)
	}
}

// firstLine is a request's or an answer's first line, all a failure needs to show.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\r\n")
	return line
}

func createRequest(r *rig, target, password string) string {
	return request("POST", target, r.run.Addr(), createBody(acctUser, password), "Content-Type: application/json")
}

// withCredentials are the stub's logged requests that carried credentials: a create, in either form, or an
// Authorization header.
func withCredentials(log []stubbmc.Entry) int {
	n := 0
	for _, e := range log {
		_, auth := valueOf(e.Headers, "Authorization")
		target := e.Target
		if _, rest, ok := strings.Cut(target, "://"); ok {
			_, target, _ = strings.Cut(rest, "/")
			target = "/" + target
		}
		if auth || e.Method == "POST" && strings.HasPrefix(target, sessionsPath) {
			n++
		}
	}
	return n
}

func limitLines(tr *trace.Trace) []string {
	var out []string
	for _, l := range tr.Lines {
		if l.Status == (trace.Status{Failure: trace.RefusedAuthLimit}) {
			out = append(out, string(l.Method)+" "+string(l.RawPath))
		}
	}
	return out
}

func maxFailures(n int) func(*record.Proxy) { return func(p *record.Proxy) { p.MaxAuthFailures = n } }

func TestAuthStop(t *testing.T) {
	t.Run("T-REC-205", func(t *testing.T) {
		t.Run("after n refused creates credentials are reset and never sent; a lapsed token is not counted; exit 11",
			func(t *testing.T) {
				const n = 2
				r := newRig(t, authScript(), maxFailures(n))
				for range n + 1 {
					answered(t, r, get(system, r.run.Addr(), staleToken), 401)
				}
				for range n {
					answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
				}
				limited(t, r, createRequest(r, sessionsPath, acctPassword))
				limited(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)))
				answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
				answered(t, r, get(system, r.run.Addr(), staleToken), 401)
				tr, e := r.stop()
				if got := withCredentials(r.bmc.Log()); got != n {
					t.Errorf("%d requests with credentials reached the stub, want the %d refused creates", got, n)
				}
				if got := limitLines(tr); strings.Join(got, ", ") != "POST "+sessionsPath+", GET "+system {
					t.Errorf("refused-auth-limit lines %q", got)
				}
				wantExit(t, e, 11)
			})
		t.Run("one refusal fewer than n stops nothing: the next create is forwarded, exit 0", func(t *testing.T) {
			const n = 3
			r := newRig(t, authScript(), maxFailures(n))
			for range n - 1 {
				answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			}
			answered(t, r, createRequest(r, sessionsPath, acctPassword), 201)
			tr, e := r.stop()
			if got := limitLines(tr); len(got) != 0 || e.code != 0 {
				t.Errorf("refused-auth-limit lines %q, exit %d; want none and 0", got, e.code)
			}
		})
		t.Run("refused Basic requests count, and then any Authorization header and any create is reset", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(1))
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, "wrong")), 401)
			limited(t, r, get(system, r.run.Addr(), "Authorization: Bearer abc"))
			limited(t, r, get("/redfish/v1/", r.run.Addr(), "authorization: Basic Zm9vOmJhcg=="))
			for _, target := range []string{sessionsPath, sessionsPath + "/", sessionsPath + "?x=1"} {
				limited(t, r, createRequest(r, target, acctPassword))
			}
			tr, e := r.stop()
			if got := withCredentials(r.bmc.Log()); got != 1 {
				t.Errorf("%d requests with credentials reached the stub, want the refused one", got)
			}
			if got := limitLines(tr); len(got) != 5 {
				t.Errorf("refused-auth-limit lines %q, want 5", got)
			}
			if e.code != 11 {
				t.Errorf("the run ended %d, want 11", e.code)
			}
		})
		t.Run("a 401 to a request with no credentials is not counted", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(1))
			for range 3 {
				answered(t, r, get(system, r.run.Addr()), 401)
			}
			answered(t, r, createRequest(r, sessionsPath, acctPassword), 201)
			wantExit(t, r.exit(), 0)
		})
		t.Run("the default limit is 2", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(0))
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			limited(t, r, createRequest(r, sessionsPath, acctPassword))
			wantExit(t, r.exit(), 11)
		})
		t.Run("a 401 counts for Authorization of any scheme or case, but not alongside a token", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(3))
			for range 3 {
				answered(t, r, get(system, r.run.Addr(), basic(acctUser, "wrong"), staleToken), 401)
			}
			answered(t, r, get(system, r.run.Addr(), "authorization: basic "+strings.TrimPrefix(basic(acctUser, "wrong"),
				"Authorization: Basic ")), 401)
			answered(t, r, get(system, r.run.Addr(), "Authorization: Bearer abc"), 401)
			answered(t, r, get(system, r.run.Addr(), "AUTHORIZATION: Digest username=\"x\""), 401)
			limited(t, r, createRequest(r, sessionsPath, acctPassword))
			wantExit(t, r.exit(), 11)
		})
		t.Run("a create is a POST to the session path, with a slash, empty or dot segments or a query, not case; a path "+
			"below or beside it is none", func(t *testing.T) {
			counted := []string{sessionsPath, sessionsPath + "/", sessionsPath + "?x=1", sessionsPath + "//",
				"/redfish/v1//SessionService/Sessions", "/redfish/v1/Systems/../SessionService/Sessions"}
			r := newRig(t, authScript(), maxFailures(len(counted)))
			for _, target := range []string{strings.ToLower(sessionsPath), sessionsPath + "/1",
				"/redfish/v1/SessionService/Sessions2", sessionsPath + "/1?x"} {
				answered(t, r, createRequest(r, target, "wrong"), 401)
			}
			for _, target := range counted {
				answered(t, r, createRequest(r, target, "wrong"), 401)
			}
			limited(t, r, createRequest(r, sessionsPath, acctPassword))
			wantExit(t, r.exit(), 11)
		})
		t.Run("the count is a total, not a run: a success between two refusals resets nothing", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(2))
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			answered(t, r, createRequest(r, sessionsPath, acctPassword), 201)
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			limited(t, r, createRequest(r, sessionsPath, acctPassword))
			wantExit(t, r.exit(), 11)
		})
		t.Run("reaching the limit is exit 11 though nothing is refused after it", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(1))
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
			tr, e := r.stop()
			if got := limitLines(tr); len(got) != 0 || e.code != 11 {
				t.Errorf("refused-auth-limit lines %q, exit %d; want none and 11", got, e.code)
			}
		})
		t.Run("logins in flight when the limit is reached complete; the next is reset", func(t *testing.T) {
			held := answer("POST", sessionsPath, 401, "")
			held.Respond.Delay = time.Minute
			r := newRig(t, authScript(held), maxFailures(1))
			const logins = 3
			done := make(chan []byte, logins)
			for range logins {
				c := r.dial()
				go func() {
					got, _ := converse(c, createRequest(r, sessionsPath, "wrong"))
					done <- got
				}()
			}
			for range logins {
				r.bmc.held(t, time.Minute)
			}
			r.clk.Advance(time.Minute)
			for range logins {
				if got := await(t, done, "a held create"); !bytes.HasPrefix(got, []byte("HTTP/1.1 401 ")) {
					t.Errorf("a create in flight at the limit: %.40q, want the stub's 401", got)
				}
			}
			limited(t, r, createRequest(r, sessionsPath, acctPassword))
			tr, e := r.stop()
			if got := withCredentials(r.bmc.Log()); got != logins || len(limitLines(tr)) != 1 || e.code != 11 {
				t.Errorf("%d creates at the stub, %d refused, exit %d; want %d, 1 and 11", got, len(limitLines(tr)), e.code,
					logins)
			}
		})
		t.Run("absolute-form creates naming the run count as the path form's do, and past the limit are reset unsent",
			func(t *testing.T) {
				refused := answer("POST", "*://*"+sessionsPath+"*", 401, "")
				for _, n := range []int{2, 3} {
					r := newRig(t, authScript(refused), maxFailures(n))
					targets := []string{absolute(r, "https", sessionsPath), absolute(r, "HTTPS", sessionsPath+"/?x=1")}
					for _, target := range targets {
						answered(t, r, createRequest(r, target, "wrong"), 401)
					}
					if n > 2 {
						answered(t, r, createRequest(r, absolute(r, "https", sessionsPath+"/"), "wrong"), 401)
						r.stop()
						continue
					}
					limited(t, r, createRequest(r, absolute(r, "https", sessionsPath), acctPassword))
					limited(t, r, createRequest(r, sessionsPath, acctPassword))
					tr, e := r.stop()
					if got := withCredentials(r.bmc.Log()); got != n || len(limitLines(tr)) != 2 || e.code != 11 {
						t.Errorf("limit %d: %d creates at the stub, %d refused, exit %d; want %d, 2 and 11", n, got,
							len(limitLines(tr)), e.code, n)
					}
				}
			})
		t.Run("a kept connection's next request with credentials after the limit is reset and never sent", func(t *testing.T) {
			r := newRig(t, authScript(), maxFailures(1))
			kept := r.dial()
			br := bufio.NewReader(kept)
			send(t, kept, keptGet("/redfish/v1/", r.run.Addr()))
			frameOne(t, br, "GET")
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			got, err := talk(t, kept, get(system, r.run.Addr(), basic(acctUser, acctPassword)))
			if !isReset(err) || len(got) != 0 {
				t.Errorf("the kept connection's Basic GET: %.40q (%v), want a reset", got, err)
			}
			r.stop()
			if got := withCredentials(r.bmc.Log()); got != 1 {
				t.Errorf("%d requests with credentials at the stub, want the refused create", got)
			}
		})
	})
}
