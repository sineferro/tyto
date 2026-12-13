// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func init() {
	probeResumes = append(probeResumes, trip{"killed after three probes and resumed, each is sent at most once",
		inBubble(func(t *testing.T) {
			b := smallTree(t)
			r := killable(t, b)
			r.Probes = true
			before, after := smallRun()
			last := len(before) + 3
			killRun(t, r, "journal", last)
			clean(t, resumeIn(t, b, r.Out.Path, nil))
			own := []stubbmc.Req{get("/redfish/v1/"), post(coll), remove(session1)}
			tail := slices.Concat(after[:len(after)-1], []stubbmc.Req{remove(coll + "/2")})
			onlyRequests(t, b, slices.Concat(before, smallSent[:3], own, smallSent[3:], tail)...)
			next := last + len(own) + 1
			wantProbeLines(t, readOut(t, r.Out), slices.Concat([]capdir.Probe{sentAs("only", hosts, last-2),
				sentAs("unknown-path", absent, last-1), sentAs("unknown-chassis", enclosures+"/TytoProbeAbsent", last),
				sentAs("no-credentials", hosts, next), sentAs("invalid-token", hosts, next+1),
				sentAs("root-no-credentials", "/redfish/v1/", next+2), sentAs("root-if-none-match", "/redfish/v1/", next+3)},
				notApplicable("select-id", "top-skip", "sensors-expand-1", "ports-expand-2", "processor-expand-3"))...)
		})})
	probeHeaderTrips = append(probeHeaderTrips, trip{"If-None-Match on a crawl request trips the guard: stop policy",
		func(t *testing.T) {
			hooks.OnCaptureHeaders(func(method, target string, h []wire.Header) []wire.Header {
				if target == odataPath {
					return append(h, wire.Header{Name: "If-None-Match", Value: firstETag})
				}
				return h
			})
			t.Cleanup(func() { hooks.OnCaptureHeaders(nil) })
			b := smallTree(t)
			r, _ := newRun(t, b)
			r.Probes = true
			ended(t, complete(t, r), r.Out.Path, 4, "policy")
			if n := count(b.Log(), "GET", odataPath); n != 0 {
				t.Errorf("the stub saw %s %d times, want none", odataPath, n)
			}
			lastIs(t, b, "DELETE", session1)
			if l := lineFor(t, readOut(t, r.Out), "GET", odataPath); l.Error != "refused by policy" ||
				!hasPair(l.ReqHeaders, "If-None-Match", firstETag) {
				t.Errorf("the refused request's line %+v; want If-None-Match recorded, error refused by policy", l)
			}
		}})
}
