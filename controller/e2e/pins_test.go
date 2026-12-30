// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/machine/null"
)

const systemOne = "/redfish/v1/Systems/1"

// pinDouble stands in for the operator's pins: it answers a read of overPath with overBody, and keeps each write,
// refusing them while refuse is set. A write whose value is "park" waits, after it is kept, until release closes.
type pinDouble struct {
	overPath, overBody string
	refuse             bool
	parked, release    chan struct{}

	mu     sync.Mutex
	writes []map[string]string
	order  [][]string // each write's pointers, in the order given
	paths  []string
}

func (d *pinDouble) Over(path string, body []byte) ([]byte, []string) {
	if path != d.overPath {
		return body, nil
	}
	return []byte(d.overBody), []string{"/pinned"}
}

func (d *pinDouble) Write(path string, set []controller.Property) bool {
	got := map[string]string{}
	var order []string
	for _, p := range set {
		got[p.Pointer] = string(p.Value)
		order = append(order, p.Pointer)
	}
	d.mu.Lock()
	d.order = append(d.order, order)
	d.writes = append(d.writes, got)
	d.paths = append(d.paths, path)
	d.mu.Unlock()
	if got["/IndicatorLED"] == `"park"` {
		close(d.parked)
		<-d.release
	}
	return !d.refuse
}

func (d *pinDouble) written() []map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.writes)
}

// pinTree is the session tree with a system to write to and a failure captured beside it.
func pinTree() captured {
	tree := treeWith(420)
	tree[systemOne] = ok200(`{"@odata.id":"/redfish/v1/Systems/1","IndicatorLED":"Off","Boot":{"Target":"None"}}`)
	tree[systemOne+"/Broken"] = controller.Resource{Status: 500, Body: []byte(`{"error":"broken"}`)}
	return tree
}

func pinRig(t *testing.T, d *pinDouble, writes bool) *rig {
	t.Helper()
	return riggedWith(t, rulesA, pinTree(), "seed-pins", controller.WithPins(d, writes))
}

// lastLogged is the newest entry of r's log.
func lastLogged(t *testing.T, r *rig) controller.LogEntry {
	t.Helper()
	log := r.sim.Log()
	if len(log) == 0 {
		t.Fatal("the log is empty")
	}
	return log[len(log)-1]
}

