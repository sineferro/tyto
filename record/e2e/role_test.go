// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	acctUser     = "Administrator"
	acctPassword = "stub-password-7"
	sessionsPath = "/redfish/v1/SessionService/Sessions"
	accountsPath = "/redfish/v1/AccountService/Accounts"
	// acctRole is not the account's UserName, so a role read back cannot be the name mistaken for it.
	acctRole = "Operator"
)

var jsonType = wire.Header{Name: "Content-Type", Value: "application/json"}

// authScript is a stub that wants credentials, with a session service, answering rules first.
func authScript(rules ...stubbmc.Rule) *stubbmc.Script {
	sc := script(rules...)
	sc.Auth = &stubbmc.Auth{User: acctUser, Password: acctPassword}
	sc.Sessions = &stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: stubbmc.DeleteOK}
	return sc
}

func createBody(user, password string) string {
	return `{"UserName":"` + user + `","Password":"` + password + `"}`
}

func basic(user, password string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// login creates a session through the run and returns the answer's status and token.
func login(t *testing.T, r *rig, user, password string) (int, string) {
	t.Helper()
	got := okExchange(t, r, request("POST", sessionsPath, r.run.Addr(), createBody(user, password),
		"Content-Type: application/json"))
	return statusOf(t, got), headerOf(got, "X-Auth-Token")
}

func statusOf(t *testing.T, answer []byte) int {
	t.Helper()
	var status int
	if _, err := fmt.Sscanf(string(answer), "HTTP/1.1 %d", &status); err != nil {
		t.Fatalf("no status line in %q", firstLine(string(answer)))
	}
	return status
}

// headerOf is the first value of the header name in an answer's head.
func headerOf(answer []byte, name string) string {
	head, _, _ := strings.Cut(string(answer), "\r\n\r\n")
	for _, l := range strings.Split(head, "\r\n")[1:] {
		if n, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(n, name) {
			return strings.Trim(v, " \t")
		}
	}
	return ""
}

// accounts is a rule answering the Accounts collection with members, each an @odata.id as given.
func accounts(members ...string) stubbmc.Rule {
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = `{"@odata.id":"` + m + `"}`
	}
	return answer("GET", accountsPath, 200, `{"@odata.id":"`+accountsPath+`","Members@odata.count":`+
		strconv.Itoa(len(members))+`,"Members":[`+strings.Join(ids, ",")+`]}`, jsonType)
}

// account is a rule answering one member, a pattern for path matching many.
func account(path, user, role string) stubbmc.Rule {
	return answer("GET", path, 200, `{"@odata.id":"`+accountsPath+`/x","UserName":"`+user+`","RoleId":"`+role+`"}`,
		jsonType)
}

// reads are the targets of the GETs under the Accounts collection the stub logged, in order.
func reads(log []stubbmc.Entry) []string {
	var out []string
	for _, e := range log {
		if e.Method == "GET" && strings.HasPrefix(e.Target, accountsPath) {
			out = append(out, e.Target)
		}
	}
	return out
}

func (b *bmc) waitRead(t *testing.T, target string) {
	t.Helper()
	b.waitLog(t, "the role read of "+target, func(log []stubbmc.Entry) bool {
		for _, e := range log {
			if e.Method == "GET" && e.Target == target {
				return true
			}
		}
		return false
	})
}

