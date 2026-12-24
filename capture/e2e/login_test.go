// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"crypto/sha256"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// loginHead is a login answer naming location, with a body of body.
func loginHead(location, body string) stubbmc.Rule {
	return answer("POST", coll, 0, 201, []wire.Header{{Name: "X-Auth-Token", Value: "stub-session-token-x"},
		{Name: "Location", Value: location}, {Name: "Content-Length", Value: strconv.Itoa(len(body))}}, body)
}

// stalled holds the answer a second, sends the head and the first byte of the body, then holds the
// rest an hour.
func stalled(r stubbmc.Rule) stubbmc.Rule {
	r.Respond.Delay, r.Respond.Trickle = time.Second, &stubbmc.Trickle{Bytes: 1, Every: time.Hour}
	return r
}

// withRelogin serves the first login, to session1, and the re-login a 401 on the ordinal-th read of Systems sets
// off, answered by second; the session list is empty, and more answer too.
func withRelogin(ordinal int, second stubbmc.Rule, more ...stubbmc.Rule) func(*stubbmc.Script) {
	return func(sc *stubbmc.Script) {
		sc.Auth, sc.Sessions = nil, nil
		first := loginHead(session1, "{}")
		first.Match.Ordinal, second.Match.Ordinal = 1, 2
		sc.Rules = append(sc.Rules, first, second,
			answer("GET", "/redfish/v1/Systems", ordinal, 401, []wire.Header{{Name: "Content-Length", Value: "0"}}, ""),
			jsonAnswer("GET", coll, 0, `{"Members":[]}`))
		sc.Rules = append(sc.Rules, more...)
	}
}

