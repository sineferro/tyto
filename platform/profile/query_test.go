// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
)

func TestQueriesSourced(t *testing.T) {
	manual := func(r profile.Refusal) profile.Value[profile.Refusal] {
		return profile.Value[profile.Refusal]{V: r, From: profile.Manual}
	}
	refusal := profile.Refusal{Status: 400, Form: profile.Redfish, Message: "QueryParameterValueFormatError"}
	rule := profile.Value[profile.Rule]{V: profile.Rule{Support: profile.Served}, From: profile.Emulated}
	q := profile.Queries{
		Expand: map[string]profile.Value[profile.Expansion]{
			"":          {V: profile.Expansion{Levels: 2}, From: profile.Provisional},
			"Processor": {V: profile.Expansion{Levels: 3}, From: profile.Capture},
		},
		PerPage: map[string]profile.Value[int]{"LogEntryCollection": {V: 1000, From: profile.Emulated},
			"PortCollection": {V: 5, From: profile.Capture}},
		Select: rule, TopSkip: rule, Only: rule,
		Unknown: manual(refusal), Malformed: manual(refusal), Range: manual(refusal), Combination: manual(refusal),
	}
	t.Run("each rule no capture supplied is listed once, under the prefix", func(t *testing.T) {
		p := profile.Profile{Relays: map[string]profile.Relay{"r": {Queries: q}}}
		rows := p.Sourced(profile.Scope{Relays: []string{"r"}})
		names := map[string]bool{}
		for _, r := range rows {
			if !strings.HasPrefix(r.Name, "relayed ") || r.Value == "" || r.From == profile.Capture || r.From == "" ||
				names[r.Name] {
				t.Errorf("row %+v", r)
			}
			names[r.Name] = true
		}
		if len(rows) != 9 {
			t.Errorf("%d rows, want one each for the default expand, the log paging, three rules and four refusals: %+v",
				len(rows), rows)
		}
	})
	t.Run("rules a capture supplied, and rules not set, are not listed", func(t *testing.T) {
		captured := profile.Queries{Expand: map[string]profile.Value[profile.Expansion]{
			"Processor": {V: profile.Expansion{Levels: 3}, From: profile.Capture}}}
		if rows := (profile.Profile{Queries: captured}.Sourced(profile.Scope{})); len(rows) != 0 {
			t.Errorf("a captured rule is listed: %+v", rows)
		}
	})
}
