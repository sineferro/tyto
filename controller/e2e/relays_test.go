// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/null"
)

// answering is a relay that answers with its own tag, opens as open says and gives its own not-ready body and depth.
type answering struct {
	tag      string
	open     bool
	notReady string
	levels   int
	paths    []string
	frozen   []*controller.Frozen // the copy each request it was asked answers on
}

func (r *answering) Open(machine.Instant) bool { return r.open }

func (r *answering) Relay(_ context.Context, req *controller.Request, _ controller.View) controller.Answer {
	r.paths, r.frozen = append(r.paths, req.Path), append(r.frozen, req.Frozen())
	return controller.Answer{Status: 200, Body: []byte(r.tag)}
}

func (r *answering) Failure(path string, status int, _ controller.View) controller.Answer {
	return controller.Answer{Status: status, Body: []byte("failure of " + r.tag + " at " + path)}
}

func (r *answering) NotReady() []byte { return []byte(r.notReady) }

func (r *answering) Queries() profile.Queries {
	return profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{"": {V: profile.Expansion{Levels: r.levels}}}}
}

func (*answering) Owner() *controller.Sim { return nil }

// twoRelays is a controller that relays the paths under /a/ to one relay and those under /b/ to another, and answers
// the rest from bodies.
func twoRelays(t *testing.T, a, b *answering, bodies map[string]string, opts ...controller.Option) (*controller.Sim,
	*clock.Driven) {
	t.Helper()
	answers := map[string]controller.Resource{}
	for p, body := range bodies {
		answers[p] = controller.Resource{Status: 200, Body: []byte(body), Header: hdr("ETag", capturedTag)}
	}
	clk := clock.NewDriven(epoch)
	route := controller.WithRelays(func(p string) controller.Relayer {
		switch {
		case strings.HasPrefix(p, "/a/"):
			return a
		case strings.HasPrefix(p, "/b/"):
			return b
		}
		return nil
	})
	s, err := controller.New(held{answers: answers, head: own}, wrapped, null.New(clk), clk,
		append([]controller.Option{route}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

func TestRelaysRoute(t *testing.T) {
	a, b := &answering{tag: "A", open: true}, &answering{tag: "B", open: true}
	s, _ := twoRelays(t, a, b, map[string]string{"/redfish/v1": `{"Id":"own"}`})
	t.Run("each relayed path reaches its own relay alone", func(t *testing.T) {
		for path, want := range map[string]string{"/a/1": "A", "/b/1": "B"} {
			if got := ask(s, "GET", path); string(got.Body) != want {
				t.Errorf("GET %s = %s, want %s's answer", path, got.Body, want)
			}
		}
		if len(a.paths) != 1 || a.paths[0] != "/a/1" || len(b.paths) != 1 || b.paths[0] != "/b/1" {
			t.Errorf("relay A saw %v and relay B %v, want one path each, their own", a.paths, b.paths)
		}
	})
	t.Run("a path of the controller's own reaches neither", func(t *testing.T) {
		if got := ask(s, "GET", "/redfish/v1"); got.Status != 200 || string(got.Body) != `{"Id":"own"}` {
			t.Errorf("GET of an own path = %d %s, want its own body", got.Status, got.Body)
		}
		if len(a.paths) != 1 || len(b.paths) != 1 {
			t.Errorf("an own path reached a relay: %v %v", a.paths, b.paths)
		}
	})
}

func TestRelaysShutApart(t *testing.T) {
	a := &answering{tag: "A", notReady: `{"error":{"code":"a not ready"}}`}
	b := &answering{tag: "B", open: true, notReady: `{"error":{"code":"b not ready"}}`}
	s, clk := twoRelays(t, a, b, nil)
	got := ask(s, "GET", "/a/1")
	if got.Status != 503 || string(got.Body) != a.notReady || len(a.paths) != 0 {
		t.Errorf("a shut relay's path = %d %s, want 503 in its own not-ready form, not relayed", got.Status, got.Body)
	}
	if got := ask(s, "GET", "/b/1"); got.Status != 200 || string(got.Body) != "B" {
		t.Errorf("an open relay's path beside a shut one = %d %s, want its own 200", got.Status, got.Body)
	}
	a.open, b.open = true, false
	if got := ask(s, "GET", "/b/1"); got.Status != 503 || string(got.Body) != b.notReady {
		t.Errorf("the other relay shut = %d %s, want 503 in that relay's form, not the first's", got.Status, got.Body)
	}
	t.Run("Shut answers a path in the form of the relay that owns it, and an own path in the general error", func(t *testing.T) {
		snap := null.New(clk).View()
		if got := s.Shut("/a/x", snap); string(got.Body) != a.notReady {
			t.Errorf("Shut of A's path = %s, want A's form", got.Body)
		}
		if got := s.Shut("/b/x", snap); string(got.Body) != b.notReady {
			t.Errorf("Shut of B's path = %s, want B's form", got.Body)
		}
		if got := s.Shut("/redfish/v1", snap); !strings.Contains(string(got.Body), "GeneralError") {
			t.Errorf("Shut of an own path = %s, want the general error", got.Body)
		}
	})
}

func TestRelaysFailure(t *testing.T) {
	a, b := &answering{tag: "A", open: true}, &answering{tag: "B", open: true}
	s, _ := twoRelays(t, a, b, nil)
	if got := s.Failure("/a/1", 502); string(got.Body) != "failure of A at /a/1" {
		t.Errorf("the failure at A's path = %s, want A's", got.Body)
	}
	if got := s.Failure("/b/1", 502); string(got.Body) != "failure of B at /b/1" {
		t.Errorf("the failure at B's path = %s, want B's", got.Body)
	}
	if got := s.Failure("/redfish/v1/x", 502); strings.Contains(string(got.Body), "failure of") || got.Status != 502 {
		t.Errorf("the failure at an own path = %d %s, want the controller's own", got.Status, got.Body)
	}
	a.open, a.notReady = false, "A not ready"
	if got := s.Failure("/a/1", 502); got.Status != 503 || string(got.Body) != a.notReady || !got.Standin {
		t.Errorf("the failure at a shut relay's path = %d %s, standin %v; want the not-ready form, standing in",
			got.Status, got.Body, got.Standin)
	}
	if got := s.Failure("/redfish/v1/x", 502); got.Status != 502 || got.Standin {
		t.Errorf("the failure at an own path beside a shut relay = %d, standin %v; want the controller's own", got.Status,
			got.Standin)
	}
}

func TestRelaysExpandDepth(t *testing.T) {
	bodies := map[string]string{
		"/redfish/v1/Coll": `{"Members":[{"@odata.id":"/a/1"},{"@odata.id":"/b/1"}]}`,
		"/a/1":             `{"Id":"a1","Child":{"@odata.id":"/a/2"}}`, "/a/2": `{"Id":"a2"}`,
		"/b/1": `{"Id":"b1","Child":{"@odata.id":"/b/2"}}`, "/b/2": `{"Id":"b2"}`,
	}
	r := reader{bodies: bodies}
	expand := func(a, b *answering) string {
		reads := controller.WithQueries(controller.Reads{From: r, Bounds: redfish.ExpandLimits{Bodies: 64, Bytes: 1 << 20},
			Bounded: func() {}, Queries: profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{
				"": {V: profile.Expansion{Levels: 3}}}}})
		s, _ := twoRelays(t, a, b, bodies, reads)
		got := s.Do(context.Background(), &controller.Request{Method: "GET", Path: "/redfish/v1/Coll",
			RawQuery: "$expand=.($levels=3)"})
		if got.Done != nil {
			defer got.Done()
		}
		return string(got.Body) + string(joined(got.Parts))
	}
	// A relay that is open answers nothing here: the expand reads the capture, down to the depth of each relay's own.
	shallow, deep := &answering{tag: "A", open: true, levels: 0}, &answering{tag: "B", open: true, levels: 3}
	got := expand(shallow, deep)
	if !strings.Contains(got, `{"Id":"a1","Child":{"@odata.id":"/a/2"}}`) {
		t.Errorf("expand = %s, want the shallow relay's member inlined and its child left a reference", got)
	}
	if !strings.Contains(got, `{"Id":"b1","Child":{"Id":"b2"}}`) {
		t.Errorf("expand = %s, want the deep relay's member inlined with its child", got)
	}
	t.Run("a shut relay's member is inlined in its own not-ready form, an open one's as it is", func(t *testing.T) {
		shut := &answering{tag: "A", notReady: `{"error":{"code":"a not ready"}}`, levels: 3}
		open := &answering{tag: "B", open: true, notReady: `{"error":{"code":"b not ready"}}`, levels: 3}
		got := expand(shut, open)
		if !strings.Contains(got, shut.notReady) || strings.Contains(got, `"Id":"a1"`) {
			t.Errorf("expand = %s, want A's member in A's not-ready form", got)
		}
		if !strings.Contains(got, `{"Id":"b1","Child":{"Id":"b2"}}`) || strings.Contains(got, open.notReady) {
			t.Errorf("expand = %s, want B's member inlined as captured", got)
		}
	})
}

func TestWithBootIdentifiesTheController(t *testing.T) {
	clk := clock.NewDriven(epoch)
	build := func(opts ...controller.Option) (*controller.Sim, *machinetest.Machine) {
		m := machinetest.New(clk, nil)
		m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
			return machine.Result{Outcome: machine.Applied}, nil
		})
		s, err := controller.New(held{head: own}, direct, m, clk, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return s, m
	}
	t.Run("a controller with an id and no writes resets its own target on the machine", func(t *testing.T) {
		s, m := build(controller.WithBootTime("far", 0))
		s.Reset()
		cmds := m.Commands()
		want := machine.Command{From: machine.Source{Kind: machine.Controller, ID: "far"},
			Act: machine.Reset{Target: "far", Class: machine.ControllerReset}}
		if len(cmds) != 1 || cmds[0].From != want.From || cmds[0].Act.(machine.Reset) != want.Act {
			t.Errorf("commands %+v, want the one reset of far", cmds)
		}
	})
	t.Run("a controller with no id issues none", func(t *testing.T) {
		s, m := build()
		s.Reset()
		if got := m.Commands(); len(got) != 0 {
			t.Errorf("commands %+v, want none", got)
		}
	})
	t.Run("writes with no id are refused in the controller's own words, and with the id they build", func(t *testing.T) {
		w := writesWith(formsA, &recBinder{})
		_, err := controller.New(writeTree(), direct, null.New(clk), clk, controller.WithWrites(w))
		if err == nil || errors.Is(err, controller.ErrWrites) {
			t.Errorf("New with writes and no id = %v, want a refusal that is not ErrWrites", err)
		}
		if _, err := controller.New(writeTree(), direct, null.New(clk), clk, controller.WithWrites(w),
			controller.WithBootTime("bmc", 0)); err != nil {
			t.Errorf("New with writes and an id = %v", err)
		}
	})
}