func TestLoginBroken(t *testing.T) {
	t.Run("a signal after the login's head: the session taken, deleted, the run stopped on the signal",
		inBubble(func(t *testing.T) {
			b := serve(t, scripted(session1, stalled(loginHead(session1, `{"a":1}`))))
			r, _ := newRun(t, b)
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			released(t, b, w)
			cancel()
			res := w.finish(t)
			ended(t, res, r.Out.Path, 10, "signal")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
			if logout := captured(t, r.Out.Path).Logout; logout != "ok" || res.sum.Logout != nil {
				t.Errorf("logout %q, %v; want ok", logout, res.sum.Logout)
			}
		}))

	t.Run("a signal while the login is unanswered: logout failed and reported, nothing deleted", func(t *testing.T) {
		b := serve(t, scripted(session1, fault("POST", coll, 0, stubbmc.FaultHang)))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		until(t, b, done, "the login", sent("POST", coll))
		cancel()
		res := finish(t, done)
		ended(t, res, r.Out.Path, 10, "signal")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll))
		if logout := captured(t, r.Out.Path).Logout; logout != "failed" || res.sum.Logout == nil {
			t.Errorf("logout %q, %v; want failed, the session the login may have made reported", logout, res.sum.Logout)
		}
	})

	t.Run("a login refused 401 or 403 ends the capture; any other answer leaves it resumable", func(t *testing.T) {
		for status, c := range map[int]struct {
			code      int
			stop      capdir.Stop
			resumable bool
		}{
			401: {11, "auth", false}, 403: {11, "auth", false},
			429: {3, "unreachable", true}, 503: {3, "unreachable", true}, 400: {3, "unreachable", true},
		} {
			t.Run(strconv.Itoa(status), func(t *testing.T) {
				b := serve(t, scripted(session1, answer("POST", coll, 0, status,
					[]wire.Header{{Name: "Content-Length", Value: "0"}}, "")))
				r, _ := newRun(t, b)
				res := complete(t, r)
				ended(t, res, r.Out.Path, c.code, c.stop)
				_, err := os.Lstat(filepath.Join(r.Out.Path, "journal"))
				if kept := err == nil; kept != c.resumable || res.sum.Ended == c.resumable {
					t.Errorf("journal kept %v, ended %v; want resumable %v", kept, res.sum.Ended, c.resumable)
				}
			})
		}
	})

	t.Run("a signal before the login is written: logout none", func(t *testing.T) {
		b := serve(t, scripted(session1, closing("/redfish/v1/")))
		r, d := newRun(t, b)
		dialling := make(chan struct{})
		r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if len(d.addrs()) == 0 {
				return d.dial(ctx, network, addr)
			}
			close(dialling)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		select {
		case <-dialling:
		case <-time.After(wallLimit(t)):
			t.Fatal("the run never opened a second connection")
		}
		cancel()
		res := finish(t, done)
		ended(t, res, r.Out.Path, 10, "signal")
		onlyRequests(t, b, get("/redfish/v1/"))
		if logout := captured(t, r.Out.Path).Logout; logout != "none" || res.sum.Logout != nil {
			t.Errorf("logout %q, %v; want none: no login was sent", logout, res.sum.Logout)
		}
	})

	t.Run("a login head cut after its Location: the session taken and deleted", func(t *testing.T) {
		cut := loginHead(session1, "{}")
		cut.Fault = stubbmc.FaultCloseInHead
		b := serve(t, scripted(session1, cut))
		r, _ := newRun(t, b)
		res := complete(t, r)
		ended(t, res, r.Out.Path, 11, "auth")
		onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
		if logout := captured(t, r.Out.Path).Logout; logout != "ok" || res.sum.Logout != nil {
			t.Errorf("logout %q, %v; want ok", logout, res.sum.Logout)
		}
		if l := lineFor(t, readOut(t, r.Out), "POST", coll); l.Status != 0 || l.Body != nil || l.Error != "EOF" {
			t.Errorf("login line %+v; want status 0, no body, the stream's end", l)
		}
	})

	t.Run("a login head stalled after its Location", func(t *testing.T) {
		for name, c := range map[string]struct {
			signal bool
			code   int
			stop   capdir.Stop
			word   string
		}{
			"then a signal":  {true, 10, "signal", "cancelled"},
			"to the timeout": {false, 11, "auth", "timeout"},
		} {
			t.Run(name+": the session taken and deleted", inBubble(func(t *testing.T) {
				stall := delayed(loginHead(session1, "{}"), time.Second)
				stall.Fault = stubbmc.FaultHangInHead
				b := serve(t, scripted(session1, stall))
				r, _ := newRun(t, b)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				w := launchWatched(t, ctx, r, b)
				released(t, b, w)
				if c.signal {
					cancel()
				}
				res := w.finish(t)
				ended(t, res, r.Out.Path, c.code, c.stop)
				onlyRequests(t, b, get("/redfish/v1/"), post(coll), remove(session1))
				if logout := captured(t, r.Out.Path).Logout; logout != "ok" {
					t.Errorf("logout %q, want ok", logout)
				}
				if l := lineFor(t, readOut(t, r.Out), "POST", coll); l.Status != 0 || l.Error != c.word {
					t.Errorf("login line %+v; want status 0 and %s", l, c.word)
				}
			}))
		}
	})

	for name, c := range map[string]struct {
		login  stubbmc.Rule
		logout string
	}{
		"refused": {answer("POST", coll, 0, 401, []wire.Header{{Name: "Content-Length", Value: "7"}}, `{"a":1}`), "none"},
		"answered without a token": {answer("POST", coll, 0, 201, []wire.Header{{Name: "Location", Value: session1},
			{Name: "Content-Length", Value: "7"}}, `{"a":1}`), "failed"},
	} {
		t.Run("a signal in the body of a login "+name+" ends the run on the signal", inBubble(func(t *testing.T) {
			b := serve(t, scripted(session1, stalled(c.login)))
			r, _ := newRun(t, b)
			ctx, cancel := context.WithCancel(t.Context())
			w := launchWatched(t, ctx, r, b)
			released(t, b, w)
			cancel()
			ended(t, w.finish(t), r.Out.Path, 10, "signal")
			onlyRequests(t, b, get("/redfish/v1/"), post(coll))
			if logout := captured(t, r.Out.Path).Logout; logout != c.logout {
				t.Errorf("logout %q, want %s", logout, c.logout)
			}
		}))
	}

	for name, edit := range map[string]func(*stubbmc.Rule, *int64){
		"cut":          func(r *stubbmc.Rule, _ *int64) { r.Fault = stubbmc.FaultResetMidBody },
		"over the cap": func(_ *stubbmc.Rule, max *int64) { *max = 3 },
	} {
		t.Run("a whole login head with its body "+name+": the run goes on with the session", func(t *testing.T) {
			login := loginHead(session1, `{"a":1}`)
			var max int64 = 1 << 20
			edit(&login, &max)
			b := serve(t, func(sc *stubbmc.Script) {
				scripted(session1, login)(sc)
				addRules(at("/redfish/v1/", "{}"))(sc) // a root within any cap: one past it ends the run
			})
			r, _ := newRun(t, b)
			r.Limits.MaxBody = max
			clean(t, complete(t, r))
			lastIs(t, b, "DELETE", session1)
			if l := lineFor(t, readOut(t, r.Out), "POST", coll); l.Status != 201 || l.Error == "" {
				t.Errorf("login line %+v; want the 201 and the body's error", l)
			}
		})
	}

	t.Run("a signal in a re-login after its head: both sessions deleted", inBubble(func(t *testing.T) {
		session2 := coll + "/2"
		b := serve(t, withRelogin(0, stalled(loginHead(session2, `{"a":1}`)), answer("DELETE", session1, 0, 204, nil, ""),
			answer("DELETE", session2, 0, 204, nil, "")))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		w := launchWatched(t, ctx, r, b)
		released(t, b, w)
		cancel()
		res := w.finish(t)
		ended(t, res, r.Out.Path, 10, "signal")
		log := b.Log()
		for _, s := range []string{session1, session2} {
			if !sent("DELETE", s)(log) {
				t.Errorf("%s was not deleted: %+v", s, log)
			}
		}
		if logout := captured(t, r.Out.Path).Logout; logout != "ok" {
			t.Errorf("logout %q, want ok", logout)
		}
	}))

	t.Run("a signal while a re-login is unanswered: the old session deleted, the new one reported", func(t *testing.T) {
		b := serve(t, withRelogin(1, fault("POST", coll, 0, stubbmc.FaultHang), answer("DELETE", session1, 0, 204, nil, "")))
		r, _ := newRun(t, b)
		ctx, cancel := context.WithCancel(t.Context())
		done := launch(ctx, r)
		until(t, b, done, "the re-login", func(log []stubbmc.Entry) bool { return count(log, "POST", coll) == 2 })
		cancel()
		res := finish(t, done)
		ended(t, res, r.Out.Path, 10, "signal")
		lastIs(t, b, "DELETE", session1)
		if logout := captured(t, r.Out.Path).Logout; logout != "failed" || res.sum.Logout == nil {
			t.Errorf("logout %q, %v; want failed, the session the re-login may have made reported", logout, res.sum.Logout)
		}
	})

	t.Run("a re-login whose old session's DELETE fails the pin ends the run there", func(t *testing.T) {
		cert, leaf := testCertificate(t)
		sum := sha256.Sum256(leaf.Raw)
		session2 := coll + "/2"
		second := loginHead(session2, "{}")
		second.Respond.Headers = append(second.Respond.Headers, wire.Header{Name: "Connection", Value: "close"})
		b := serve(t, func(sc *stubbmc.Script) {
			withRelogin(1, second)(sc)
			withCertificate(cert)(sc)
			// The re-login's answer closes the connection, and the old session's DELETE meets another leaf.
			sc.TLS.Swap = &stubbmc.Swap{Ordinal: 6}
		})
		r, _ := newRun(t, b)
		r.Pin = sum[:]
		ended(t, complete(t, r), r.Out.Path, 3, "pin")
		var sent []string
		for _, l := range readOut(t, r.Out).Requests {
			sent = append(sent, l.Method+" "+l.URL)
		}
		want := []string{"GET /redfish/v1/", "POST " + coll, "GET " + coll, "GET /redfish/v1/Systems", "POST " + coll,
			"DELETE " + session1, "DELETE " + session2}
		if !slices.Equal(sent, want) {
			t.Fatalf("requests.jsonl holds %q, want %q", sent, want)
		}
	})

	t.Run("bytes after the root's answer are not read as the login's", func(t *testing.T) {
		const root = `{"@odata.id":"/redfish/v1/"}`
		stale := "HTTP/1.1 201 Created\r\nX-Auth-Token: stale-token\r\nLocation: " + coll + "/99\r\nContent-Length: 0\r\n\r\n"
		b := serve(t, addRules(answer("GET", "/redfish/v1/", 0, 200, []wire.Header{{Name: "Content-Type",
			Value: "application/json"}, {Name: "Content-Length", Value: strconv.Itoa(len(root))}}, root+stale)))
		r, _ := newRun(t, b)
		clean(t, complete(t, r))
		lastIs(t, b, "DELETE", session1)
		if slices.ContainsFunc(b.Log(), func(e stubbmc.Entry) bool { return e.Target == coll+"/99" }) {
			t.Fatal("the run took the stale answer's session")
		}
		if l := lineFor(t, readOut(t, r.Out), "POST", coll); l.Reused || l.Status != 201 {
			t.Errorf("login line %+v; want its own 201 over a new connection", l)
		}
	})
}

// released lets the stub send the answer it holds for a second, and waits until the run has read it.
func released(t *testing.T, b *bmc, w *watched) {
	t.Helper()
	held(t, b, w.done, time.Second)
	time.Sleep(time.Second)
	synctest.Wait()
}
