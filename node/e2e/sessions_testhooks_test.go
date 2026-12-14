// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// wallNode serves a on the wall clock, returning the node and a stop that ends it and returns what Serve did.
func wallNode(t *testing.T, a answers) (*node.Node, func() error) {
	t.Helper()
	cfg := rootCfg(t, testkit.Loopback())
	cfg.Capture, cfg.Seed, cfg.Profiles = sessionStore(t, a), []byte("node-seed"), withRules(t, nil)
	cfg.Accounts = []controller.Account{nodeAdmin}
	n, err := cfg.New(t, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	stopped := false
	var served error
	stop := func() error {
		if !stopped {
			stopped = true
			cancel()
			select {
			case served = <-done:
			case <-time.After(failsafe):
				served = errors.New("Serve did not return once its context ended")
			}
		}
		return served
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return n, stop
}

func TestSessionDeleteHang(t *testing.T) {
	t.Run("T-REPLAY-152", func(t *testing.T) {
		n, stop := wallNode(t, sessionCapture(300))
		armed(t, n, `{"kind":"hang","method":"DELETE","path":"`+sessionsAt+`/*"}`)
		token, location := login(t, n)
		hung, hungBr := raw(t, n)
		if _, err := io.WriteString(hung, "DELETE "+location+" HTTP/1.1\r\nX-Auth-Token: "+token+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		taken := func() bool {
			for _, e := range requestLog(t, n) {
				if e.Method == "DELETE" && e.Fault == "hang" {
					return true
				}
			}
			return false
		}
		for deadline := time.Now().Add(failsafe); !taken(); {
			if time.Now().After(deadline) {
				t.Fatal("the DELETE was never accepted")
			}
			time.Sleep(time.Millisecond)
		}
		readsWith(t, n, "another path on the listener during the hang", token)
		if got := n.Sim().Sessions(); got != 1 {
			t.Errorf("%d sessions during the hang, want the one the DELETE named still live", got)
		}
		login(t, n)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if err := hung.SetReadDeadline(time.Now().Add(failsafe)); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(hungBr)
		var ne interface{ Timeout() bool }
		if len(b) != 0 || errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("the hung DELETE read %q, %v by shutdown; want never answered, its connection closed", b, err)
		}
	})
	t.Run("a write held after its head holds no other write", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		armed(t, n, `{"kind":"hang","method":"POST","path":"`+sessionsAt+`","bytes":0,"count":1}`)
		held, heldBr := raw(t, n)
		body := loginJSON(nodeAdmin)
		if _, err := io.WriteString(held, "POST "+sessionsAt+" HTTP/1.1\r\nContent-Type: application/json\r\n"+
			"Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body); err != nil {
			t.Fatal(err)
		}
		if status, closed := answerOrClose(t, held, heldBr); closed || status != 201 {
			t.Fatalf("the held create sent %d (closed %v), want its 201 head", status, closed)
		}
		token, location := login(t, n)
		if r := redfishDo(t, n, "DELETE", location, "", "X-Auth-Token", token); r.Status/100 != 2 {
			t.Errorf("a logout while a create is held = %d, want answered", r.Status)
		}
		if got := n.Sim().Sessions(); got != 1 {
			t.Errorf("%d sessions, want the held create's alone", got)
		}
	})
	t.Run("a write held by latency holds no other write", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		n := replayNode(t, sessionCapture(300), clk, nil)
		armed(t, n, `{"kind":"latency","method":"POST","path":"`+sessionsAt+`","delay":"30s","count":1}`)
		held, heldBr := raw(t, n)
		body := loginJSON(nodeAdmin)
		if _, err := io.WriteString(held, "POST "+sessionsAt+" HTTP/1.1\r\nContent-Type: application/json\r\n"+
			"Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body); err != nil {
			t.Fatal(err)
		}
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		token, location := login(t, n)
		if r := redfishDo(t, n, "DELETE", location, "", "X-Auth-Token", token); r.Status/100 != 2 {
			t.Errorf("a logout while a create is held = %d, want answered", r.Status)
		}
		clk.Advance(30 * time.Second)
		if status, closed := answerOrClose(t, held, heldBr); closed || status != 201 {
			t.Errorf("the held create, its delay past: %d (closed %v), want its 201", status, closed)
		}
	})
}

