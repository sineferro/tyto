// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestPick(t *testing.T) {
	answer := func(status int) stubbmc.Respond { return stubbmc.Respond{Status: status} }
	s := &stubbmc.Script{Rules: []stubbmc.Rule{
		{Match: stubbmc.Match{Method: http.MethodGet, Path: "/a", Query: "x"}, Respond: answer(201)},
		{Match: stubbmc.Match{Method: http.MethodGet, Path: "/a"}, Respond: answer(202)},
		{Match: stubbmc.Match{Method: http.MethodGet, Path: "/a"}, Respond: answer(203)},
		{Match: stubbmc.Match{Method: http.MethodGet, Path: "/b/*"}, Respond: answer(204)},
		{Match: stubbmc.Match{Method: http.MethodGet, Path: "/c", Ordinal: 2}, Respond: answer(205)},
	}}
	for target, want := range map[string]int{"/a?x": 201, "/a?y": 202, "/a": 202, "/b/q": 204, "/c": 0, "/d": 0} {
		r, ok := s.Pick(http.MethodGet, target)
		if got := r.Respond.Status; ok != (want != 0) || got != want {
			t.Errorf("%s: picked %d (%v), want %d", target, got, ok, want)
		}
	}
	if _, ok := s.Pick(http.MethodDelete, "/a"); ok {
		t.Error("a rule for GET picked for a DELETE")
	}
}

func TestRuleFunc(t *testing.T) {
	d := clock.NewDriven(epoch)
	s := stubbmc.New(&stubbmc.Script{Rules: []stubbmc.Rule{{Func: func(e stubbmc.Entry) stubbmc.Respond {
		body := []byte(e.Method + " " + e.Target + " at " + d.Now().Format("15:04:05"))
		d.Advance(time.Minute)
		return stubbmc.Respond{Status: http.StatusAccepted, Reason: "Accepted", Body: body,
			Headers: []wire.Header{{Name: "Content-Length", Value: strconv.Itoa(len(body))}}}
	}}}}, d)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for i, want := range []string{"GET /a?x=1 at 12:00:00", "GET /b at 12:01:00"} {
		target := "/a?x=1"
		if i == 1 {
			target = "/b"
		}
		code, body := exchange(t, s.Addr(), get(target))
		if code != http.StatusAccepted || string(body) != want {
			t.Errorf("request %d: %d %q, want 202 %q", i+1, code, body, want)
		}
	}
	bad := &stubbmc.Script{Rules: []stubbmc.Rule{{Func: func(stubbmc.Entry) stubbmc.Respond { return stubbmc.Respond{} },
		Respond: stubbmc.Respond{Status: 200}}}}
	if err := stubbmc.New(bad, d).Start(); err == nil {
		t.Error("a rule with a Func and a Respond started")
	}
}
