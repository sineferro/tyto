// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	patience   = 7 * time.Second
	slotStatus = 507 // the expand refusal, which tyto's own bounds answer with
	slotted    = "/redfish/v1/Slotted"
)

var slottedBody = `{"@odata.id":"` + slotted + `","Name":"n","Status":{"Health":"OK"},"Members":[{"@odata.id":"/m/1"},` +
	`{"@odata.id":"/m/2"},{"@odata.id":"/m/3"}]}`

// slotRig is a controller serving slotted under tokens slots, each waited for at most patience on wall, deriving
// answers of at most most bytes, with bounded counting the answers its bounds refused.
type slotRig struct {
	sim     *controller.Sim
	m       *machinetest.Machine
	wall    *clock.Driven
	bounded *atomic.Int64
}

func slotRigged(t *testing.T, tokens, most int) slotRig {
	t.Helper()
	wall := clock.NewDriven(epoch)
	var bounded atomic.Int64
	served := profile.Value[profile.Rule]{V: profile.Rule{Support: profile.Served}}
	bodies := map[string]string{slotted: slottedBody, "/m/1": `{"Id":"1"}`, "/m/2": `{"Id":"2"}`, "/m/3": `{"Id":"3"}`}
	r := reader{bodies: bodies}
	rd := controller.Reads{From: r, Bounds: redfish.ExpandLimits{Bodies: 64, Bytes: most},
		Bounded: func() { bounded.Add(1) }, Expanding: controller.NewTokens(tokens, wall, patience),
		Queries: profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{"": {V: profile.Expansion{Levels: 1,
			Refusal: profile.Refusal{Status: slotStatus}}}}, Select: served, Only: served, TopSkip: served}}
	sc := staged(t, bodies, nil, nil, controller.WithQueries(rd))
	return slotRig{sim: sc.sim, m: sc.m, wall: wall, bounded: &bounded}
}

func (r slotRig) get(query string) controller.Answer {
	return r.sim.Do(context.Background(), &controller.Request{Method: "GET", Path: slotted, RawQuery: query})
}

func TestQuerySlots(t *testing.T) {
	t.Run("a select, a window and an expand each hold a token until written, and a query waits for one", func(t *testing.T) {
		for _, first := range []string{"$select=Name", "$top=1", "$expand=."} {
			r := slotRigged(t, 1, 1<<20)
			held := r.get(first)
			if held.Status != 200 || held.Done == nil {
				t.Fatalf("GET ?%s = %d, done %v; want 200 holding its token", first, held.Status, held.Done != nil)
			}
			got := make(chan controller.Answer)
			go func() { got <- r.get("$select=Status") }()
			if err := r.wall.BlockUntil(1, failsafe); err != nil {
				t.Fatalf("after ?%s: %v", first, err)
			}
			held.Done()
			if a := <-got; a.Status != 200 || !strings.Contains(string(a.Body), `"Status"`) {
				t.Errorf("after ?%s, the waiting select = %d %s", first, a.Status, a.Body)
			}
		}
	})
	t.Run("a query that waits out its patience is refused as tyto's own bound", func(t *testing.T) {
		r := slotRigged(t, 1, 1<<20)
		held := r.get("$select=Name")
		got := make(chan controller.Answer)
		go func() { got <- r.get("$top=1") }()
		testkit.Must(t, r.wall.BlockUntil(1, failsafe))
		r.wall.Advance(patience)
		if a := <-got; a.Status != slotStatus || r.bounded.Load() != 1 {
			t.Errorf("past its patience = %d, %d bounded; want %d, 1", a.Status, r.bounded.Load(), slotStatus)
		}
		held.Done()
		if a := r.get("$top=1"); a.Status != 200 {
			t.Errorf("once the token is back, a query = %d", a.Status)
		}
	})
	t.Run("at most four waiters per token; one more is refused at once", func(t *testing.T) {
		r := slotRigged(t, 1, 1<<20)
		held := r.get("$select=Name")
		var wg sync.WaitGroup
		statuses := make([]int, 4)
		for i := range statuses {
			wg.Go(func() {
				a := r.get("$select=Name")
				statuses[i] = a.Status
				if a.Done != nil {
					a.Done()
				}
			})
		}
		testkit.Must(t, r.wall.BlockUntil(4, failsafe))
		if a := r.get("$select=Name"); a.Status != slotStatus {
			t.Errorf("a fifth waiter = %d, want %d at once", a.Status, slotStatus)
		}
		held.Done()
		wg.Wait()
		for i, s := range statuses {
			if s != 200 {
				t.Errorf("waiter %d = %d, want 200", i, s)
			}
		}
	})
	t.Run("a plain read takes no token", func(t *testing.T) {
		r := slotRigged(t, 1, 1<<20)
		r.get("$select=Name")
		if a := r.get(""); a.Status != 200 || a.Done != nil {
			t.Errorf("a plain read beside a held token = %d, done %v", a.Status, a.Done != nil)
		}
	})
}

func TestDerivedBound(t *testing.T) {
	r := slotRigged(t, 4, 1<<20)
	sel := r.get("$select=Name,Status")
	n := len(sel.Body)
	if sel.Status != 200 || n == 0 {
		t.Fatalf("select = %d %s", sel.Status, sel.Body)
	}
	at := slotRigged(t, 4, n)
	if a := at.get("$select=Name,Status"); a.Status != 200 || at.bounded.Load() != 0 {
		t.Errorf("a select of %d bytes at a bound of %d = %d", n, n, a.Status)
	}
	past := slotRigged(t, 4, n-1)
	if a := past.get("$select=Name,Status"); a.Status != slotStatus || past.bounded.Load() != 1 {
		t.Errorf("a select of %d bytes past a bound of %d = %d, %d bounded", n, n-1, a.Status, past.bounded.Load())
	}
	page := r.get("$skip=1")
	if a := slotRigged(t, 4, len(page.Body)-1).get("$skip=1"); a.Status != slotStatus {
		t.Errorf("a window past the bound = %d", a.Status)
	}
}