// A create held after its head on the modelled node holds no other write, and the session it made stays live.
func TestModelHeldCreate(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		r := firstModelled(t, m)
		if r.n.Validity().Mode.Run != operator.RunModelled {
			t.Fatal("the machine was served as a replay, not modelled")
		}
		armed(t, r.n, `{"kind":"hang","method":"POST","path":"`+sessionsAt+`","bytes":0,"count":1}`)
		held, heldBr := raw(t, r.n)
		body := loginJSON(replayAccount)
		if _, err := io.WriteString(held, "POST "+sessionsAt+" HTTP/1.1\r\nContent-Type: application/json\r\n"+
			"Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body); err != nil {
			t.Fatal(err)
		}
		if status, closed := answerOrClose(t, held, heldBr); closed || status != 201 {
			t.Fatalf("the held create sent %d (closed %v), want its 201 head", status, closed)
		}
		if l := faultList(t, r.n); len(l) != 1 || l[0].Applied != 1 {
			t.Errorf("faults %+v, want the one armed, applied once", l)
		}
		next := redfishDo(t, r.n, "POST", sessionsAt, body, "Content-Type", "application/json")
		if next.Status != 201 {
			t.Fatalf("a create while one is held = %d, want 201", next.Status)
		}
		if got := r.n.Sim().Sessions(); got != 2 {
			t.Errorf("%d sessions, want the held create's and the later one", got)
		}
		if out := redfishDo(t, r.n, "DELETE", next.Header.Get("Location"), "", "X-Auth-Token",
			next.Header.Get("X-Auth-Token")); out.Status/100 != 2 {
			t.Errorf("a logout while a create is held = %d, want answered", out.Status)
		}
	})
}

// Credentials that are wrong are refused as the service refuses them: a read with an invalid token as the capture's
// own invalid-token probe was answered, whatever the token, and a login with a wrong password in the profile's login
// refusal form, which no probe captures, leaving no session behind.
func TestBadCredentials(t *testing.T) {
	t.Parallel()
	probed := probedQuery(t)
	t.Run("T-REPLAY-066", func(t *testing.T) {
		check := func(t *testing.T, ref reference) {
			r := replaying(t, ref.Store, ref.Table)
			p, ok := probeAnswers(t, ref.Store)["invalid-token"]
			if !ok {
				t.Fatalf("%s: the capture holds no invalid-token probe", ref.Name)
			}
			anon := *r
			anon.account = controller.Account{}
			for _, token := range []string{"tyto-probe-invalid-token", "0123456789abcdef0123456789abcdef"} {
				asCaptured(t, ref.Name+": GET "+p.Target+" with an invalid token",
					fetchWith(t, &anon, "GET", p.Target, wire.Header{Name: "X-Auth-Token", Value: token}), *p.Answer)
			}
			login := func(password string) *wire.Response {
				t.Helper()
				return anon.fetch(t, "POST", sessionsAt,
					fmt.Sprintf(`{"UserName": %q, "Password": %q}`, r.account.UserName, password))
			}
			refusal := r.profile.Sessions.LoginRefused.V
			var want []string
			for _, h := range refusal.Headers {
				want = append(want, h[0]+": "+h[1])
			}
			// The form names no length; the listener frames the body with its own.
			got := login(r.account.Password + "-wrong")
			framed := slices.DeleteFunc(head(got.Headers), func(h string) bool {
				return h == fmt.Sprintf("Content-Length: %d", len(got.Body))
			})
			differs(t, ref.Name+": a login with a wrong password", got.Status, framed, got.Body, refusal.Status, want,
				[]byte(refusal.Body))
			if n := r.n.Sim().Sessions(); n != 0 {
				t.Errorf("%s: %d sessions after a refused login, want none", ref.Name, n)
			}
			if got := login(r.account.Password); got.Status != 201 {
				t.Errorf("%s: a login with the right password = %d, want 201", ref.Name, got.Status)
			}
		}
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			ref := machineReference(t, m)
			check(t, ref)
			// What the machine says its BMC answers a read with an invalid token with is what the replay's crawl was given.
			held, want := probeAnswers(t, ref.Store)["invalid-token"], m.Machine.Answers.Unauthorized.Status
			if held.Answer.Status != want {
				t.Errorf("the invalid-token probe was answered %d, the machine file says %d", held.Answer.Status, want)
			}
		})
		check(t, probed)
	})
}
