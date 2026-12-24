// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// TestCodedBodiesKeepTheConnection pins that a run whose every answer is coded reads them all over one connection.
func TestCodedBodiesKeepTheConnection(t *testing.T) {
	const a, b2 = "/redfish/v1/A", "/redfish/v1/B"
	for how, coding := range map[string]string{"gzip": "gzip", "zlib": "deflate", "flate": "deflate"} {
		t.Run(how, func(t *testing.T) {
			in := func(path, body string) stubbmc.Rule {
				payload := string(coded(t, how, []byte(body)))
				return answer("GET", path, 0, http.StatusOK, []wire.Header{{Name: "Content-Type", Value: "application/json"},
					{Name: "Content-Encoding", Value: coding}, {Name: "Content-Length", Value: strconv.Itoa(len(payload))}},
					payload)
			}
			b := serveTree(t, in("/redfish/v1/", rootLinking(a, b2)), in(a, "{}"), in(b2, "{}"))
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			wasRead(t, b, a, b2)
			if n := handshakes(b); n != 1 {
				t.Errorf("the run made %d connections, want one", n)
			}
		})
	}
}