func TestPinnedWrites(t *testing.T) {
	t.Run("a PATCH in pin mode is pinned, each property by its pointer in body order, with no body", func(t *testing.T) {
		d := &pinDouble{}
		r := pinRig(t, d, true)
		got := r.do("PATCH", systemOne, `{"IndicatorLED":"Lit", "Boot":{"Target":"Pxe","a/b~c":[1, 2]},"Empty":{}}`,
			basicFor(admin))
		want := map[string]string{"/IndicatorLED": `"Lit"`, "/Boot/Target": `"Pxe"`, "/Boot/a~1b~0c": `[1, 2]`}
		if w := d.written(); len(w) != 1 || !maps.Equal(w[0], want) || d.paths[0] != systemOne ||
			!slices.Equal(d.order[0], []string{"/IndicatorLED", "/Boot/Target", "/Boot/a~1b~0c"}) {
			t.Errorf("written %v in order %v at %v, want %v in body order at %s", w, d.order, d.paths, want, systemOne)
		}
		if got.Status != 204 || len(got.Body) != 0 || len(got.Parts) != 0 || valueOf(got, "Date") != wireDate(epoch).Value {
			t.Errorf("the PATCH = %d %v %q, want 204 dated now with no body", got.Status, got.Header, got.Body)
		}
		if e := lastLogged(t, r); e.Method != "PATCH" || e.Status != 204 || !e.Pinned {
			t.Errorf("the PATCH is logged %+v, want it marked pinned", e)
		}
	})
	plain := pinRig(t, &pinDouble{}, false)
	refusal := plain.do("PATCH", systemOne, `{"IndicatorLED":"Lit"}`, basicFor(admin))
	if refusal.Status != 405 {
		t.Fatalf("a PATCH without pin mode = %d, want the family's 405", refusal.Status)
	}
	t.Run("a PATCH that is not one object of properties is refused as without pin mode, and writes nothing", func(t *testing.T) {
		for _, body := range []string{`[]`, `{`, `{}`, `{"Empty":{}}`, `{"A":1,"A":2}`, `{"B":{"A":1,"A":2}}`, `"x"`,
			`{"IndicatorLED":"Lit","@odata.etag":"x"}`, `{"Boot":{"@odata.id":"/x"}}`,
			`{"A":1} {}`, `{"A":` + strings.Repeat(`{"A":`, 70) + "1" + strings.Repeat("}", 71)} {
			d := &pinDouble{}
			r := pinRig(t, d, true)
			got := r.do("PATCH", systemOne, body, basicFor(admin))
			if !isForm(got, refusal) || len(d.written()) != 0 || lastLogged(t, r).Pinned {
				t.Errorf("PATCH %.40q = %d %q with %d writes, want the refusal and none", body, got.Status, got.Body,
					len(d.written()))
			}
		}
	})
	t.Run("a PATCH the pins refuse is refused as without pin mode, and is not marked", func(t *testing.T) {
		d := &pinDouble{refuse: true}
		r := pinRig(t, d, true)
		if got := r.do("PATCH", systemOne, `{"IndicatorLED":"Lit"}`, basicFor(admin)); !isForm(got, refusal) ||
			lastLogged(t, r).Pinned {
			t.Errorf("a refused pin = %d %q, want the refusal, unmarked", got.Status, got.Body)
		}
	})
	t.Run("only a PATCH of a captured resource, with credentials, in pin mode, writes", func(t *testing.T) {
		for _, c := range []struct {
			what, method, path string
			writes, basic      bool
		}{
			{"a PUT", "PUT", systemOne, true, true},
			{"a POST", "POST", systemOne, true, true},
			{"a DELETE", "DELETE", systemOne, true, true},
			{"a PATCH without pin mode", "PATCH", systemOne, false, true},
			{"a PATCH without credentials", "PATCH", systemOne, true, false},
			{"a PATCH of an uncaptured path", "PATCH", systemOne + "/Nothing", true, true},
			{"a PATCH of a captured failure", "PATCH", systemOne + "/Broken", true, true},
		} {
			d := &pinDouble{}
			r := pinRig(t, d, c.writes)
			var auth []wire.Header
			if c.basic {
				auth = append(auth, basicFor(admin))
			}
			got := r.do(c.method, c.path, `{"IndicatorLED":"Lit"}`, auth...)
			if got.Status/100 == 2 || len(d.written()) != 0 || lastLogged(t, r).Pinned {
				t.Errorf("%s = %d with %d writes, want refused and none", c.what, got.Status, len(d.written()))
			}
		}
	})
}

func TestPinnedWriteRoles(t *testing.T) {
	operator := controller.Account{UserName: "operator-d", Password: "pw-d-2345", RoleID: "Operator"}
	custom := controller.Account{UserName: "custom-e", Password: "pw-e-6789", RoleID: "NoAccess"}
	rig := func(t *testing.T, d *pinDouble, opts ...controller.Option) *controller.Sim {
		clk := clock.NewDriven(epoch)
		sim, err := controller.New(pinTree(), direct, null.New(clk), clk, append([]controller.Option{
			controller.WithSessions(sessionsFrom([]byte("seed-roles"),
				[]controller.Account{admin, operator, viewer, custom}, rulesA)),
			controller.WithPins(d, true)}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return sim
	}
	patch := func(sim *controller.Sim, path string, a controller.Account) controller.Answer {
		return sim.Do(t.Context(), &controller.Request{Method: "PATCH", Path: path, Body: []byte(`{"IndicatorLED":"Lit"}`),
			Header: []wire.Header{basicFor(a)}})
	}
	t.Run("an Administrator or an Operator may pin a write", func(t *testing.T) {
		for _, a := range []controller.Account{admin, operator} {
			d := &pinDouble{}
			if got := patch(rig(t, d), systemOne, a); got.Status != 204 || len(d.written()) != 1 {
				t.Errorf("%s: PATCH = %d with %d writes, want 204 and one", a.RoleID, got.Status, len(d.written()))
			}
		}
	})
	t.Run("any other role is refused in the family's forbidden form, relayed paths too, and nothing is written",
		func(t *testing.T) {
			for _, a := range []controller.Account{viewer, custom} {
				d := &pinDouble{}
				spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
					return controller.Answer{Status: 204}
				})}
				sim := rig(t, d, relaying(func(p string) bool { return p == "/redfish/v1/Relayed" }, spy))
				for _, path := range []string{systemOne, "/redfish/v1/Relayed"} {
					got := patch(sim, path, a)
					if got.Status != rulesA.Forbidden.Status || string(got.Body) != string(rulesA.Forbidden.Body) ||
						len(d.written()) != 0 || len(spy.Seen()) != 0 {
						t.Errorf("%s: PATCH %s = %d %q, %d writes, %d relayed; want the forbidden form and none",
							a.RoleID, path, got.Status, got.Body, len(d.written()), len(spy.Seen()))
					}
				}
			}
		})
}

