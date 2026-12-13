// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
)

// catalogue is the probe catalogue's version.
const catalogue = 1

// absentPath is a path no BMC serves.
const absentPath = "/redfish/v1/TytoProbeAbsent"

// bogusAuth is what the invalid-token probe sends in place of the session's token.
const bogusAuth = "tyto-probe-invalid-token"

// probeRoot is what the service root gave the probes: the Systems and Chassis collections it names,
// keyed with case, a key given twice counting as given last, and its first ETag.
type probeRoot struct{ systems, chassis, etag string }

func rootNames(body []byte, etag string) probeRoot {
	systems, chassis := rootCollections(body)
	return probeRoot{systems: systems, chassis: chassis, etag: etag}
}

// How a probe carries credentials.
const (
	withCredentials = iota
	withoutCredentials
	withInvalidToken
	withIfNoneMatch
)

type probeEntry struct {
	id    capdir.ProbeID
	query string
	auth  int
	aim   func(*crawler, probeRoot) string
}

func fixed(path string) func(*crawler, probeRoot) string {
	return func(*crawler, probeRoot) string { return path }
}

// held is path when the crawl would request it now, so a pick tainted since it was read is none, else
// empty.
func held(c *crawler, path string) string {
	if !c.fetchable(path) {
		return ""
	}
	return path
}

// probeCatalogue is the catalogue in the order sent, the three $expand forms, the heaviest, last.
var probeCatalogue = []probeEntry{
	{capdir.ProbeSelectID, "?$select=Id", withCredentials, func(c *crawler, _ probeRoot) string { return held(c, c.picks.many) }},
	{capdir.ProbeTopSkip, "?$top=1&$skip=1", withCredentials,
		func(c *crawler, _ probeRoot) string { return held(c, c.picks.many) }},
	{capdir.ProbeOnly, "?only", withCredentials, func(c *crawler, _ probeRoot) string { return held(c, c.picks.one) }},
	{capdir.ProbeUnknownPath, "", withCredentials, func(c *crawler, _ probeRoot) string { return held(c, absentPath) }},
	{capdir.ProbeUnknownChassis, "", withCredentials, func(c *crawler, r probeRoot) string {
		if held(c, r.chassis) == "" {
			return ""
		}
		return held(c, strings.TrimSuffix(r.chassis, "/")+"/TytoProbeAbsent")
	}},
	{capdir.ProbeNoCredentials, "", withoutCredentials, func(c *crawler, r probeRoot) string { return held(c, r.systems) }},
	{capdir.ProbeInvalidToken, "", withInvalidToken, func(c *crawler, r probeRoot) string { return held(c, r.systems) }},
	// The root is never held to the taint: every health check reads it.
	{capdir.ProbeRootNoCredentials, "", withoutCredentials, fixed(serviceRoot)},
	{capdir.ProbeRootIfNoneMatch, "", withIfNoneMatch, func(_ *crawler, r probeRoot) string {
		if !usableETag(r.etag) {
			return ""
		}
		return serviceRoot
	}},
	{capdir.ProbeSensorsExpand1, "?$expand=.($levels=1)", withCredentials, func(c *crawler, _ probeRoot) string {
		return held(c, c.picks.sensors)
	}},
	{capdir.ProbePortsExpand2, "?$expand=.($levels=2)", withCredentials, func(c *crawler, _ probeRoot) string {
		return held(c, cmp.Or(c.picks.relayPorts, c.picks.ports))
	}},
	{capdir.ProbeProcessorExpand3, "?$expand=.($levels=3)", withCredentials, func(c *crawler, _ probeRoot) string {
		return held(c, cmp.Or(c.picks.relayGPU, c.picks.gpu))
	}},
}

// probe sends the catalogue, once each, in order, after what earlier runs probed. It returns the stop that
// ended the phase, after which every probe left is unsent, applicable or not; given st, the stop met
// before it, it sends nothing and lists what earlier runs probed.
func (s *state) probe(ctx context.Context, root probeRoot, p *prior, st *stop) *stop {
	stale := false // a back-off was waited out, so the session may have idled out since
	earlier := slices.Clone(s.j.Probes)
	reached := -1 // the last of the catalogue earlier runs reached: those before it not listed were not applicable
	for i, e := range probeCatalogue {
		if lastProbe(earlier, e.id) >= 0 {
			reached = i
		}
	}
	for n, e := range probeCatalogue {
		line := capdir.Probe{ID: e.id, Outcome: capdir.OutcomeUnsent}
		path := e.aim(s.cr, root)
		i := lastProbe(earlier, e.id)
		switch {
		case i >= 0 && p.probes[earlier[i].Seq] != nil:
			seq := earlier[i].Seq
			line.Target, line.Outcome, line.Seq = strings.TrimSuffix(p.probes[seq].URL, e.query), capdir.OutcomeSent, &seq
		case i >= 0:
			line.Target, line.Outcome = path, capdir.OutcomeInterrupted
		case st != nil && n > reached:
		case e.auth == withInvalidToken && s.r.Auth.Basic || path == "":
			line.Outcome = capdir.OutcomeNotApplicable
		case st != nil:
		default:
			// A request never written is sent once more, since the BMC has not seen it.
			for attempt := 0; attempt < 2 && st == nil; attempt++ {
				if stale && s.session != "" && (e.auth == withCredentials || e.auth == withIfNoneMatch) {
					stale = false
					if _, st = s.get(ctx, call{phase: capdir.PhaseSession, target: s.session, alive: true}); st != nil {
						break
					}
				}
				seq, waited, written, stopped := s.once(ctx, s.probeCall(e, path+e.query, root))
				stale, st = stale || waited, stopped
				if seq > 0 {
					line.Target, line.Outcome, line.Seq = path, capdir.OutcomeSent, &seq
				}
				if written || !waited {
					break
				}
			}
		}
		s.probes = append(s.probes, line)
	}
	return st
}

func (s *state) probeCall(e probeEntry, target string, root probeRoot) call {
	c := call{phase: capdir.PhaseProbe, method: "GET", target: target, probe: true, creds: e.auth == withCredentials,
		timeout: s.r.Limits.ProbeTimeout, probeID: e.id}
	switch e.auth {
	case withInvalidToken:
		c.extra = []wire.Header{{Name: "X-Auth-Token", Value: bogusAuth}}
	case withIfNoneMatch:
		c.creds, c.extra = true, []wire.Header{{Name: "If-None-Match", Value: root.etag}}
	}
	return c
}

// once sends c as it is, with no retry and no re-login, and backs off and checks the target after a
// failure. It returns the request's line, 0 for none, whether it backed off, and whether any of the
// request was written.
func (s *state) once(ctx context.Context, c call) (seq int, waited, written bool, st *stop) {
	rep, st := s.do(ctx, c)
	switch {
	case st != nil:
		return rep.seq, false, rep.sent, st
	case failure(rep):
		return rep.seq, true, rep.sent, s.recover(ctx, rep)
	case s.settle(rep):
		return rep.seq, true, rep.sent, s.recover(ctx, rep)
	}
	return rep.seq, false, rep.sent, nil
}
