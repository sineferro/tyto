// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/scenario"
)

const (
	systemPath = "/redfish/v1/Systems/Self"
	imagePath  = "/redfish/v1/UpdateService/FirmwareInventory/Active"
)

// worldAt is the roost at dir opened.
func worldAt(t *testing.T, dir string) *world {
	t.Helper()
	r, err := roostdir.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	w, err := open(r)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// served is the engine of machine name of w, serving bundle.
func servedOn(t *testing.T, w *world, name, bundle string) *engine {
	t.Helper()
	return servedLate(t, w, name, bundle, func() *world { return w })
}

// servedLate is servedOn for a node that moves to the levels of the world later says, read when it moves.
func servedLate(t *testing.T, w *world, name, bundle string, later func() *world) *engine {
	t.Helper()
	i := slices.IndexFunc(w.machines, func(m *machine) bool { return m.name == name })
	if i < 0 {
		t.Fatalf("no machine %s", name)
	}
	l, _, err := w.r.StartOf(&scenariofile.Scenario{Start: &scenariofile.Start{Bundle: bundle}}, name, w.machines[i].platform)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := admission.Resolve(w.r, admission.For(l))
	if err != nil {
		t.Fatal(err)
	}
	e := newEngine(w, w.machines[i], nil, nil)
	t.Cleanup(e.close)
	n, err := serve(t.Context(), rs, epoch, func(bundle string) (*admission.Resolved, error) {
		return later().levelTo(w.machines[i])(bundle)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.hold(n)
	return e
}

// now is the engine's node's clock.
func now(t *testing.T, e *engine) time.Time {
	t.Helper()
	code, body, err := e.send(t.Context(), http.MethodGet, "/admin/v1/clock", nil, maxAnswer)
	var c struct{ Now time.Time }
	if err != nil || code != 200 || json.Unmarshal(body, &c) != nil {
		t.Fatalf("the clock answered %d, %v", code, err)
	}
	return c.Now
}

func TestEngineOperate(t *testing.T) {
	e := servedOn(t, worldAt(t, copied(t)), "levels", "b1")
	ctx := t.Context()
	t.Run("an act is made through the operator API, and the status it answers is given", func(t *testing.T) {
		if code, _, err := e.Operate(ctx, scenariofile.ActClockAdvance, []byte(`{"by":"90s"}`)); err != nil || code != 200 {
			t.Fatalf("Operate = %d, %v", code, err)
		}
		if got := now(t, e); !got.Equal(epoch.Add(90 * time.Second)) {
			t.Errorf("the clock reads %v", got)
		}
	})
	t.Run("a wait's advance of a driven clock is the operator's", func(t *testing.T) {
		before := now(t, e)
		if code, _, err := e.Operate(ctx, scenario.WaitAdvance, []byte(`{"by":"5s"}`)); err != nil || code != 200 {
			t.Fatalf("Operate = %d, %v", code, err)
		}
		if got := now(t, e); !got.Equal(before.Add(5 * time.Second)) {
			t.Errorf("the clock reads %v, want %v", got, before.Add(5*time.Second))
		}
	})
	t.Run("an act the node refuses is its status and its reason, not an error", func(t *testing.T) {
		code, reason, err := e.Operate(ctx, "machine-button", []byte(`{"computer":"nosuch"}`))
		if err != nil || code != 400 || reason != "invalid" {
			t.Errorf("Operate = %d %q, %v; want 400 and its reason", code, reason, err)
		}
	})
	t.Run("a step that fails on its status says the reason, and nothing of a body that gives none", func(t *testing.T) {
		s, err := worldAt(t, machines.Crafted(t, machines.Write("scenarios/t.yaml", "apiVersion: tyto/v1\nkind: Scenario\n"+
			"steps:\n  - operator: {act: machine-button, body: {computer: nosuch}}\n"))).r.Scenario("t")
		if err != nil {
			t.Fatal(err)
		}
		said := func(tg scenario.Target) string {
			rep, err := scenario.Run(ctx, s, tg)
			if err != nil {
				t.Fatal(err)
			}
			return rep.Failure.Why
		}
		if got := said(e.target()); got != "outcome 400 invalid" {
			t.Errorf("the step failed as %q, want outcome 400 invalid", got)
		}
		kept := e.admin
		defer func() { e.admin = kept }()
		e.admin = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"reason":"Marked Text"}`))}, nil
		})}
		if got := said(e.target()); got != "outcome 400" {
			t.Errorf("the step failed as %q, want outcome 400 alone", got)
		}
	})
	t.Run("an act the API lacks is no call", func(t *testing.T) {
		if code, _, err := e.Operate(ctx, "nosuch", nil); !errors.Is(err, errNoAct) || code != 0 {
			t.Errorf("Operate = %d, %v", code, err)
		}
	})
	t.Run("status is the operator's document", func(t *testing.T) {
		b, err := e.Status(ctx)
		if err != nil || !json.Valid(b) || !strings.Contains(string(b), "runValidity") {
			t.Errorf("Status = %q, %v", b, err)
		}
	})
	t.Run("an answer past the bound is no answer, and one at it is", func(t *testing.T) {
		code, body, err := e.send(ctx, http.MethodGet, "/admin/v1/clock", nil, maxAnswer)
		if err != nil || code != 200 {
			t.Fatal(code, err)
		}
		if _, _, err := e.send(ctx, http.MethodGet, "/admin/v1/clock", nil, int64(len(body))); err != nil {
			t.Errorf("an answer of exactly the bound was refused: %v", err)
		}
		_, got, err := e.send(ctx, http.MethodGet, "/admin/v1/clock", nil, int64(len(body))-1)
		if !errors.Is(err, errLevel) || got != nil {
			t.Errorf("an answer past the bound gave %q, %v", got, err)
		}
	})
	t.Run("a node the token does not open to answers no status", func(t *testing.T) {
		bad := *e
		bad.admin = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 401, Body: http.NoBody, Request: r}, nil
		})}
		if b, err := bad.Status(ctx); err == nil || b != nil {
			t.Errorf("Status = %q, %v", b, err)
		}
	})
}

// Machines run in parallel, each on its own engine: one engine closing must not close the connections another has open
// to its node, which would break a request just made on one.
func TestEngineCloseIsItsOwn(t *testing.T) {
	var conns atomic.Int32
	srv := testkit.Unstarted(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	running, ending := newEngine(nil, nil, nil, nil), newEngine(nil, nil, nil, nil)
	t.Cleanup(running.close)
	for i := range 2 {
		resp, err := running.admin.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if i == 0 {
			ending.close()
		}
	}
	if n := conns.Load(); n != 1 {
		t.Errorf("two operator requests of one engine, another engine closing between them, made %d connections; want 1", n)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEngineCaptured(t *testing.T) {
	dir := copied(t)
	w := worldAt(t, dir)
	e := servedOn(t, w, "levels", "b1")
	t.Run("the capture's body at a path, with or without a trailing slash", func(t *testing.T) {
		for _, p := range []string{systemPath, systemPath + "/"} {
			if b, ok := e.Captured(p); !ok || !strings.Contains(string(b), "LEVELS-SYSTEM") {
				t.Errorf("Captured(%q) = %q, %v", p, b, ok)
			}
		}
	})
	t.Run("a path the capture lacks is none", func(t *testing.T) {
		if b, ok := e.Captured("/redfish/v1/NoSuchThing"); ok || b != nil {
			t.Errorf("Captured = %q, %v", b, ok)
		}
	})
	t.Run("the head the capture holds", func(t *testing.T) {
		status, head, ok := e.CapturedHead(systemPath)
		if !ok || status != 200 || head.Get("Content-Type") == "" {
			t.Errorf("CapturedHead = %d, %v, %v", status, head, ok)
		}
		if _, _, ok := e.CapturedHead("/redfish/v1/NoSuchThing"); ok {
			t.Error("a head was held at a path the capture lacks")
		}
	})
	t.Run("a modelled machine binds the pointers its model writes, and a machine that replays binds none", func(t *testing.T) {
		if got := e.BoundTo(systemPath); !slices.Contains(got, "/PowerState") {
			t.Errorf("Bound = %v, want /PowerState among them", got)
		}
		if got := e.BoundTo("/redfish/v1/NoSuchThing"); len(got) != 0 {
			t.Errorf("Bound = %v at a path nothing is bound at", got)
		}
		replay := servedOn(t, w, "replay", "")
		if got := replay.BoundTo(systemPath); len(got) != 0 {
			t.Errorf("a replay binds %v", got)
		}
	})
	t.Run("a require reads the capture's bodies alone, and no head", func(t *testing.T) {
		d := dataNode{e.cur.n.Capture()}
		if b, ok := d.Captured(systemPath + "/"); !ok || len(b) == 0 {
			t.Errorf("Captured = %q, %v", b, ok)
		}
		if status, head, ok := d.CapturedHead(systemPath); ok || status != 0 || head != nil {
			t.Errorf("CapturedHead = %d, %v, %v; want none", status, head, ok)
		}
		if _, _, err := d.Operate(t.Context(), "x", nil); err == nil {
			t.Error("a data node made an act")
		}
	})
}

func TestEngineRedirect(t *testing.T) {
	moved := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}
	web, admin := testkit.Unstarted(t, http.HandlerFunc(moved)), testkit.Unstarted(t, http.HandlerFunc(moved))
	web.StartTLS()
	admin.Start()
	t.Cleanup(web.Close)
	t.Cleanup(admin.Close)
	e := newEngine(nil, nil, nil, nil)
	t.Cleanup(e.close)
	for name, c := range map[string]struct {
		client *http.Client
		url    string
	}{"redfish": {e.web, web.URL}, "operator": {e.admin, admin.URL}} {
		for path, want := range map[string]int{"/here": http.StatusFound, "/elsewhere": http.StatusOK} {
			resp, err := c.client.Get(c.url + path)
			if err != nil {
				t.Fatalf("%s %s: %v", name, path, err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%s %s = %d, want %d: a redirect is answered as it came", name, path, resp.StatusCode, want)
			}
		}
	}
}

func TestEngineLevel(t *testing.T) {
	dir := copied(t)
	w := worldAt(t, dir)
	t.Run("the node is moved to the other bundle, at the same clock and the same address", func(t *testing.T) {
		e := servedOn(t, w, "levels", "b1")
		if _, _, err := e.Operate(t.Context(), scenariofile.ActClockAdvance, []byte(`{"by":"90s"}`)); err != nil {
			t.Fatal(err)
		}
		was, addr := e.cur, e.cur.n.RedfishAddr().String()
		if err := e.Level(t.Context(), "b2"); err != nil {
			t.Fatal(err)
		}
		if e.cur != was || e.target().Redfish != "https://"+addr || e.cur.n.RedfishAddr().String() != addr {
			t.Error("the machine moved to another node or address")
		}
		if got := now(t, e); !got.Equal(epoch.Add(90 * time.Second)) {
			t.Errorf("the clock reads %v, want it kept", got)
		}
		if b, _ := e.Captured(imagePath); !strings.Contains(string(b), "L2") {
			t.Errorf("the capture reads %s after the step", b)
		}
		if !listening(addr) {
			t.Error("the node no longer listens")
		}
	})
	t.Run("a bundle the tree lacks is refused", func(t *testing.T) {
		e := servedOn(t, w, "levels", "b1")
		was := e.cur
		if err := e.Level(t.Context(), "b9"); !errors.Is(err, errLevel) || e.cur != was {
			t.Errorf("err = %v, node replaced %v", err, e.cur != was)
		}
		if !listening(was.n.RedfishAddr().String()) {
			t.Error("the refused step stopped the node")
		}
	})
	t.Run("a machine that replays has no level to move, and is refused", func(t *testing.T) {
		e := servedOn(t, w, "replay", "")
		was := e.cur
		if err := e.Level(t.Context(), "b2"); !errors.Is(err, errLevel) || e.cur != was {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a pair whose state does not fit is refused whole, and the node keeps serving what it held", func(t *testing.T) {
		local := copied(t)
		before := worldAt(t, local)
		var after *world
		e := servedLate(t, before, "levels", "b1", func() *world { return after })
		code, _, err := e.Operate(t.Context(), "machine-button-hold", []byte(`{"computer":"host"}`))
		if err != nil || code != 204 {
			t.Fatal(code, err)
		}
		hw := filepath.Join(local, "platforms", "levels", "hardware.yaml")
		was, err := os.ReadFile(hw)
		if err != nil {
			t.Fatal(err)
		}
		more := strings.Replace(string(was), "computers:\n", "computers:\n  spare: {}\n", 1)
		more = strings.Replace(more, "statechart:\n", "statechart:\n  spare: {regions: [power]}\n", 1)
		if more == string(was) || os.WriteFile(hw, []byte(more), 0o600) != nil {
			t.Fatal("the local tree could not be changed")
		}
		after = worldAt(t, local)
		held := e.cur
		if err := e.Level(t.Context(), "b2"); !errors.Is(err, errLevel) {
			t.Fatalf("an unfit pair gave %v, want a refusal", err)
		}
		if e.cur != held || !listening(held.n.RedfishAddr().String()) {
			t.Error("the refused step replaced the node")
		}
		code, _, err = e.Operate(t.Context(), "machine-button-hold", []byte(`{"computer":"host"}`))
		if err != nil || code != 204 {
			t.Errorf("the node refused an act after the refused step: %d, %v", code, err)
		}
	})
}
