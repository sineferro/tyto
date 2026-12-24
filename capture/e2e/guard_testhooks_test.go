// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"testing"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// rewrite makes the run send PATCH in place of method on target, from its nth time on.
func rewrite(t *testing.T, method, target string, nth int) {
	t.Helper()
	seen := 0
	capture.OnSend(func(m, tg string) (string, string) {
		if m == method && tg == target {
			if seen++; seen >= nth {
				return "PATCH", tg
			}
		}
		return m, tg
	})
	t.Cleanup(func() { capture.OnSend(nil) })
}

func refused(t *testing.T, b *bmc, r *capture.Run) result {
	t.Helper()
	res := complete(t, r)
	if res.sum.Exit != 4 {
		t.Fatalf("run = %v; want exit 4", res)
	}
	if err := stubbmc.NoneMatched(b.Log(), stubbmc.Match{Method: "PATCH"}); err != nil {
		t.Fatal(err)
	}
	return res
}

func init() {
	guardTrips = append(guardTrips,
		trip{"a guard trip at the re-login's retry stops the run: stop policy, the new session logged out", func(t *testing.T) {
			noBody := []wire.Header{{Name: "Content-Length", Value: "0"}}
			b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 1, 401, noBody, "")))
			r, _ := newRun(t, b)
			rewrite(t, "GET", "/redfish/v1/Systems", 2)
			ended(t, refused(t, b, r), r.Out.Path, 4, "policy")
			lastIs(t, b, "DELETE", coll+"/2")
		}},
		trip{"a guard trip in the logout of a partial run: 4 over 10", func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			r.Limits.MaxRequests = 6
			rewrite(t, "DELETE", session1, 1)
			refused(t, b, r)
			recordedStop(t, r.Out.Path, 4, "max-requests")
		}},
		trip{"a guard trip in the logout after an auth stop: 4 over 11", func(t *testing.T) {
			noBody := []wire.Header{{Name: "Content-Length", Value: "0"}}
			b := serve(t, addRules(answer("GET", "/redfish/v1/Systems", 0, 401, noBody, ""),
				answer("GET", coll, 2, 401, noBody, "")))
			r, _ := newRun(t, b)
			rewrite(t, "DELETE", coll+"/2", 1)
			refused(t, b, r)
			recordedStop(t, r.Out.Path, 4, "auth")
		}},
		trip{"a guard trip mid-run stops it: stop policy, then the logout", func(t *testing.T) {
			b := serve(t, nil)
			r, _ := newRun(t, b)
			rewrite(t, "GET", "/redfish/v1/odata", 1)
			res := refused(t, b, r)
			ended(t, res, r.Out.Path, 4, "policy")
			lastIs(t, b, "DELETE", session1)
			l := lineFor(t, readOut(t, r.Out), "PATCH", "/redfish/v1/odata")
			if l.Status != 0 || l.Error != "refused by policy" || l.Body != nil {
				t.Fatalf("the refused request's line %+v; want status 0, no body, error refused by policy", l)
			}
		}},
	)
}
