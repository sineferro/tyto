// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/view/fault"
)

const clearAt = faultsAt + "/clear"

const chassisAt = "/redfish/v1/Chassis"

func TestFaultsLive(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-220", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		c, br := raw(t, n)
		client := onWire{C: c, Br: br}
		basic := []string{"Authorization", basicOf(nodeAdmin)}
		if got := client.Get(t, systemsAt, basic...); got != 200 {
			t.Fatalf("before any fault: %d, want 200", got)
		}
		f := armed(t, n, `{"kind":"status","method":"GET","path":"`+systemsAt+`","status":503}`)
		if f.Kind != "status" || f.Status != 503 || f.Probability != 1 || f.Body != "error" || f.Applied != 0 ||
			f.Added == nil || !f.Added.Equal(epoch) {
			t.Errorf("listed as added %+v, want the status fault with its defaults, added at the node's now", f)
		}
		if got := client.Get(t, systemsAt, basic...); got != 503 {
			t.Errorf("on the running client's connection once added: %d, want 503", got)
		}
		if l := faultList(t, n); len(l) != 1 || l[0].ID != f.ID || l[0].Applied != 1 {
			t.Errorf("listed %+v, want the one fault applied once", l)
		}
		reset := armed(t, n, `{"kind":"reset","path":"`+chassisAt+`/*"}`)
		if other, otherBr := raw(t, n); (onWire{C: other, Br: otherBr}).Get(t, chassisAt+"/1", basic...) != 0 {
			t.Error("a reset path was answered")
		}
		if code, _ := adminSend(t, n, "POST", clearAt, `{"id":`+strconv.Itoa(f.ID)+`}`); code != 204 {
			t.Fatalf("clearing = %d, want 204", code)
		}
		if got := client.Get(t, systemsAt, basic...); got != 200 {
			t.Errorf("on the same connection once cleared: %d, want 200 at once", got)
		}
		if l := faultList(t, n); len(l) != 1 || l[0].ID != reset.ID {
			t.Errorf("listed %+v once one was cleared, want the reset alone", l)
		}
		var marked []string
		for _, e := range requestLog(t, n) {
			marked = append(marked, e.Method+" "+e.Path+" "+strconv.Itoa(e.Status)+" "+e.Fault)
		}
		want := []string{"GET " + systemsAt + " 200 ", "GET " + systemsAt + " 503 status",
			"GET " + chassisAt + "/1 0 reset", "GET " + systemsAt + " 200 "}
		if !slices.Equal(marked, want) {
			t.Errorf("the request log reads %q, want %q", marked, want)
		}
		if code, _ := adminSend(t, n, "POST", clearAt, `{"all":true}`); code != 204 || len(faultList(t, n)) != 0 {
			t.Errorf("clearing all = %d, want 204 and none listed", code)
		}
	})
	t.Run("a fault the operator API cannot read or does not hold is refused, and nothing changes", func(t *testing.T) {
		n := replayNode(t, sessionCapture(300), clock.NewDriven(epoch), nil)
		kept := armed(t, n, `{"kind":"reset","path":"/x"}`)
		for _, body := range []string{`{"kind":"melt"}`, `{"kind":"reset","path":"/x","surprise":1}`} {
			if code, _ := adminSend(t, n, "POST", addAt, body); code != 400 {
				t.Errorf("adding %s = %d, want 400", body, code)
			}
		}
		adminWant(t, n, 400, "POST", clearAt, `{"id":`+strconv.Itoa(kept.ID+1)+`}`, "no-entry")
		adminWant(t, n, 400, "POST", clearAt, `{}`, "bad-body")
		if l := faultList(t, n); len(l) != 1 || l[0].ID != kept.ID {
			t.Errorf("listed %+v, want only the fault first added", l)
		}
		for len(faultList(t, n)) < fault.MaxFaults {
			armed(t, n, `{"kind":"reset","path":"/x"}`)
		}
		adminWant(t, n, 400, "POST", addAt, `{"kind":"reset","path":"/x"}`, "faults-full")
		if code, _ := adminGet(t, n, faultsAt, "wrong-token"); code != 401 {
			t.Errorf("listing with a wrong token = %d, want 401", code)
		}
	})
}
