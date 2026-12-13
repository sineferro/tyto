// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// closing is a rule's answer with the stub hanging up after it.
func closing(r stubbmc.Rule) stubbmc.Rule {
	r.Respond.Headers = append(r.Respond.Headers, wire.Header{Name: "Connection", Value: "close"})
	return r
}

// upstreams counts the run's upstream connections as it opens and closes them.
type upstreams struct {
	mu         sync.Mutex
	open, most int
	dials      int
}

type countedConn struct {
	net.Conn
	u    *upstreams
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() {
		c.u.mu.Lock()
		c.u.open--
		c.u.mu.Unlock()
	})
	return c.Conn.Close()
}

func (u *upstreams) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.dials++
	u.open++
	u.most = max(u.most, u.open)
	return &countedConn{Conn: c, u: u}, nil
}

func (u *upstreams) counts() (dials, most int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.dials, u.most
}

// tokenDirect creates a session at the stub itself, so the run never sees the create, and returns its token.
func tokenDirect(t *testing.T, b *bmc) string {
	t.Helper()
	got := direct(t, b, request("POST", sessionsPath, b.Addr(), createBody(acctUser, acctPassword),
		"Content-Type: application/json"))
	token := headerOf(got, "X-Auth-Token")
	if token == "" {
		t.Fatalf("no token from the stub's create: %q", firstLine(string(got)))
	}
	return token
}

// readEnded waits until the run has closed the connection that carried its read of target: the read is over.
func (b *bmc) readEnded(t *testing.T, target string) {
	t.Helper()
	b.waitRead(t, target)
	id := 0
	for _, e := range b.Log() {
		if e.Method == "GET" && e.Target == target {
			id = e.ConnID
		}
	}
	b.waitEvents(t, "the connection of the read of "+target+" closed", func(ev []stubbmc.ConnEvent) bool {
		return slices.ContainsFunc(ev, func(e stubbmc.ConnEvent) bool {
			return e.ConnID == id && e.Kind == stubbmc.EventClose && e.By == stubbmc.SideClient
		})
	})
}

// heldMember is member 1, answered an hour after it is asked for, naming another user.
func heldMember() stubbmc.Rule {
	r := account(accountsPath+"/1", "other", "Operator")
	r.Respond.Delay = time.Hour
	return r
}

