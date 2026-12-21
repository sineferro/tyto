// SPDX-License-Identifier: BSD-3-Clause

package importer

import (
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// Shown is how a capture shows a controller the BMC relays.
type Shown int

const (
	Absent   Shown = iota // no trace of it, as a capture of a machine without one shows it
	Dark                  // a trace of it and no answer: a failure at a path that names it, or a link there nothing answered
	Answered              // an answer of its own, a body strict JSON refuses included
)

// Relay is how the capture shows the relayed controller id, read by its family's rules. A path names the controller where
// it is the member the family's key reads its level from, or a segment of it holds the mark the names of its systems carry.
// An answer the BMC gave at such a path is the BMC's own, no trace of the controller.
func (s *Store) Relay(rules profile.CaptureRules, id string) Shown {
	if slices.ContainsFunc(s.resources, func(r Resource) bool { return r.Controller == answerer.ID(id) }) {
		return Answered
	}
	member := ""
	if rule, ok := rules.Key.Relays[id]; ok {
		member = rules.Roles[rule.Role]
	}
	mark := rules.Fingerprint.Controllers[id].NameContains
	marked := func(seg string) bool { return strings.Contains(seg, mark) }
	names := func(path string) bool {
		path = bare(path)
		return member != "" && path == member || mark != "" && slices.ContainsFunc(strings.Split(path, "/"), marked)
	}
	if slices.ContainsFunc(s.failures, func(f Resource) bool { return f.Controller == answerer.ID(id) || names(f.Path) }) {
		return Dark
	}
	for _, r := range s.resources {
		if r.Defect != "" {
			continue
		}
		links, _ := redfish.Links(r.Body)
		for _, l := range links {
			if _, answered := s.Resource(bare(l.Raw)); names(l.Raw) && !answered {
				return Dark
			}
		}
	}
	return Absent
}

// bare is the path a link or answer names, without its query, fragment or closing slash.
func bare(path string) string {
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	return strings.TrimSuffix(path, "/")
}
