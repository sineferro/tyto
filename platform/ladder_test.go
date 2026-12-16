// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform"
)

func ladder(l string) string { return "{load: " + l + "}" }

// ladderCases are the ladders a set may state on the controller it exposes, and whether each loads.
var ladderCases = []struct {
	name, caps string
	loads      bool
}{
	{"a slow step alone", ladder("{slow: {when: {requests: 5, within: 1s}, delay: 2s}}"), true},
	{"every step, each with an end but the last", ladder("{slow: {when: {requests: 5, within: 1s}, delay: 1h, for: 1m}, " +
		"refusing: {when: {requests: 9, within: 1s}, for: 24h}, silent: {when: {connections: 9}, for: 1ns}, " +
		"last: {when: {connections: 20}, recovers: 0.5}}"), true},
	{"a refusing 503 stated", ladder("{refusing: {when: {connections: 5}, status: 503}}"), true},
	{"a refusing 429 with its Retry-After", ladder("{refusing: {when: {connections: 5}, status: 429, retryAfter: 24h}}"),
		true},
	{"a last step that never recovers", ladder("{last: {when: {connections: 5}, recovers: 0}}"),
		true},
	{"a last step that always recovers", ladder("{last: {when: {requests: 5, within: 1s}, recovers: 1}}"), true},
	{"a scope and every clearing act", ladder("{slow: {when: {connections: 5}, delay: 1s}, scope: controller, " +
		"clears: [ac-cycle, manager-reset, controller-reset], servedOnly: true}"), true},
	{"a scope of the surface and one clearing act", ladder("{slow: {when: {connections: 5}, delay: 1s}, scope: surface, " +
		"clears: [ac-cycle]}"), true},

	{"no step", ladder("{}"), false},
	{"a capability left empty", "{load: null}", false},
	{"only the fields after the steps", ladder("{scope: surface, clears: [ac-cycle]}"), false},
	{"a step of nothing", ladder("{silent: {}}"), false},
	{"a step with no when", ladder("{silent: {for: 1m}}"), false},
	{"a step of an empty when", ladder("{silent: {when: {}}}"), false},
	{"a step whose when is no surface's", ladder("{silent: {when: {requests: 5}}}"), false},
	{"a slow step with no delay", ladder("{slow: {when: {connections: 5}}}"), false},
	{"a delay of zero", ladder("{slow: {when: {connections: 5}, delay: 0s}}"), false},
	{"a delay below zero", ladder("{slow: {when: {connections: 5}, delay: -1s}}"), false},
	{"a delay past an hour", ladder("{slow: {when: {connections: 5}, delay: 61m}}"), false},
	{"a delay on another step", ladder("{silent: {when: {connections: 5}, delay: 1s}}"), false},
	{"a status on another step", ladder("{slow: {when: {connections: 5}, delay: 1s, status: 503}}"), false},
	{"a Retry-After on another step", ladder("{silent: {when: {connections: 5}, retryAfter: 1s}}"), false},
	{"a refusal of neither 503 nor 429", ladder("{refusing: {when: {connections: 5}, status: 500}}"), false},
	{"a 429 with no Retry-After", ladder("{refusing: {when: {connections: 5}, status: 429}}"), false},
	{"a Retry-After with a 503", ladder("{refusing: {when: {connections: 5}, status: 503, retryAfter: 1s}}"), false},
	{"a Retry-After of no whole second", ladder("{refusing: {when: {connections: 5}, status: 429, retryAfter: 1500ms}}"),
		false},
	{"a Retry-After past a day", ladder("{refusing: {when: {connections: 5}, status: 429, retryAfter: 25h}}"), false},
	{"an end of zero", ladder("{silent: {when: {connections: 5}, for: 0s}}"), false},
	{"an end past a day", ladder("{silent: {when: {connections: 5}, for: 25h}}"), false},
	{"a last step with an end", ladder("{last: {when: {connections: 5}, recovers: 0, for: 1m}}"), false},
	{"a last step with no chance", ladder("{last: {when: {connections: 5}}}"), false},
	{"a chance on another step", ladder("{silent: {when: {connections: 5}, recovers: 0.5}}"), false},
	{"a chance past one", ladder("{last: {when: {connections: 5}, recovers: 1.5}}"), false},
	{"a chance below zero", ladder("{last: {when: {connections: 5}, recovers: -0.1}}"), false},
	{"a chance that is no number", ladder("{last: {when: {connections: 5}, recovers: .nan}}"), false},
	{"an endless chance", ladder("{last: {when: {connections: 5}, recovers: .inf}}"), false},
	{"an end below zero", ladder("{silent: {when: {connections: 5}, for: -1s}}"), false},
	{"a Retry-After below zero", ladder("{refusing: {when: {connections: 5}, status: 429, retryAfter: -1s}}"), false},
	{"a Retry-After with no status", ladder("{refusing: {when: {connections: 5}, retryAfter: 1s}}"), false},
	{"a scope that is none", ladder("{slow: {when: {connections: 5}, delay: 1s}, scope: node}"), false},
	{"a clearing act that is none", ladder("{slow: {when: {connections: 5}, delay: 1s}, clears: [reseat]}"), false},
	{"a clearing act twice", ladder("{slow: {when: {connections: 5}, delay: 1s}, clears: [ac-cycle, ac-cycle]}"), false},
	{"a step no ladder has", ladder("{hung: {when: {connections: 5}}}"), false},
	{"requests past a silent step that reads none", ladder("{silent: {when: {connections: 5}}, " +
		"last: {when: {requests: 5, within: 1s}, recovers: 0}}"), false},
}

