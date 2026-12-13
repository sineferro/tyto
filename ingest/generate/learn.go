// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
)

// Headers are hs as the wire writes them.
func Headers(hs []importer.Header) []wire.Header {
	out := make([]wire.Header, len(hs))
	for i, h := range hs {
		out[i] = wire.Header{Name: h.Name, Value: h.Value}
	}
	return out
}

// pairs are the headers as a profile writes them, each a name and a value.
func pairs(hs []wire.Header) [][]string {
	out := make([][]string, len(hs))
	for i, h := range hs {
		out[i] = []string{h.Name, h.Value}
	}
	return out
}

// General is a head without the headers that describe the one resource it was captured with.
func General(hs []wire.Header) []wire.Header {
	return slices.DeleteFunc(hs, func(h wire.Header) bool {
		switch strings.ToLower(h.Name) {
		case "etag", "allow", "link":
			return true
		}
		return false
	})
}

var classes = map[profile.Form]importer.BodyClass{profile.Page: importer.FormHTML, profile.Empty: importer.FormEmpty,
	profile.Redfish: importer.FormRedfish}

// FormClass is the class a captured failure has when its body takes form f.
func FormClass(f profile.Form) importer.BodyClass { return classes[f] }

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
			if form, ok := formOf(pr.Answer.Form); ok {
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
		Headers: pairs(General(Headers(r.Headers))), Body: string(r.Body)}, From: profile.Capture}
	return p, pr.Target
}

// formOf is the profile's name for a captured failure's form, if it has one.
func formOf(f importer.BodyClass) (profile.Form, bool) {
	for p, i := range classes {
		if i == f {
			return p, true
		}
	}
	return 0, false
}
