// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"fmt"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
)

// A trigger on open connections waits for more than the family's listener holds open, or it could never fire.
func TestResolveSurfaceTriggers(t *testing.T) {
	t.Parallel()
	const (
		set    = "platforms/levels/controllers/bmc/L1.yaml"
		family = "families/levels.yaml"
	)
	life := func(trigger string) machines.Change {
		return machines.Replace(set, "capabilities:\n", "capabilities:\n  surface-life: {redfish: {restart: 1s, triggers: ["+
			trigger+"]}}\n")
	}
	conns := func(n int) string { return fmt.Sprintf("{when: {connections: %d}, state: stuck}", n) }
	limit := func(n int) machines.Change {
		return machines.Replace(family, "defaults:\n",
			fmt.Sprintf("defaults:\n  listener: {conns: {value: %d, from: manual}}\n", n))
	}
	t.Run("T-MODEL-416", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			changes []machines.Change
			ok      bool
		}{
			{"below the listener's cap", []machines.Change{limit(10), life(conns(9))}, true},
			{"at the listener's cap", []machines.Change{limit(10), life(conns(10))}, false},
			{"above the listener's cap", []machines.Change{limit(10), life(conns(11))}, false},
			{"below the default cap, none being given", []machines.Change{life(conns(255))}, true},
			{"at the default cap", []machines.Change{life(conns(256))}, false},
			{"below a cap raised past its ceiling", []machines.Change{limit(70000), life(conns(65535))}, true},
			{"at a cap raised past its ceiling", []machines.Change{limit(70000), life(conns(65536))}, false},
			{"a later trigger past the cap", []machines.Change{limit(10), life(conns(3) + ", " + conns(10))}, false},
			{"a request count past the cap, which a connection cap does not bound", []machines.Change{limit(10),
				life("{when: {requests: 5000, within: 1s}, state: stuck}")}, true},
			{"a cap with no surface life", []machines.Change{limit(10)}, true},
			{"a surface with no trigger", []machines.Change{limit(10), life("")}, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				_, err := resolved(t, "levels", "b1", c.changes...)
				if c.ok {
					if err != nil {
						t.Fatalf("Resolve = %v, want it admitted", err)
					}
					return
				}
				wantKind(t, c.name, err, admission.KindLimits, "platforms/levels")
			})
		}
	})
}

// A trigger on open sessions of IPMI waits for more than the family lets open, or it could never fire.
func TestResolveSessionTriggers(t *testing.T) {
	t.Parallel()
	life := func(sessions int) machines.Change {
		return machines.Replace("platforms/surface/controllers/bmc/L1.yaml", "stuck, for: 1m}\n", "stuck, for: 1m}\n    ipmi: "+
			fmt.Sprintf("{restart: 1s, triggers: [{when: {requests: 99, within: 1s}, state: stuck}, "+
				"{when: {sessions: %d}, state: stuck}]}\n", sessions))
	}
	limit := machines.Replace("families/plain.yaml", "defaults:\n",
		"defaults:\n  ipmi: {sessions: {cap: {value: 3, from: manual}}}\n")
	for _, c := range []struct {
		name    string
		changes []machines.Change
		ok      bool
	}{
		{"below the family's cap", []machines.Change{limit, life(2)}, true},
		{"at the family's cap", []machines.Change{limit, life(3)}, false},
		{"below the default cap, none being given", []machines.Change{life(14)}, true},
		{"at the default cap", []machines.Change{life(15)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := resolved(t, "surface", "b1", c.changes...)
			if c.ok {
				if err != nil {
					t.Fatalf("Resolve = %v, want it admitted", err)
				}
				return
			}
			wantKind(t, c.name, err, admission.KindLimits, "platforms/surface")
		})
	}
}

// A load step on open connections waits for fewer than the family's listener holds open, or it could never be reached.
func TestResolveLoadThresholds(t *testing.T) {
	t.Parallel()
	ladder := func(l string) machines.Change {
		return machines.Replace("platforms/levels/controllers/bmc/L1.yaml", "capabilities:\n",
			"capabilities:\n  load: "+l+"\n")
	}
	limit := machines.Replace("families/levels.yaml", "defaults:\n",
		"defaults:\n  listener: {conns: {value: 10, from: manual}}\n")
	for _, c := range []struct {
		name, ladder string
		ok           bool
	}{
		{"a step below the listener's cap", "{silent: {when: {connections: 9}}}", true},
		{"a step at the listener's cap", "{silent: {when: {connections: 10}}}", false},
		{"a last step past the listener's cap", "{slow: {when: {connections: 3}, delay: 1s}, " +
			"last: {when: {connections: 11}, recovers: 0}}", false},
		{"a request count past the cap, which a connection cap does not bound",
			"{slow: {when: {requests: 5000, within: 1s}, delay: 1s}}", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := resolved(t, "levels", "b1", limit, ladder(c.ladder))
			if c.ok {
				if err != nil {
					t.Fatalf("Resolve = %v, want it admitted", err)
				}
				return
			}
			wantKind(t, c.name, err, admission.KindLimits, "platforms/levels")
		})
	}
}
