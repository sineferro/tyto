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
var words = regexp.MustCompile(`^([a-z0-9 ,:]|(/[a-zA-Z0-9-]+)+)+$`)

// FuzzCapabilities holds the capability guard to its word: whatever a set's behaviours file names, the tree loads with
// every list and value in bounds, or is refused as malformed or naming what the tree lacks, in words that quote none of
// the file.
func FuzzCapabilities(f *testing.F) {
	for _, seed := range []string{"{}", "{reset: {acts: {On: on}}}", "{boot-override: {modes: [A]}}",
		"{boot-override: {targetAfterOnce: keep}}", "{boot-override: {targetAfterOnce: other}}", "{boot-order: {}}",
		"{mirrored-boot-order: {resource: '{system}/X', pointer: /O, modePointer: /M, modes: [A], deviceAfter: ':'}}",
		"{staged-settings: {livePatch: refuse, copy: full, applyOn: immediate}}", "{staged-settings: {copy: half}}",
		"{staged-settings: {applyFailure: {messages: [A.1.Failed], settings: emptied}}}",
		"{certificate-replace: {certificate: '{manager}/C/1'}}", "{certificate-replace: {certificate: ''}}",
		"{staged-settings: {applyFailure: {messages: [A.1, A.1], settings: kept}}}",
		"{stored-settings: {pointers: [{pointer: /X, kind: boolean}]}}", "{stored-settings: {resources: [/redfish/v1/../x]}}",
		"{post-code: {resource: '{manager}/P', pointer: /C, off: '0', init: [a]}}", "{virtual-media: {protocols: []}}",
		"{network-links: {}}", "{network-links: {collection: '{manager}/Interfaces'}}",
		"{network-links: {collection: Interfaces}}",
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
		"{surface-life: {ipmi: {restart: 1s, triggers: [{when: {sessions: 5}, state: stale, for: 1s}]}}}",
		"{surface-life: {redfish: {restart: 61m}}}", "{surface-life: {redfish: {restart: 1s, triggers: [{state: up}]}}}",
		"{reset-keeps-sessions: {}}", "{reset-keeps-sessions: {for: 1s}}", "{firmware-update: {}}",
		"{firmware-update: {maxImage: 9999999999}}",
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
		"{firmware-update: {refusals: {a: {}}}}", "{firmware-update: {busy: nope}}",
		"{attestation: {parts: [{part: gpu1, integrity: /redfish/v1/C/G1}]}}", "{attestation: {parts: []}}",
		"{attestation: {parts: [{part: gpu1, integrity: /x, shows: [{symptom: mismatch, at: '/x#/S', value: C}]}]}}",
		"{attestation: {parts: [{part: gpu1, integrity: /x, shows: [{symptom: odd, at: '/x#', value: ''}]}]}}",
		"{event-log: {logs: {s: {service: '{system}/L', capacity: 2, full: wrap, firmwareClears: true, entries: {e: {on: " +
			"[{key: host.power, to: 'on'}, {event: controller-reset}], entryType: SEL, severity: OK, message: m, " +
			"event: {generator: g, sensorType: t, sensorNumber: 1, eventType: 1, direction: assert, data: '00'}}}}}}}",
		"{event-log: {logs: {s: {service: '{system}/L', capacity: 2, full: wrap, entries: {e: {entryType: SEL, severity: OK, " +
			"message: m, event: {generator: g, sensorType: t, sensorNumber: 010, eventType: 0x1f, direction: assert, " +
			"data: '00'}}}}}}}",
		"{surface-life: {ipmi: {restart: 1s, triggers: [{when: {sessions: 0o10}, state: stale}]}}}",
		"{surface-life: {ipmi: {restart: 1s, triggers: [{when: {sessions: 0x3f}, state: stale}]}}}",
		"{event-log: {logs: {s: {service: /x, capacity: 0, full: stop, entries: {}}}}}",
		"{event-service: {subscriptions: 2, streams: 1, timeout: 5s}}", "{event-service: {timeout: 6m}}",
		"{machine-acts: {acts: [{path: '{system}/Actions/Oem/V.Reset', pointer: /ResetType, value: C, act: ac-cycle}]}}",
		"{machine-acts: {acts: [{path: '{system}', pointer: /Oem/V/M, value: C, act: off}, " +
			"{path: '{system}', pointer: /Oem/V/M, value: C, act: on}]}}",
		"{machine-acts: {acts: [{path: x, pointer: '/A@Redfish.X', value: '', act: reseat}]}}", "{machine-acts: {acts: []}}",
		"{machine-acts: {acts: [{path: '{system}', pointer: /P, value: C, act: off, method: POST}, " +
			"{path: '{system}', pointer: /P, value: C, act: on, method: PATCH}, {path: x, pointer: /P, value: C, act: on, " +
			"method: GET}]}}"} {
		f.Add(seed)
	}
	for _, c := range ladderCases {
		f.Add(c.caps)
	}
	f.Fuzz(func(t *testing.T, caps string) {
		fsys := tree(map[string]string{bmcSet: bmcWith(caps)})
		p, err := platform.Load(fsys, b1)
		if err != nil {
			said, named := strings.CutPrefix(err.Error(), "platform: "+bmcSet+" ")
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrTooLarge) &&
				!errors.Is(err, platform.ErrReference) || !named ||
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
		if l := c.Ladder; l != nil {
			steps, names := l.Steps()
			if len(steps) == 0 || l.Scope != "" && !slices.Contains(platform.LoadScopes, l.Scope) || len(l.Clears) > 3 ||
				slices.ContainsFunc(l.Clears, func(w string) bool { return !slices.Contains(platform.LoadClears, w) }) {
				t.Fatalf("loaded the ladder %+v", l)
			}
			if l.Silent != nil && l.Last != nil && l.Last.When.Connections == nil {
				t.Fatalf("loaded a last step past silent that counts requests %+v", l.Last.When)
			}
			for i, st := range steps {
				last := names[i] == "last"
				if st.When == nil || st.Delay < 0 || st.Delay > time.Hour || (names[i] == "slow") != (st.Delay > 0) ||
					st.For != nil && (last || *st.For <= 0 || *st.For > 24*time.Hour) ||
					st.Status != 0 && (names[i] != "refusing" || st.Status != 503 && st.Status != 429) ||
					(st.Status == 429) != (st.RetryAfter > 0) || st.RetryAfter%time.Second != 0 || st.RetryAfter > 24*time.Hour ||
					last != (st.Recovers != nil) || last && !(*st.Recovers >= 0 && *st.Recovers <= 1) {
					t.Fatalf("loaded the %s step %+v", names[i], st)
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
