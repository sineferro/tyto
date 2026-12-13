// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform"
)

// words are a refusal's fixed words, which quote nothing of a file.
var words = regexp.MustCompile(`^[a-z ,:]+$`)

// FuzzCapabilities holds the capability guard to its word: whatever a set's behaviours file names, the tree loads with
// every list and value in bounds, or is refused as malformed, in words that quote none of the file.
func FuzzCapabilities(f *testing.F) {
	for _, seed := range []string{"{}", "{reset: {acts: {On: on}}}", "{boot-override: {modes: [A]}}", "{boot-order: {}}",
		"{mirrored-boot-order: {resource: '{system}/X', pointer: /O, modePointer: /M, modes: [A], deviceAfter: ':'}}",
		"{staged-settings: {livePatch: refuse, copy: full, applyOn: immediate}}", "{staged-settings: {copy: half}}",
		"{stored-settings: {pointers: [{pointer: /X, kind: boolean}]}}", "{stored-settings: {resources: [/redfish/v1/../x]}}",
		"{post-code: {resource: '{manager}/P', pointer: /C, off: '0', init: [a]}}", "{virtual-media: {protocols: []}}",
		"{jobs: {}}", "{reset: {speed: 9}}", "{desync: {effects: [{effect: power-on, outcome: dropped}]}}",
		"{desync: {effects: [{effect: boot-order, outcome: deferred, until: dc-cycle, reports: asked}]}}",
		"{desync: {effects: [{effect: power-on, outcome: dropped, reports: asked}]}}",
		"{desync: {effects: [{effect: settings, outcome: dropped, pattern: {every: 2, offset: 1}}]}}",
		"{desync: {effects: [{effect: settings, outcome: dropped, pattern: {every: 2, probability: 0.5}}]}}",
		"{desync: {effects: [{effect: settings, outcome: deferred}]}}", "{desync: {effects: []}}",
		"{surface-life: {redfish: {restart: 45s}}}", "{surface-life: {redfish: {}}}", "{surface-life: {}}",
		"{surface-life: {redfish: {restart: 1s, triggers: [{when: {requests: 200, within: 10s}, state: stuck, for: 2m}]}}}",
		"{surface-life: {redfish: {restart: 1s, triggers: [{when: {connections: 64}, state: restarting, for: 1s}]}}}",
		"{surface-life: {redfish: {restart: 1s, triggers: [{when: {connections: 5, requests: 5, within: 1s}, state: stale}]}}}",
		"{surface-life: {redfish: {restart: 1s, triggers: [{when: {connections: 5, requests: 0}, state: stuck}]}}}",
		"{surface-life: {redfish: {restart: 61m}}}", "{surface-life: {redfish: {restart: 1s, triggers: [{state: up}]}}}",
		"{firmware-update: {}}", "{firmware-update: {maxImage: 9999999999}}",
		"{firmware-update: {phases: {verify: {for: 10s, messages: [A.1]}, apply: {for: 1m}}}}",
		"{firmware-update: {phases: {verify: {for: 2h}}}}", "{firmware-update: {phases: {apply: {for: -1s}}}}",
		"{firmware-update: {phases: {transfer: {messages: ['a b']}}}}", "{firmware-update: {phases: {}}}",
		"{firmware-update: {phases: {verify: {for: 1s}}, busy: b, refusals: {b: {now: {status: 409, form: redfish, " +
			"messageId: ResourceInUse}}}, lock: [manager-reset, writes]}}",
		"{firmware-update: {phases: {verify: {for: 1s}}, lock: [writes, writes]}}", "{firmware-update: {lock: []}}",
		"{firmware-update: {lock: ~}}",
		"{firmware-update: {refusals: {a: {now: {status: 400, form: redfish}}}, mismatch: a, busy: a, tooLarge: a}}",
		"{firmware-update: {refusals: {a: {task: {phase: verify, messages: [M]}}}}}",
		"{firmware-update: {task: {collection: /redfish/v1/T, type: '#Task.v1_4_3.Task'}}}",
		"{firmware-update: {refusals: {a: {}}}}", "{firmware-update: {busy: nope}}"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, caps string) {
		fsys := tree(map[string]string{bmcSet: bmcWith(caps)})
		p, err := platform.Load(fsys, b1)
		if err != nil {
			said, named := strings.CutPrefix(err.Error(), "platform: "+bmcSet+" ")
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrTooLarge) || !named ||
				!words.MatchString(said) {
				t.Fatalf("refused as %v, want the file named and fixed words", err)
			}
			return
		}
		c := p.Sets["bmc"].Capabilities
		lists := [][]string{}
		if c.BootOverride != nil {
			lists = append(lists, c.BootOverride.Modes, c.BootOverride.Enablements)
		}
		if c.MirroredBootOrder != nil {
			lists = append(lists, c.MirroredBootOrder.Modes)
		}
		if c.VirtualMedia != nil {
			lists = append(lists, c.VirtualMedia.Protocols)
		}
		if c.PostCode != nil {
			lists = append(lists, c.PostCode.Init)
		}
		if d := c.Desync; d != nil {
			seen := map[string]bool{}
			for _, e := range d.Effects {
				p := e.Pattern
				if seen[e.Effect] || len(d.Effects) > 32 || e.Reports == platform.ReportsAsked && strings.HasPrefix(e.Effect,
					"power-") ||
					p != nil && (p.Every < 0 || p.Every > 0 && p.Offset >= p.Every || p.Every == 0 && (p.Probability <= 0 ||
						p.Probability > 1)) {
					t.Fatalf("loaded the desync rule %+v of %d", e, len(d.Effects))
				}
				seen[e.Effect] = true
			}
		}
		if r := c.SurfaceLife; r != nil {
			if r.Redfish == nil || r.Redfish.Restart <= 0 || r.Redfish.Restart > time.Hour || len(r.Redfish.Triggers) > 8 {
				t.Fatalf("loaded the surface life %+v", r)
			}
			for _, tr := range r.Redfish.Triggers {
				w := tr.When
				if w == nil || tr.State == "up" || !slices.Contains(platform.SurfaceStates, tr.State) ||
					tr.For != nil && (*tr.For <= 0 || *tr.For > 24*time.Hour || tr.State == "restarting") ||
					(w.Connections != nil) == (w.Requests != nil) || (w.Requests != nil) != (w.Within != nil) ||
					w.Connections != nil && (*w.Connections < 1 || *w.Connections > 65536) ||
					w.Requests != nil && (*w.Requests < 1 || *w.Requests > 65536 || *w.Within <= 0 || *w.Within > time.Hour) {
					t.Fatalf("loaded the surface trigger %+v", tr)
				}
			}
		}
		for _, l := range lists {
			for _, v := range l {
				if len(l) > 64 || v == "" || len(v) > 512 {
					t.Fatalf("loaded a list of %d, a value of %d bytes", len(l), len(v))
				}
			}
		}
	})
}
