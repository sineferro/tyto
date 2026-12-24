// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestShortContentLength pins that the bytes a BMC sends past the length it stated are never the answer to the next
// request: every resource is read, whenever they come.
func TestShortContentLength(t *testing.T) {
	for name, c := range map[string]struct{ after, interval time.Duration }{
		"arriving before the next request":  {3 * time.Millisecond, 20 * time.Millisecond},
		"arriving with the next request":    {20 * time.Millisecond, 20 * time.Millisecond},
		"arriving while the next one waits": {30 * time.Millisecond, 20 * time.Millisecond},
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			const body = `{"@odata.id":"/redfish/v1/A"}`
			short := answer("GET", "/redfish/v1/A", 0, http.StatusOK, []wire.Header{{Name: "Content-Type",
				Value: "application/json"}, {Name: "Content-Length", Value: strconv.Itoa(len(body))}}, body+"  }}}}")
			short.Respond.Trickle = &stubbmc.Trickle{Bytes: len(body), Every: c.after}
			b := serveTree(t, at("/redfish/v1/", rootLinking("/redfish/v1/A", "/redfish/v1/B")), short,
				delayed(at("/redfish/v1/B", `{"C":`+odata("/redfish/v1/C")+`}`), 50*time.Millisecond), at("/redfish/v1/C", "{}"))
			r, _ := newRun(t, b)
			r.Limits.Interval = c.interval
			clean(t, complete(t, r))
			d := readOut(t, r.Out)
			for _, path := range []string{"/redfish/v1/A", "/redfish/v1/B", "/redfish/v1/C"} {
				if l := lineFor(t, d, "GET", path); l.Status != 200 || l.Error != "" {
					t.Errorf("%s: status %d, error %q; want its own answer", path, l.Status, l.Error)
				}
			}
		}))
	}
}
