// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/platform"
)

// triggersOf is a YAML flow list of n triggers.
func triggersOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = "{when: {connections: 5}, state: stale}"
	}
	return "[" + strings.Join(vs, ", ") + "]"
}

func surfaceLife(redfish string) string { return "{surface-life: {redfish: " + redfish + "}}" }

func ipmiLife(triggers string) string {
	return "{surface-life: {ipmi: {restart: 1s, triggers: [" + triggers + "]}}}\nipmi: {}"
}

func TestSurfaceLifeParameters(t *testing.T) {
	t.Run("T-MODEL-415", func(t *testing.T) {
		for _, c := range []struct {
			name, caps string
			loads      bool
		}{
			{"a restart alone", surfaceLife("{restart: 45s}"), true},
			{"a restart of an hour", surfaceLife("{restart: 1h}"), true},
			{"a restart of a nanosecond", surfaceLife("{restart: 1ns}"), true},
			{"a trigger on requests", surfaceLife("{restart: 1s, triggers: [{when: {requests: 200, within: 10s}, " +
				"state: stuck}]}"), true},
			{"a trigger on connections", surfaceLife("{restart: 1s, triggers: [{when: {connections: 64}, " +
				"state: crashed, for: 2m}]}"), true},
			{"each state a trigger may cause", surfaceLife("{restart: 1s, triggers: [{when: {connections: 1}, state: stuck}, " +
				"{when: {connections: 1}, state: crashed}, {when: {connections: 1}, state: restarting}, " +
				"{when: {connections: 1}, state: stale, for: 24h}]}"), true},
			{"requests and window at their bounds", surfaceLife("{restart: 1s, triggers: [{when: {requests: 65536, " +
				"within: 1h}, state: stuck}, {when: {requests: 1, within: 1ns}, state: stuck}]}"), true},
			{"connections at the bound", surfaceLife("{restart: 1s, triggers: [{when: {connections: 65536}, state: stuck}]}"),
				true},
			{"eight triggers", surfaceLife("{restart: 1s, triggers: " + triggersOf(8) + "}"), true},
			{"a stale trigger with no end", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stale}]}"),
				true},

			{"nothing", "{surface-life: {}}", false},
			{"a capability left empty", "{surface-life: null}", false},
			{"a surface of nothing", "{surface-life: {redfish: {}}}", false},
			{"a surface left empty", "{surface-life: {redfish: null}}", false},
			{"a surface no node has", "{surface-life: {web: {restart: 1s}}}", false},
			{"an ipmi surface of a set that states no ipmi", "{surface-life: {ipmi: {restart: 1s}}}", false},
			{"an ipmi surface alone", "{surface-life: {ipmi: {restart: 1s}}}\nipmi: {}", true},
			{"an ipmi surface beside redfish", "{surface-life: {redfish: {restart: 1s}, ipmi: {restart: 1s}}}\nipmi: {}", true},
			{"an ipmi surface beside a redfish that is malformed",
				"{surface-life: {redfish: {restart: 0s}, ipmi: {restart: 1s}}}\nipmi: {}", false},
			{"an ipmi surface with no restart", "{surface-life: {ipmi: {}}}\nipmi: {}", false},
			{"an ipmi surface left empty", "{surface-life: {redfish: {restart: 1s}, ipmi: null}}\nipmi: {}", false},
			{"an ipmi trigger on requests", ipmiLife("{when: {requests: 5, within: 1s}, state: stale, for: 1m}"), true},
			{"an ipmi trigger on sessions", ipmiLife("{when: {sessions: 1}, state: stuck}"), true},
			{"an ipmi trigger on connections", ipmiLife("{when: {connections: 1}, state: stuck}"), false},
			{"a redfish trigger on sessions", surfaceLife("{restart: 1s, triggers: [{when: {sessions: 1}, state: stuck}]}"),
				false},
			{"sessions of zero", ipmiLife("{when: {sessions: 0}, state: stuck}"), false},
			{"sessions past the bound", ipmiLife("{when: {sessions: 65537}, state: stuck}"), false},
			{"sessions left empty", ipmiLife("{when: {sessions: null}, state: stuck}"), false},
			{"sessions with a window", ipmiLife("{when: {sessions: 1, within: 1s}, state: stuck}"), false},
			{"sessions with requests", ipmiLife("{when: {sessions: 1, requests: 1, within: 1s}, state: stuck}"), false},
			{"sessions with connections", ipmiLife("{when: {sessions: 1, connections: 1}, state: stuck}"), false},
			{"an ipmi trigger to up", ipmiLife("{when: {sessions: 1}, state: up}"), false},
			{"nine ipmi triggers", ipmiLife(strings.Repeat("{when: {sessions: 1}, state: stuck}, ", 9)), false},
			{"triggers and no restart", surfaceLife("{triggers: [{when: {connections: 5}, state: stale}]}"), false},
			{"a restart of zero", surfaceLife("{restart: 0s}"), false},
			{"a restart below zero", surfaceLife("{restart: -1s}"), false},
			{"a restart past an hour", surfaceLife("{restart: 61m}"), false},
			{"a restart that is a bare number", surfaceLife("{restart: 45}"), false},
			{"a restart that is no duration", surfaceLife("{restart: soon}"), false},
			{"an unknown parameter", surfaceLife("{restart: 1s, grace: 1s}"), false},
			{"nine triggers", surfaceLife("{restart: 1s, triggers: " + triggersOf(9) + "}"), false},
			{"a trigger of nothing", surfaceLife("{restart: 1s, triggers: [{}]}"), false},
			{"a trigger with no state", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}}]}"), false},
			{"a trigger of an empty when", surfaceLife("{restart: 1s, triggers: [{when: {}, state: stuck}]}"), false},
			{"a trigger with no when", surfaceLife("{restart: 1s, triggers: [{state: stuck}]}"), false},
			{"a trigger to up", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: up}]}"), false},
			{"a trigger to an unknown state", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: dead}]}"),
				false},
			{"a restarting trigger with an end", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, " +
				"state: restarting, for: 1s}]}"), false},
			{"an end of null", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stuck, for: null}]}"),
				false},
			{"an end left blank", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stuck, for: }]}"),
				false},
			{"an end of zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stuck, for: 0s}]}"),
				false},
			{"an end below zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stuck, for: -1s}]}"),
				false},
			{"an end past a day", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5}, state: stuck, " +
				"for: 25h}]}"), false},
			{"requests with no window", surfaceLife("{restart: 1s, triggers: [{when: {requests: 5}, state: stuck}]}"), false},
			{"a window with no requests", surfaceLife("{restart: 1s, triggers: [{when: {within: 1s}, state: stuck}]}"), false},
			{"a window with connections", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5, within: 1s}, " +
				"state: stuck}]}"), false},
			{"connections with requests written as zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5, " +
				"requests: 0}, state: stuck}]}"), false},
			{"connections with a window written as zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: 5, " +
				"within: 0s}, state: stuck}]}"), false},
			{"requests with connections written as zero", surfaceLife("{restart: 1s, triggers: [{when: {requests: 10, " +
				"within: 1s, connections: 0}, state: stuck}]}"), false},
			{"requests and connections", surfaceLife("{restart: 1s, triggers: [{when: {requests: 5, within: 1s, " +
				"connections: 5}, state: stuck}]}"), false},
			{"requests of zero", surfaceLife("{restart: 1s, triggers: [{when: {requests: 0, within: 1s}, state: stuck}]}"),
				false},
			{"requests below zero", surfaceLife("{restart: 1s, triggers: [{when: {requests: -1, within: 1s}, state: stuck}]}"),
				false},
			{"requests past the bound", surfaceLife("{restart: 1s, triggers: [{when: {requests: 65537, within: 1s}, " +
				"state: stuck}]}"), false},
			{"a window of zero", surfaceLife("{restart: 1s, triggers: [{when: {requests: 5, within: 0s}, state: stuck}]}"),
				false},
			{"a window past an hour", surfaceLife("{restart: 1s, triggers: [{when: {requests: 5, within: 61m}, state: stuck}]}"),
				false},
			{"connections of zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: 0}, state: stuck}]}"), false},
			{"connections below zero", surfaceLife("{restart: 1s, triggers: [{when: {connections: -1}, state: stuck}]}"), false},
			{"connections past the bound", surfaceLife("{restart: 1s, triggers: [{when: {connections: 65537}, state: stuck}]}"),
				false},
			{"a when with an unknown form", surfaceLife("{restart: 1s, triggers: [{when: {load: 5}, state: stuck}]}"), false},
		} {
			t.Run(c.name, func(t *testing.T) {
				p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(c.caps)}), b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil && !errors.Is(err, platform.ErrMalformed) {
					t.Errorf("refused as %v, want malformed", err)
				}
				if err == nil && !slices.Contains(p.Sets["bmc"].Capabilities.On(), "surface-life") {
					t.Errorf("loaded and the capability is not on: %v", p.Sets["bmc"].Capabilities.On())
				}
			})
		}
	})
	t.Run("the parameters are read as written", func(t *testing.T) {
		p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(surfaceLife("{restart: 45s, triggers: [" +
			"{when: {requests: 200, within: 10s}, state: stuck, for: 2m}, {when: {connections: 64}, state: stale}]}"))}), b1)
		if err != nil {
			t.Fatal(err)
		}
		got := p.Sets["bmc"].Capabilities.SurfaceLife.Redfish
		twoMinutes, window, r200, c64 := 2*time.Minute, 10*time.Second, 200, 64
		want := &platform.Surface{Restart: 45 * time.Second, Triggers: []platform.SurfaceTrigger{
			{When: &platform.SurfaceWhen{Requests: &r200, Within: &window}, State: "stuck", For: &twoMinutes},
			{When: &platform.SurfaceWhen{Connections: &c64}, State: "stale"}}}
		if got.Restart != want.Restart || len(got.Triggers) != 2 ||
			!reflect.DeepEqual(got.Triggers[0].When, want.Triggers[0].When) ||
			!reflect.DeepEqual(got.Triggers[1].When, want.Triggers[1].When) || got.Triggers[0].State != "stuck" ||
			got.Triggers[1].State != "stale" || got.Triggers[0].For == nil || *got.Triggers[0].For != twoMinutes ||
			got.Triggers[1].For != nil {
			t.Errorf("surface %+v, want %+v", got, want)
		}
	})
	t.Run("a refusal is in fixed words that quote nothing", func(t *testing.T) {
		_, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(surfaceLife("{restart: 1s, triggers: " +
			"[{when: {connections: 5}, state: zq9canary}]}"))}), b1)
		if err == nil || strings.Contains(err.Error(), "zq9canary") {
			t.Errorf("Load = %v, want a refusal that does not quote the state", err)
		}
	})
	t.Run("a surface of a set seen only through a join is refused", func(t *testing.T) {
		caps := "capabilities: " + surfaceLife("{restart: 1s}") + "\ncapturedIn:"
		_, err := platform.Load(tree(map[string]string{rlySet: with(rlySet, "capturedIn:", caps)}), b1)
		if !errors.Is(err, platform.ErrMalformed) {
			t.Errorf("Load = %v, want malformed", err)
		}
		other := "capabilities: {reset: {}}\ncapturedIn:"
		if _, err := platform.Load(tree(map[string]string{rlySet: with(rlySet, "capturedIn:", other)}), b1); err != nil {
			t.Errorf("Load of the same relay set with another capability = %v", err)
		}
	})
}

// The sessions a trigger waits for are counted as digits, so a form that YAML reads as another number is refused.
func TestSurfaceLifeSessionForms(t *testing.T) {
	t.Parallel()
	const at = "/capabilities/surface-life/ipmi/triggers/0/when/sessions: "
	for _, c := range []struct {
		name, sessions, said string
	}{
		{"decimal", "8", ""},
		{"hexadecimal", "0x08", ""},
		{"the most in hexadecimal", "0x3f", ""},
		{"octal", "010", at + misread},
		{"the other octal", "0o10", at + misread},
		{"binary", "0b11", at + misread},
		{"an underscore", "1_0", at + misread},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			caps := ipmiLife("{when: {sessions: " + c.sessions + "}, state: stuck}")
			_, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(caps)}), b1)
			if c.said == "" {
				if err != nil {
					t.Errorf("Load = %v, want it to load", err)
				}
				return
			}
			if want := "platform: " + bmcSet + " is not valid platform data: " + c.said; !errors.Is(err, platform.ErrMalformed) ||
				!errors.Is(err, yamlread.ErrNumber) || err.Error() != want {
				t.Errorf("Load = %v, want %q", err, want)
			}
		})
	}
}
