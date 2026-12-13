// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestLinksOnStop(t *testing.T) {
	const a, bb = "/redfish/v1/A", "/redfish/v1/B"
	t.Run("a stop before the crawl writes the root's links unfetched", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, "/redfish/v1/Registries", bb+"#/x", a+"/")))
		r, _ := newRun(t, b)
		r.Limits.MaxRequests = 3
		ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
		linksAre(t, readOut(t, r.Out),
			linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "unfetched", ""),
			linkFrom("/redfish/v1/", "/L1/@odata.id", "/redfish/v1/Registries", "unfetched", ""),
			linkFrom("/redfish/v1/", "/L2/@odata.id", bb+"#/x", "fragment", ""),
			linkFrom("/redfish/v1/", "/L3/@odata.id", a+"/", "alias", ""))
	})

	t.Run("a login with no answer writes the root's links unfetched", func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a)), fault("POST", coll, 0, stubbmc.FaultReset))
		r, _ := newRun(t, b)
		r.Limits.Retries = 0
		ended(t, complete(t, r), r.Out.Path, 3, "unreachable")
		linksAre(t, readOut(t, r.Out), linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "unfetched", ""))
	})

	t.Run("a root naming a session collection the guard refuses writes the root's links unfetched", func(t *testing.T) {
		const odd = "/redfish/v1/Sess%69ons"
		b := serveTree(t,
			at("/redfish/v1/", `{"@odata.id":"/redfish/v1/","Links":{"Sessions":`+odata(odd)+`},"L0":`+odata(a)+`}`))
		r, _ := newRun(t, b)
		ended(t, complete(t, r), r.Out.Path, 11, "auth")
		onlyRequests(t, b, get("/redfish/v1/"))
		linksAre(t, readOut(t, r.Out), linkFrom("/redfish/v1/", "/@odata.id", "/redfish/v1/", "fetched", ""),
			linkFrom("/redfish/v1/", "/Links/Sessions/@odata.id", odd, "unfetched", ""),
			linkFrom("/redfish/v1/", "/L0/@odata.id", a, "unfetched", ""))
	})

	t.Run("the logout comes before links.jsonl is written, so a failed write leaves its line", inBubble(func(t *testing.T) {
		b := serveTree(t, at("/redfish/v1/", rootLinking(a, bb)), delayed(jsonAnswer("GET", a, 0, "{}"), time.Second))
		r, _ := newRun(t, b)
		w := launchWatched(t, t.Context(), r, b)
		held(t, b, w.done, time.Second)
		restore := unappendable(t, r.Out.Path, "links.jsonl")
		res := w.finish(t)
		restore()
		ended(t, res, r.Out.Path, 10, "write-error")
		lastIs(t, b, "DELETE", session1)
		d := readOut(t, r.Out)
		if last := d.Requests[len(d.Requests)-1]; last.Method != "DELETE" || last.URL != session1 || last.Status != 204 {
			t.Errorf("requests.jsonl ends with %+v, want the logout's line", last)
		}
		if d.Capture.Logout != "ok" || len(d.Links) != 0 {
			t.Errorf("capture.json logout %q and %d links; want ok and none", d.Capture.Logout, len(d.Links))
		}
	}))
}
