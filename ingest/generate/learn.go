// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"maps"
	"net/http"
	"time"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/format/capdir"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
)

// pairs are the headers as a profile writes them, each a name and a value.
func pairs(hs []wire.Header) [][]string {
	out := make([][]string, len(hs))
	for i, h := range hs {
		out[i] = []string{h.Name, h.Value}
	}
	return out
}

// Learn is p with what the capture itself shows of the controller that answered own: the not-found forms its probes
// drew, its unauthorised answer, and its SessionTimeout, each from the capture; and the path the unauthorised answer
// names, "" where it names none. A probe with no answer shows nothing.
func Learn(p profile.Profile, own controller.Recorded, probes []importer.Probe) (profile.Profile, string) {
	answered := map[capdir.ProbeID]importer.Probe{}
	for _, pr := range probes {
		if pr.Answer != nil {
			answered[pr.ID] = pr
		}
	}
	p.Errors.Members = maps.Clone(p.Errors.Members)
	for id, set := range map[capdir.ProbeID]func(profile.Value[profile.Form]){
		capdir.ProbeUnknownPath: func(v profile.Value[profile.Form]) { p.Errors.NotFound = v },
		capdir.ProbeUnknownChassis: func(v profile.Value[profile.Form]) {
			if p.Errors.Members == nil {
				p.Errors.Members = map[string]profile.Value[profile.Form]{}
			}
			p.Errors.Members["ChassisCollection"] = v
		}} {
		if pr, ok := answered[id]; ok && pr.Answer.Status == http.StatusNotFound {
			if form, ok := importer.FormOf(pr.Answer.Form); ok {
				set(profile.Value[profile.Form]{V: form, From: profile.Capture})
			}
		}
	}
	if d, ok := controller.CapturedTimeout(own); ok {
		p.Sessions.Timeout = profile.Value[time.Duration]{V: d, From: profile.Capture}
	}
	pr, ok := answered[capdir.ProbeNoCredentials]
	if !ok || pr.Answer.Status != http.StatusUnauthorized || !controller.Names(pr.Answer.Body, pr.Target) {
		return p, ""
	}
	r := pr.Answer
	p.Sessions.Unauthorized = profile.Value[profile.Answer]{V: profile.Answer{Status: r.Status,
		Headers: pairs(importer.General(importer.Headers(r.Headers))), Body: string(r.Body)}, From: profile.Capture}
	return p, pr.Target
}