func TestRoleReadGuards(t *testing.T) {
	t.Run("a 401 to a member read sent with Basic ends the read, role unknown; one sent with a token is passed over",
		func(t *testing.T) {
			refused := answer("GET", accountsPath+"/1", 401, "")
			members := accounts(accountsPath+"/1", accountsPath+"/2", accountsPath+"/3")
			r := newRig(t, authScript(members, refused, account(accountsPath+"/*", acctUser, acctRole)), maxFailures(3))
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			r.bmc.roleDone(t)
			tr, e := r.stop()
			wantReads(t, r.bmc.Log(), accountsPath+"/1")
			if own := proxyLines(tr); tr.Role != trace.RoleUnknown || e.code != 0 || len(own) != 2 {
				t.Errorf("Basic: role %q, exit %d, %d lines of the proxy's; want unknown, 0, and the collection's and "+
					"the refused member's alone", tr.Role, e.code, len(own))
			}

			log, tr := roleRun(t, members, refused, account(accountsPath+"/*", acctUser, acctRole))
			wantReads(t, log, accountsPath+"/1", accountsPath+"/2")
			wantRole(t, tr, acctRole)
		})
	t.Run("the limit reached while a Basic read waits on a member: no further member is asked for; a token's read "+
		"goes on", func(t *testing.T) {
		members := accounts(accountsPath+"/1", accountsPath+"/2")
		for _, token := range []bool{false, true} {
			r := newRig(t, authScript(members, heldMember(), account(accountsPath+"/2", acctUser, acctRole)), maxFailures(1))
			if token {
				if status, _ := login(t, r, acctUser, acctPassword); status != 201 {
					t.Fatalf("the create: %d", status)
				}
			} else {
				answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			}
			r.bmc.held(t, time.Hour)
			answered(t, r, createRequest(r, sessionsPath, "wrong"), 401)
			r.clk.Advance(time.Hour)
			r.bmc.roleDone(t)
			tr, e := r.stop()
			want, role := []string{accountsPath + "/1"}, trace.RoleUnknown
			if token {
				want, role = append(want, accountsPath+"/2"), acctRole
			}
			wantReads(t, r.bmc.Log(), want...)
			if tr.Role != role || e.code != 11 {
				t.Errorf("token %v: role %q, exit %d; want %s and 11", token, tr.Role, e.code, role)
			}
		}
	})
	t.Run("a request with a token from elsewhere and Basic beside it reads nothing: the role is unknown", func(t *testing.T) {
		r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole)), nil)
		token := tokenDirect(t, r.bmc)
		answered(t, r, get(system, r.run.Addr(), "X-Auth-Token: "+token, basic(acctUser, "wrong")), 200)
		tr := r.finish()
		if got := reads(r.bmc.Log()); len(got) != 0 || len(proxyLines(tr)) != 0 || tr.Role != trace.RoleUnknown {
			t.Errorf("read %q, %d lines of the proxy's, role %q; want none and unknown", got, len(proxyLines(tr)), tr.Role)
		}
	})
	t.Run("a token whose create passed through the run is read with the create's user name, whatever Basic says",
		func(t *testing.T) {
			r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole),
				account(accountsPath+"/2", "other", "Administrator")), nil)
			status, token := login(t, r, acctUser, acctPassword)
			if status != 201 {
				t.Fatalf("the create: %d", status)
			}
			answered(t, r, get(system, r.run.Addr(), "X-Auth-Token: "+token, basic("other", "wrong")), 200)
			r.bmc.roleDone(t)
			tr := r.finish()
			for _, e := range r.bmc.Log() {
				if _, auth := valueOf(e.Headers, "Authorization"); strings.HasPrefix(e.Target, accountsPath) && auth {
					t.Errorf("the read of %s carried Authorization", e.Target)
				}
			}
			wantRole(t, tr, acctRole)
		})
	t.Run("a BMC that closes after every answer: the read dials again for each request, one connection at a time",
		func(t *testing.T) {
			u := &upstreams{}
			// The last answer is kept open, so the run's own close says the read is over.
			r := newRig(t, authScript(closing(accounts(accountsPath+"/1", accountsPath+"/2")),
				closing(account(accountsPath+"/1", "other", "Operator")), account(accountsPath+"/2", acctUser, acctRole)),
				func(p *record.Proxy) { p.Dial = u.dial })
			answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
			r.bmc.readEnded(t, accountsPath+"/2")
			tr := r.finish()
			wantReads(t, r.bmc.Log(), accountsPath+"/1", accountsPath+"/2")
			dials, most := u.counts()
			if tr.Role != acctRole || dials != 1+3 || most > 2 {
				t.Errorf("role %q, %d dials, at most %d open at once; want %s, the client's and 3, and 2", tr.Role, dials,
					most, acctRole)
			}
		})
	t.Run("the read dials at most 65 times: the collection and 64 members, each closed after its answer", func(t *testing.T) {
		members := make([]string, record.MaxRoleMembers)
		for i := range members {
			members[i] = fmt.Sprintf("%s/m%d", accountsPath, i)
		}
		u := &upstreams{}
		r := newRig(t, authScript(closing(accounts(members...)), account(members[len(members)-1], acctUser, acctRole),
			closing(account(accountsPath+"/*", "other", "Operator"))), func(p *record.Proxy) { p.Dial = u.dial })
		answered(t, r, get(system, r.run.Addr(), basic(acctUser, acctPassword)), 200)
		r.bmc.readEnded(t, members[len(members)-1])
		tr := r.finish()
		if dials, most := u.counts(); tr.Role != acctRole || dials != 1+1+record.MaxRoleMembers || most > 2 {
			t.Errorf("role %q, %d dials, at most %d open at once; want %s, %d and 2", tr.Role, dials, most, acctRole,
				2+record.MaxRoleMembers)
		}
	})
	t.Run("a create answered once the limit is reached starts no read; one answered before it does", func(t *testing.T) {
		// The create is held, and its token is the stub's to refuse: whether a read is sent is all that is seen.
		held := answer("POST", sessionsPath, 201, `{}`, wire.Header{Name: "X-Auth-Token", Value: "stub-session-token-77"},
			wire.Header{Name: "Location", Value: sessionsPath + "/77"})
		held.Respond.Delay = time.Hour
		for _, limit := range []bool{true, false} {
			r := newRig(t, authScript(nth(held, 1)), maxFailures(1))
			c := r.dial()
			done := make(chan error, 1)
			go func() {
				_, err := converse(c, createRequest(r, sessionsPath, acctPassword))
				done <- err
			}()
			r.bmc.held(t, time.Hour)
			if limit {
				answered(t, r, get(system, r.run.Addr(), basic(acctUser, "wrong")), 401)
			}
			r.clk.Advance(time.Hour)
			testkit.Must(t, await(t, done, "the held create"))
			if !limit {
				r.bmc.roleDone(t)
			}
			tr, _ := r.stop()
			if got := reads(r.bmc.Log()); limit != (len(got) == 0) || limit && len(proxyLines(tr)) != 0 {
				t.Errorf("limit %v: read %q, %d lines of the proxy's", limit, got, len(proxyLines(tr)))
			}
		}
	})
	t.Run("a Basic request answered once the run is stopping starts no read", func(t *testing.T) {
		held := answer("GET", "/redfish/v1/Held", 200, `{}`, jsonType)
		held.Respond.Delay = time.Minute
		r := setup(t, authScript(held, account(accountsPath+"/1", acctUser, acctRole)))
		timers := watchTimers(r)
		r.proxy.Drain = time.Hour
		r.start()
		c := r.dial()
		done := make(chan error, 1)
		go func() {
			_, err := converse(c, get("/redfish/v1/Held", r.run.Addr(), basic(acctUser, acctPassword)))
			done <- err
		}()
		r.bmc.held(t, time.Minute)
		r.cancel()
		armed(t, timers, time.Hour)
		r.clk.Advance(time.Minute)
		testkit.Must(t, await(t, done, "the held GET"))
		tr, e := r.runEnded()
		if got := reads(r.bmc.Log()); len(got) != 0 || len(proxyLines(tr)) != 0 || tr.Role != trace.RoleUnknown || e.code != 0 {
			t.Errorf("read %q, %d lines of the proxy's after the stop, exit %d; want none, role unknown and 0", got,
				len(proxyLines(tr)), e.code)
		}
	})
	t.Run("a create body of 16 KiB is read for its user name; one byte more is not, and the role is unknown",
		func(t *testing.T) {
			for _, n := range []int{16 << 10, 16<<10 + 1} {
				r := newRig(t, authScript(account(accountsPath+"/1", acctUser, acctRole)), nil)
				head := `{"UserName":"` + acctUser + `","Password":"` + acctPassword + `","Pad":"`
				body := head + strings.Repeat("p", n-len(head)-2) + `"}`
				got := okExchange(t, r, request("POST", sessionsPath, r.run.Addr(), body, "Content-Type: application/json"))
				if statusOf(t, got) != 201 {
					t.Fatalf("%d bytes: the create %q", n, firstLine(string(got)))
				}
				if n == 16<<10 {
					r.bmc.roleDone(t)
				}
				tr := r.finish()
				want := acctRole
				if n > 16<<10 {
					want = trace.RoleUnknown
					if got := reads(r.bmc.Log()); len(got) != 0 {
						t.Errorf("%d bytes: read %q with no user name", n, got)
					}
				}
				if tr.Role != want {
					t.Errorf("%d bytes: role %q, want %s", n, tr.Role, want)
				}
			}
		})
}
