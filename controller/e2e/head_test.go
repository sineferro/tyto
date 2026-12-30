// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"reflect"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/null"
)

// The answer to a HEAD keeps the body a GET gets, as the view states its length and leaves it out.
func TestHeadAnswersAsGet(t *testing.T) {
	same := func(t *testing.T, s *controller.Sim, status int, path, query string, h ...wire.Header) {
		t.Helper()
		ask := func(method string) qans {
			r := &controller.Request{Method: method, Path: path, RawQuery: query, Header: h}
			a := flat(s.Do(t.Context(), r))
			if r.Method != method {
				t.Errorf("%s?%s: the view is left with a %s for a %s", path, query, r.Method, method)
			}
			return a
		}
		get, head := ask("GET"), ask("HEAD")
		if get.status != status || !reflect.DeepEqual(head, get) {
			t.Errorf("%s?%s: HEAD = %d %v %.200q;\nGET = %d %v %.200q; want %d and the same", path, query, head.status,
				head.head, head.body, get.status, get.head, get.body, status)
		}
	}
	t.Run("in a replay", func(t *testing.T) {
		s, _ := sim(held{answers: map[string]controller.Resource{"/redfish/v1": root, "/redfish/v1/Gone": gone}, head: own},
			wrapped)
		for path, status := range map[string]int{"/redfish/v1": 200, "/redfish/v1/Gone": 503, "/redfish/v1/Nope": 404,
			"/redfish/v1/Actions/Service.Reset": 404} {
			same(t, s, status, path, "")
		}
	})
	t.Run("with the captured tag in If-None-Match", func(t *testing.T) {
		r := qsim(t, map[string]string{"/redfish/v1": `{"@odata.id":"/redfish/v1"}`}, nil, qServed(2))
		same(t, r.sim, 304, "/redfish/v1", "", wire.Header{Name: "If-None-Match", Value: capturedTag})
	})
	t.Run("of what the controller holds itself, and of a query", func(t *testing.T) {
		r := heldRig(t, qServed(2))
		for path := range heldCollections {
			same(t, r.sim, 200, path, "", basicFor(viewer))
			same(t, r.sim, 200, path, qLevels1, basicFor(viewer))
			same(t, r.sim, 404, path+"/none", "", basicFor(viewer))
			same(t, r.sim, 401, path, "")
		}
	})
	t.Run("of the event stream, whose one place it gives back", func(t *testing.T) {
		r := heldRig(t, qServed(2))
		for _, method := range []string{"HEAD", "HEAD", "GET"} {
			a := r.do(method, heldStream, "", basicFor(viewer))
			if a.Status != 200 || a.Feed == nil || a.Done == nil {
				t.Fatalf("%s of the stream = %d, want it open", method, a.Status)
			}
			a.Done()
		}
	})
	t.Run("asked of the controller's own answer, as a relay asks it", func(t *testing.T) {
		s, clk := sim(held{answers: map[string]controller.Resource{"/redfish/v1": root}, head: own}, wrapped)
		view := controller.Live(null.New(clk).View())
		if got := s.Answer(t.Context(), &controller.Request{Method: "HEAD", Path: "/redfish/v1"}, view); got.Status != 200 {
			t.Errorf("HEAD = %d, want the captured 200", got.Status)
		}
	})
	t.Run("and the log lists it as the HEAD it was", func(t *testing.T) {
		r := rigged(t, rulesA, treeWith(420), "seed-head-log")
		r.do("HEAD", "/redfish/v1", "")
		if got := r.sim.Log(); len(got) != 1 || got[0].Method != "HEAD" || got[0].Status != 200 {
			t.Errorf("log %+v, want one HEAD answered 200", got)
		}
	})
}