func valueOf(headers []wire.Header, name string) (string, bool) {
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

func TestNoOwnRequests(t *testing.T) {
	t.Run("T-REC-007", func(t *testing.T) {
		t.Run("a session's create, read and delete reach the stub with the role read alone added, marked the proxy's",
			func(t *testing.T) {
				r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole)), nil)
				status, token := login(t, r, acctUser, acctPassword)
				if status != 201 || token == "" {
					t.Fatalf("the create: %d, token %q", status, token)
				}
				r.bmc.roleDone(t)
				okExchange(t, r, get("/redfish/v1/Systems", r.run.Addr(), "X-Auth-Token: "+token))
				// An idle hour: the proxy keeps no session alive and probes nothing.
				for range 60 {
					r.clk.Advance(time.Minute)
				}
				okExchange(t, r, request("DELETE", sessionsPath+"/1", r.run.Addr(), "", "X-Auth-Token: "+token))
				tr := r.finish()
				want := []stubbmc.Req{{Method: "POST", Target: sessionsPath}, {Method: "GET", Target: accountsPath},
					{Method: "GET", Target: accountsPath + "/1"}, {Method: "GET", Target: "/redfish/v1/Systems"},
					{Method: "DELETE", Target: sessionsPath + "/1"}}
				log := r.bmc.Log()
				verdict(t, stubbmc.Exactly(log, want))
				for _, e := range log {
					if !strings.HasPrefix(e.Target, accountsPath) {
						continue
					}
					if v, _ := valueOf(e.Headers, "X-Auth-Token"); v != token {
						t.Errorf("the role read of %s carried token %q, want the client's", e.Target, v)
					}
					if _, ok := valueOf(e.Headers, "Authorization"); ok {
						t.Errorf("the role read of %s carried an Authorization header the client never sent", e.Target)
					}
				}
				for _, l := range tr.Lines {
					own := strings.HasPrefix(string(l.RawPath), accountsPath)
					if own != (l.Origin == trace.OriginProxy) {
						t.Errorf("%s %s recorded with origin %q", l.Method, l.RawPath, l.Origin)
					}
				}
				if len(tr.Lines) != len(want) {
					t.Errorf("%d lines, want %d", len(tr.Lines), len(want))
				}
				if tr.Role != acctRole || tr.Header.Intent != string(record.IntentWrite) {
					t.Errorf("role %q intent %q, want %s and write", tr.Role, tr.Header.Intent, acctRole)
				}
			})
		t.Run("a run whose client never authenticates sends the stub only the client's requests", func(t *testing.T) {
			r := newRig(t, authScript(), nil)
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			if status, _ := login(t, r, acctUser, "wrong"); status != 401 {
				t.Fatalf("a create with the wrong password: %d, want the stub's 401", status)
			}
			okExchange(t, r, get("/redfish/v1/Systems", r.run.Addr()))
			tr := r.finish()
			want := []stubbmc.Req{{Method: "GET", Target: "/redfish/v1/"}, {Method: "POST", Target: sessionsPath},
				{Method: "GET", Target: "/redfish/v1/Systems"}}
			verdict(t, stubbmc.Exactly(r.bmc.Log(), want))
			if tr.Role != "" || tr.Header.Intent != string(record.IntentWrite) {
				t.Errorf("role %q intent %q, want none and write", tr.Role, tr.Header.Intent)
			}
		})
	})
}

// roleConn is the stub's connection that carried the role read: the one the collection's read came on.
func roleConn(log []stubbmc.Entry) int {
	for _, e := range log {
		if e.Method == "GET" && e.Target == accountsPath {
			return e.ConnID
		}
	}
	return 0
}

// roleDone waits until the role read is over: its upstream connection closed.
func (b *bmc) roleDone(t *testing.T) {
	t.Helper()
	b.waitRead(t, accountsPath)
	b.connClosed(t, roleConn(b.Log()))
}

// roleRun runs a stub with rules before its tree and a client that logs in once, waits for the role read to
// end, and returns the stub's log and the trace once the run has ended.
func roleRun(t *testing.T, rules ...stubbmc.Rule) ([]stubbmc.Entry, *trace.Trace) {
	t.Helper()
	r := newRig(t, authScript(rules...), nil)
	if status, _ := login(t, r, acctUser, acctPassword); status != 201 {
		t.Fatalf("the create: %d", status)
	}
	r.bmc.roleDone(t)
	tr := r.finish()
	return r.bmc.Log(), tr
}

// wantReads checks the proxy read exactly the collection and then members, in order.
func wantReads(t *testing.T, log []stubbmc.Entry, members ...string) {
	t.Helper()
	want := append([]string{accountsPath}, members...)
	if got := reads(log); !slices.Equal(got, want) {
		t.Errorf("the proxy read %q, want %q", got, want)
	}
}