func TestLadderParameters(t *testing.T) {
	for _, c := range ladderCases {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(c.caps)}), b1)
			if c.loads != (err == nil) {
				t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
			}
			if err != nil && !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("refused as %v, want malformed", err)
			}
			if err == nil && !slices.Contains(p.Sets["bmc"].Capabilities.On(), "load") {
				t.Errorf("loaded and the capability is not on: %v", p.Sets["bmc"].Capabilities.On())
			}
		})
	}
	t.Run("the steps are read as written, in the ladder's order", func(t *testing.T) {
		p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(ladder("{last: {when: {connections: 9}, " +
			"recovers: 0.25}, refusing: {when: {requests: 4, within: 1s}, status: 429, retryAfter: 30s, for: 2m}}"))}), b1)
		if err != nil {
			t.Fatal(err)
		}
		steps, names := p.Sets["bmc"].Capabilities.Ladder.Steps()
		if !slices.Equal(names, []string{"refusing", "last"}) || len(steps) != 2 {
			t.Fatalf("steps %v, want refusing then last", names)
		}
		r, l := steps[0], steps[1]
		if *r.When.Requests != 4 || *r.When.Within != time.Second || r.Status != 429 || r.RetryAfter != 30*time.Second ||
			*r.For != 2*time.Minute || *l.When.Connections != 9 || *l.Recovers != 0.25 || l.For != nil {
			t.Errorf("steps %+v %+v, want them as written", *r, *l)
		}
	})
	t.Run("a ladder clears by every act unless it names some", func(t *testing.T) {
		every := &platform.Ladder{}
		named := &platform.Ladder{Clears: []string{platform.ClearAC}}
		for _, act := range platform.LoadClears {
			if !every.Clearing(act) || named.Clearing(act) != (act == platform.ClearAC) {
				t.Errorf("%s clears %v by default and %v where only ac-cycle is named", act, every.Clearing(act),
					named.Clearing(act))
			}
		}
	})
	t.Run("a refusal is in fixed words that quote nothing", func(t *testing.T) {
		_, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(ladder("{slow: {when: {connections: 5}, " +
			"delay: 1s}, scope: zq9canary}"))}), b1)
		if err == nil || strings.Contains(err.Error(), "zq9canary") {
			t.Errorf("Load = %v, want a refusal that does not quote the scope", err)
		}
	})
	t.Run("a relayed controller counts only requests", func(t *testing.T) {
		for l, loads := range map[string]bool{
			"{refusing: {when: {requests: 5, within: 1s}}}":                                                     true,
			"{refusing: {when: {connections: 5}}}":                                                              false,
			"{silent: {when: {requests: 5, within: 1s}}, last: {when: {requests: 9, within: 1s}, recovers: 0}}": true,
		} {
			caps := "capabilities: " + ladder(l) + "\ncapturedIn:"
			_, err := platform.Load(tree(map[string]string{rlySet: with(rlySet, "capturedIn:", caps)}), b1)
			if loads != (err == nil) || err != nil && !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("Load of a relayed ladder %s = %v, want it to load: %v", l, err, loads)
			}
		}
	})
}