func TestPinnedReads(t *testing.T) {
	t.Run("a read answers what the pins make of the captured body, and its log entry is marked", func(t *testing.T) {
		d := &pinDouble{overPath: systemOne, overBody: `{"pinned":true}`}
		r := pinRig(t, d, false)
		got := r.do("GET", systemOne, "", basicFor(admin))
		if got.Status != 200 || string(got.Body) != `{"pinned":true}` || !lastLogged(t, r).Pinned {
			t.Errorf("GET %s = %d %q, marked %t; want the pinned body, marked", systemOne, got.Status, got.Body,
				lastLogged(t, r).Pinned)
		}
	})
	t.Run("a captured failure is answered as captured, whatever the pins hold for it", func(t *testing.T) {
		d := &pinDouble{overPath: systemOne + "/Broken", overBody: `{"pinned":true}`}
		r := pinRig(t, d, false)
		got := r.do("GET", systemOne+"/Broken", "", basicFor(admin))
		if got.Status != 500 || string(got.Body) != `{"error":"broken"}` || lastLogged(t, r).Pinned {
			t.Errorf("GET the failure = %d %q, marked %t; want the captured failure, unmarked", got.Status, got.Body,
				lastLogged(t, r).Pinned)
		}
	})
	t.Run("a read the pins leave alone is served as captured and not marked", func(t *testing.T) {
		d := &pinDouble{overPath: systemOne + "/Elsewhere", overBody: `{"pinned":true}`}
		r := pinRig(t, d, false)
		got := r.do("GET", systemOne, "", basicFor(admin))
		if got.Status != 200 || string(got.Body) != string(pinTree()[systemOne].Body) || lastLogged(t, r).Pinned {
			t.Errorf("GET %s = %d %q, marked %t; want the captured body, unmarked", systemOne, got.Status, got.Body,
				lastLogged(t, r).Pinned)
		}
	})
}

// Writes take effect in the order the log lists them: one waits for the write before it to finish, so neither
// arrives nor acts in the middle of another.
func TestWriteOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &pinDouble{parked: make(chan struct{}), release: make(chan struct{})}
		r := pinRig(t, d, true)
		var wg sync.WaitGroup
		first := make(chan struct{})
		wg.Go(func() {
			defer close(first)
			r.do("PATCH", systemOne, `{"IndicatorLED":"park"}`, basicFor(admin))
		})
		select {
		case <-d.parked:
		case <-first:
			t.Fatal("the first PATCH was answered without being written")
		}
		// Each queued write waits its turn before the next is sent, so the order they queue in is known.
		for _, v := range []string{"second", "third", "fourth"} {
			wg.Go(func() {
				r.sim.Do(context.Background(), &controller.Request{Method: "PATCH", Path: systemOne, RawQuery: "w=" + v,
					Header: []wire.Header{basicFor(admin)}, Body: []byte(`{"IndicatorLED":"` + v + `"}`)})
			})
			synctest.Wait()
		}
		wg.Go(func() { r.do("POST", sessionsPath, loginBody(admin)) })
		synctest.Wait()
		if n, w := len(r.sim.Log()), len(d.written()); n != 0 || w != 1 {
			t.Errorf("while a write was under way %d requests were answered and %d writes made, want 0 and 1", n, w)
		}
		// Time passes while they wait: a write arrives when its turn comes, not when it was sent.
		r.clk.Advance(time.Second)
		close(d.release)
		wg.Wait()
		log := r.sim.Log()
		var logged, written []string
		for _, e := range log {
			logged = append(logged, e.Method+" "+e.RawQuery)
			if e.Method != "POST" && e.RawQuery != "" && !e.At.Equal(epoch.Add(time.Second)) {
				t.Errorf("%s %s arrived at %v, want when its turn came, %v", e.Method, e.RawQuery, e.At,
					epoch.Add(time.Second))
			}
		}
		for _, w := range d.written()[1:] {
			written = append(written, "PATCH w="+strings.Trim(w["/IndicatorLED"], `"`))
		}
		want := []string{"PATCH w=second", "PATCH w=third", "PATCH w=fourth"}
		if len(log) != 5 || logged[0] != "PATCH " || !slices.Equal(logged[1:4], want) || !slices.Equal(written, want) {
			t.Errorf("logged %v with writes %v; want the parked PATCH, then %v in that order both ways, then the POST",
				logged, written, want)
		}
	})
}