// proxyLines are the trace's lines the proxy sent itself.
func proxyLines(tr *trace.Trace) []trace.Line {
	var out []trace.Line
	for _, l := range tr.Lines {
		if l.Origin == trace.OriginProxy {
			out = append(out, l)
		}
	}
	return out
}

func collection(body string) stubbmc.Rule { return answer("GET", accountsPath, 200, body, jsonType) }

func TestRoleRead(t *testing.T) {
	t.Run("the read stops at the member whose UserName matches", func(t *testing.T) {
		log, tr := roleRun(t, accounts(accountsPath+"/a", accountsPath+"/b", accountsPath+"/c"),
			account(accountsPath+"/a", "operator", "Operator"), account(accountsPath+"/b", acctUser, "ReadOnly"),
			account(accountsPath+"/c", "other", "Administrator"))
		wantReads(t, log, accountsPath+"/a", accountsPath+"/b")
		if tr.Role != "ReadOnly" || len(proxyLines(tr)) != 3 {
			t.Errorf("role %q and %d lines of the proxy's, want ReadOnly and 3", tr.Role, len(proxyLines(tr)))
		}
	})
	t.Run("no member matching reads every member once, and the role is unknown", func(t *testing.T) {
		log, tr := roleRun(t, accounts(accountsPath+"/a", accountsPath+"/b"), account(accountsPath+"/*", "other", "Operator"))
		wantReads(t, log, accountsPath+"/a", accountsPath+"/b")
		wantRole(t, tr, trace.RoleUnknown)
	})
	t.Run("the matching member's RoleId missing, not a string or over 64 bytes: the role is unknown, the read ends there",
		func(t *testing.T) {
			for name, member := range map[string]string{
				"missing":       `{"UserName":"` + acctUser + `"}`,
				"a number":      `{"UserName":"` + acctUser + `","RoleId":7}`,
				"over 64 bytes": `{"UserName":"` + acctUser + `","RoleId":"` + strings.Repeat("r", trace.MaxRole+1) + `"}`,
			} {
				log, tr := roleRun(t, accounts(accountsPath+"/1", accountsPath+"/2"),
					answer("GET", accountsPath+"/1", 200, member, jsonType), account(accountsPath+"/2", acctUser, "ReadOnly"))
				wantReads(t, log, accountsPath+"/1")
				if tr.Role != trace.RoleUnknown {
					t.Errorf("RoleId %s: role %q, want unknown", name, tr.Role)
				}
			}
		})
	t.Run("a collection past the member cap is read to the cap, and the role is unknown", func(t *testing.T) {
		members := make([]string, record.MaxRoleMembers+1)
		for i := range members {
			members[i] = fmt.Sprintf("%s/m%d", accountsPath, i)
		}
		members[record.MaxRoleMembers] = accountsPath + "/match"
		log, tr := roleRun(t, accounts(members...), account(accountsPath+"/match", acctUser, "Administrator"),
			account(accountsPath+"/*", "other", "Operator"))
		wantReads(t, log, members[:record.MaxRoleMembers]...)
		wantRole(t, tr, trace.RoleUnknown)
	})
	t.Run("a collection answer of the size cap is read; one byte more is not", func(t *testing.T) {
		padded := func(n int) stubbmc.Rule {
			head := `{"@odata.id":"` + accountsPath + `","Members":[{"@odata.id":"` + accountsPath + `/1"}],"Pad":"`
			return collection(head + strings.Repeat("p", n-len(head)-2) + `"}`)
		}
		member := account(accountsPath+"/1", acctUser, acctRole)
		log, tr := roleRun(t, padded(record.MaxRoleBody), member)
		wantReads(t, log, accountsPath+"/1")
		wantRole(t, tr, acctRole)
		if b := proxyLines(tr)[0].RespBody; b.Truncated {
			t.Errorf("an answer of the cap is recorded as cut: %d of %d stored", b.Stored, b.Len)
		}
		log, tr = roleRun(t, padded(record.MaxRoleBody+1), member)
		wantReads(t, log)
		wantRole(t, tr, trace.RoleUnknown)
		if b := proxyLines(tr)[0].RespBody; !b.Truncated || b.Stored != record.MaxRoleBody || b.Len != record.MaxRoleBody+1 {
			t.Errorf("over the cap: %d of %d stored, truncated %v; want it cut at the cap", b.Stored, b.Len, b.Truncated)
		}
	})
	t.Run("members that are not one plain segment under the collection, and its next link, are never followed",
		func(t *testing.T) {
			hostile := []string{"https://other.example" + accountsPath + "/1", "//other.example" + accountsPath + "/1",
				"/redfish/v1/Systems/437XR1138R2", accountsPath + "/../../Systems", accountsPath + `/1\r\nX-Injected: 1`,
				accountsPath + `/1\r\nGET /redfish/v1/Systems HTTP/1.1`, accountsPath + "/%2e%2e", accountsPath + "/..",
				accountsPath + "/1?x=1", accountsPath + "/1#f", accountsPath + "/1/Actions/x", accountsPath + "/",
				accountsPath, accountsPath + "/a b", accountsPath + `/a\tb`, "/redfish/v1/AccountService/AccountsEvil/1"}
			ids := make([]string, 0, len(hostile)+1)
			for _, m := range append(hostile, accountsPath+"/7") {
				ids = append(ids, `{"@odata.id":"`+m+`"}`)
			}
			body := `{"@odata.id":"` + accountsPath + `","Members@odata.nextLink":"` + accountsPath + `?$skip=40","Members":[` +
				strings.Join(ids, ",") + `]}`
			log, tr := roleRun(t, collection(body), account(accountsPath+"/7", acctUser, "Operator"),
				account(accountsPath+"/*", acctUser, "Hostile"), account("/redfish/v1/AccountService/AccountsEvil/*", acctUser,
					"Hostile"))
			wantReads(t, log, accountsPath+"/7")
			for _, e := range log {
				if strings.HasPrefix(e.Target, "/redfish/v1/Systems") || strings.Contains(e.Target, "other.example") ||
					e.Method != "GET" && e.Method != "POST" {
					t.Errorf("the proxy sent %s %s", e.Method, e.Target)
				}
			}
			wantRole(t, tr, "Operator")
		})
	t.Run("an endless collection answer, chunked or to the close, is read to the cap and its connection closed undrained",
		func(t *testing.T) {
			for name, head := range map[string]string{
				"chunked":  "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n",
				"to close": "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n",
			} {
				frame := func(s string) string { return s }
				if strings.Contains(head, "chunked") {
					frame = func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n", len(s), s) }
				}
				written := make(chan int64, 1)
				var calls atomic.Int64
				_, r := hostileRun(t, func(c net.Conn, _ *bufio.Reader, _ int) {
					if calls.Add(1) == 1 {
						_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
						c.Close()
						return
					}
					piece := frame(strings.Repeat(`{"@odata.id":"/x"},`, 800))
					n, err := io.WriteString(c, head+frame(`{"Members":[`))
					total := int64(n)
					for err == nil {
						n, err = io.WriteString(c, piece)
						total += int64(n)
					}
					c.Close()
					written <- total
				})
				answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
				if got := await(t, written, name+": the endless answer cut"); got > record.MaxRoleBody+32<<20 {
					t.Errorf("%s: the upstream wrote %d bytes before the read stopped", name, got)
				}
				tr := r.finish()
				own := proxyLines(tr)
				if len(own) != 1 || own[0].Status != (trace.Status{Code: 200}) || string(own[0].RawPath) != accountsPath ||
					own[0].RespBytes > record.MaxRoleBody+128<<10 {
					t.Errorf("%s: the proxy's lines %+v, want the collection's 200 with at most the cap read", name, own)
				}
				if tr.Role != trace.RoleUnknown {
					t.Errorf("%s: role %q, want unknown", name, tr.Role)
				}
			}
		})
	t.Run("members answering 404, 500 or a redirect are passed over, the redirect not followed", func(t *testing.T) {
		moved := answer("GET", accountsPath+"/3", 301, "", wire.Header{Name: "Location", Value: accountsPath + "/4"})
		log, tr := roleRun(t, accounts(accountsPath+"/1", accountsPath+"/2", accountsPath+"/3", accountsPath+"/5"),
			answer("GET", accountsPath+"/1", 404, `{}`, jsonType), answer("GET", accountsPath+"/2", 500, `{}`, jsonType), moved,
			account(accountsPath+"/4", acctUser, "Hostile"), account(accountsPath+"/5", acctUser, acctRole))
		wantReads(t, log, accountsPath+"/1", accountsPath+"/2", accountsPath+"/3", accountsPath+"/5")
		wantRole(t, tr, acctRole)
	})
	t.Run("a collection that redirects is not followed, and the role is unknown", func(t *testing.T) {
		log, tr := roleRun(t, answer("GET", accountsPath, 302, "", wire.Header{Name: "Location", Value: accountsPath + "/"}),
			answer("GET", accountsPath+"/", 200, `{"Members":[{"@odata.id":"`+accountsPath+`/1"}]}`, jsonType),
			account(accountsPath+"/1", acctUser, "Hostile"))
		wantReads(t, log)
		wantRole(t, tr, trace.RoleUnknown)
	})
	t.Run("the read is on one connection of its own, request after request, closed when done", func(t *testing.T) {
		r := newRig(t, authScript(accounts(accountsPath+"/1", accountsPath+"/2"), account(accountsPath+"/1", "other", "x"),
			account(accountsPath+"/2", acctUser, acctRole)), nil)
		c := r.sent(keptCreate(r))
		frameOne(t, bufio.NewReader(c), "POST")
		r.bmc.roleDone(t)
		r.finish()
		log := r.bmc.Log()
		role := roleConn(log)
		for _, e := range log {
			if own := strings.HasPrefix(e.Target, accountsPath); own != (e.ConnID == role) {
				t.Errorf("%s %s came on connection %d, the role read's is %d", e.Method, e.Target, e.ConnID, role)
			}
		}
		verdict(t, stubbmc.MaxConcurrent(r.bmc.Events(), 2))
		var on []stubbmc.Entry
		for _, e := range log {
			if e.ConnID == role {
				on = append(on, e)
			}
		}
		for i := 1; i < len(on); i++ {
			if on[i].Arrived.Before(on[i-1].Arrived) {
				t.Errorf("the role read's requests out of order: %s before %s", on[i].Target, on[i-1].Target)
			}
		}
	})
	t.Run("four first logins at once are followed by one read", func(t *testing.T) {
		held := answer("GET", "/redfish/v1/Held", 200, `{}`, jsonType)
		held.Respond.Delay = time.Minute
		r := newRig(t, authScript(held, account(accountsPath+"/1", acctUser, acctRole)), nil)
		const logins = 4
		done := make(chan error, logins)
		for range logins {
			c := r.dial()
			go func() {
				got, err := converse(c, get("/redfish/v1/Held", r.run.Addr(), basic(acctUser, acctPassword)))
				if err == nil && !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
					err = fmt.Errorf("answered %.40q", got)
				}
				done <- err
			}()
		}
		for range logins {
			r.bmc.held(t, time.Minute)
		}
		r.clk.Advance(time.Minute)
		for range logins {
			if err := await(t, done, "a held login"); err != nil {
				t.Error(err)
			}
		}
		r.bmc.roleDone(t)
		tr := r.finish()
		wantReads(t, r.bmc.Log(), accountsPath+"/1")
		wantRole(t, tr, acctRole)
	})
	t.Run("the client's create and the exchange after it complete while the read is held; the stop cuts the read",
		func(t *testing.T) {
			hang := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: accountsPath}, Fault: stubbmc.FaultHang}
			r := newRig(t, authScript(hang), func(p *record.Proxy) { p.Drain = time.Hour })
			status, token := login(t, r, acctUser, acctPassword)
			if status != 201 {
				t.Fatalf("the create: %d", status)
			}
			r.bmc.waitRead(t, accountsPath)
			answered(t, r, get(system, r.run.Addr(), "X-Auth-Token: "+token), 200)
			tr, e := r.stop()
			wantExit(t, e, 0)
			own := proxyLines(tr)
			if len(own) != 1 || own[0].Status != (trace.Status{Failure: trace.Timeout}) {
				t.Errorf("the proxy's lines %+v, want the collection's read recorded timeout", own)
			}
			if tr.Stop == nil || len(tr.Stop.Cut) != 0 || tr.Stop.CutMore != 0 {
				t.Errorf("stop %+v, want one that names no cut", tr.Stop)
			}
			wantRole(t, tr, trace.RoleUnknown)
		})
	t.Run("the read carries the client's credentials alone, none of its other headers", func(t *testing.T) {
		const planted = "planted-cookie-7"
		for _, creds := range []string{basic(acctUser, acctPassword), ""} {
			r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole)), nil)
			extra := []string{"Cookie: sid=" + planted, "X-Client: " + planted}
			if creds != "" {
				okExchange(t, r, get(system, r.run.Addr(), append(extra, creds)...))
			} else {
				okExchange(t, r, request("POST", sessionsPath, r.run.Addr(), createBody(acctUser, acctPassword),
					append(extra, "Content-Type: application/json")...))
			}
			r.bmc.roleDone(t)
			r.finish()
			for _, e := range r.bmc.Log() {
				if !strings.HasPrefix(e.Target, accountsPath) {
					continue
				}
				for _, h := range e.Headers {
					if strings.Contains(h.Value, planted) {
						t.Errorf("the read of %s carried the client's %s", e.Target, h.Name)
					}
				}
				_, auth := valueOf(e.Headers, "Authorization")
				_, token := valueOf(e.Headers, "X-Auth-Token")
				if auth != (creds != "") || token != (creds == "") {
					t.Errorf("the read of %s carried Authorization %v, X-Auth-Token %v", e.Target, auth, token)
				}
			}
		}
	})
	t.Run("a 401 to a read sent with Basic counts as a refused login; one to a read sent with a token does not",
		func(t *testing.T) {
			refused := answer("GET", accountsPath, 401, "")
			r := newRig(t, authScript(refused), maxFailures(1))
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			r.bmc.roleDone(t)
			tr, e := r.stop()
			if own := proxyLines(tr); len(own) != 1 || own[0].Status != (trace.Status{Code: 401}) {
				t.Errorf("the proxy's lines %+v, want the collection's read recorded 401", own)
			}
			if tr.Role != trace.RoleUnknown || e.code != 11 {
				t.Errorf("Basic: role %q, exit %d; want unknown and 11", tr.Role, e.code)
			}

			r = newRig(t, authScript(refused), maxFailures(1))
			if status, _ := login(t, r, acctUser, acctPassword); status != 201 {
				t.Fatalf("the create: %d", status)
			}
			r.bmc.roleDone(t)
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			tr, e = r.stop()
			if tr.Role != trace.RoleUnknown || e.code != 0 {
				t.Errorf("token: role %q, exit %d; want unknown and 0", tr.Role, e.code)
			}
		})
	t.Run("an Authorization header given twice leaves the role unknown, with no read", func(t *testing.T) {
		r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole)), nil)
		answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword), basic(acctUser, acctPassword)), 200)
		tr := r.finish()
		if got := reads(r.bmc.Log()); len(got) != 0 {
			t.Errorf("the proxy read %q, want nothing", got)
		}
		wantRole(t, tr, trace.RoleUnknown)
	})
	t.Run("only the first authentication is followed by a read", func(t *testing.T) {
		r := newRig(t, authScript(), nil)
		if status, _ := login(t, r, acctUser, "wrong"); status != 401 {
			t.Fatalf("the refused create: %d", status)
		}
		for range 2 {
			if status, _ := login(t, r, acctUser, acctPassword); status != 201 {
				t.Fatalf("the create: %d", status)
			}
			r.bmc.roleDone(t)
		}
		r.finish()
		log := r.bmc.Log()
		wantReads(t, log, accountsPath+"/1")
		creates := 0
		for _, e := range log {
			if e.Method == "POST" {
				creates++
			}
			if creates < 2 && strings.HasPrefix(e.Target, accountsPath) {
				t.Errorf("%s read before the create that succeeded", e.Target)
			}
		}
	})
	t.Run("Basic refused, Basic on an open path or a create answered 200 starts no read; the next Basic success does",
		func(t *testing.T) {
			r := newRig(t, authScript(nth(answer("POST", sessionsPath, 200, `{}`, jsonType), 1),
				account(accountsPath+"/1", acctUser, acctRole)), nil)
			answered(t, r, createRequest(r, sessionsPath, acctPassword), 200)
			answered(t, r, get("/redfish/v1/Systems", r.run.Addr(), basic(acctUser, "wrong")), 401)
			answered(t, r, get("/redfish/v1/", r.run.Addr(), basic(acctUser, "wrong-too")), 200)
			answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
			if got := reads(r.bmc.Log()); len(got) != 0 {
				t.Errorf("read %q before any success", got)
			}
			creds := basic(acctUser, acctPassword)
			answered(t, r, get("/redfish/v1/Chassis", r.run.Addr(), creds), 200)
			r.bmc.roleDone(t)
			tr := r.finish()
			log := r.bmc.Log()
			wantReads(t, log, accountsPath+"/1")
			_, want, _ := strings.Cut(creds, ": ")
			for _, e := range log {
				if v, _ := valueOf(e.Headers, "Authorization"); strings.HasPrefix(e.Target, accountsPath) && v != want {
					t.Errorf("the read of %s carried Authorization %q, want the one that succeeded", e.Target, v)
				}
			}
			wantRole(t, tr, acctRole)
		})
	t.Run("the read's connection is under the run's pin: a changed leaf refuses it, exit 12", func(t *testing.T) {
		sc := authScript(account(accountsPath+"/1", acctUser, acctRole))
		sc.TLS = &stubbmc.TLS{Swap: &stubbmc.Swap{Ordinal: 2}}
		r := newRig(t, sc, nil)
		c := r.sent(keptCreate(r))
		frameOne(t, bufio.NewReader(c), "POST")
		r.bmc.waitEvents(t, "the read's connection", func(ev []stubbmc.ConnEvent) bool {
			n := 0
			for _, e := range ev {
				if e.Kind == stubbmc.EventOpen {
					n++
				}
			}
			return n == 2
		})
		closedOn(t, c, "the pin broken")
		tr, e := r.stop()
		if got := reads(r.bmc.Log()); len(got) != 0 {
			t.Errorf("the read %q reached the stub past a changed leaf", got)
		}
		if own := proxyLines(tr); len(own) != 1 || own[0].Status != (trace.Status{Failure: trace.TLSPin}) {
			t.Errorf("the proxy's lines %+v, want the collection's read recorded tls-pin", own)
		}
		if tr.Role != trace.RoleUnknown || e.code != 12 {
			t.Errorf("role %q, exit %d; want unknown and 12", tr.Role, e.code)
		}
	})
}

// keptCreate is a session create on a connection the client keeps.
func keptCreate(r *rig) string {
	body := createBody(acctUser, acctPassword)
	return "POST " + sessionsPath + " HTTP/1.1\r\nHost: " + r.run.Addr() + "\r\nContent-Type: application/json\r\n" +
		"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

// wantRole checks the trace names role as the client's.
func wantRole(t *testing.T, tr *trace.Trace, role string) {
	t.Helper()
	if tr.Role != role {
		t.Errorf("role %q, want %q", tr.Role, role)
	}
}
