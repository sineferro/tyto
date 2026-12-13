// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/roost"
)

func TestScenarioDesyncNeed(t *testing.T) {
	arm := "  - operator: {act: desync-arm, body: {controller: bmc, effect: boot-order}}\n"
	clear := "  - operator: {act: desync-clear, body: {all: true}}\n"
	const want = bad + "an act that needs a capability the scenario does not need"
	t.Run("a scenario that arms desync needs the capability", func(t *testing.T) {
		for _, c := range []struct{ name, body string }{
			{"an arm with no needs", scHead + "steps:\n" + arm},
			{"an arm that needs something else", scHead + "needs: [reset, boot-order]\nsteps:\n" + arm},
			{"a clear with no needs", scHead + "steps:\n" + clear},
			{"an arm after other steps", scHead +
				"needs: [reset]\nsteps:\n  - operator: {act: machine-button, body: {computer: h}}\n" +
				"  - operator: {act: clock-advance, body: {by: 1s}}\n" + arm},
		} {
			t.Run(c.name, func(t *testing.T) {
				if _, err := roost.ReadScenario([]byte(c.body)); err == nil || err.Error() != want {
					t.Errorf("ReadScenario = %v, want %q", err, want)
				}
			})
		}
		for _, c := range []struct{ name, body string }{
			{"an arm that needs desync", scHead + "needs: [desync]\nsteps:\n" + arm},
			{"a clear that needs it", scHead + "needs: [desync]\nsteps:\n" + clear},
			{"an arm among other needs", scHead + "needs: [reset, desync]\nsteps:\n" + arm},
			{"a scenario that arms nothing", scHead + "steps:\n  - operator: {act: machine-button, body: {computer: h}}\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				if _, err := roost.ReadScenario([]byte(c.body)); err != nil {
					t.Errorf("ReadScenario = %v, want it read", err)
				}
			})
		}
	})
	t.Run("a refusal names no body of the scenario", func(t *testing.T) {
		_, err := roost.ReadScenario([]byte(scHead +
			"steps:\n  - operator: {act: desync-arm, body: {controller: HUNTER2, effect: x}}\n"))
		if err == nil || strings.Contains(err.Error(), "HUNTER2") {
			t.Errorf("ReadScenario = %v, want a refusal that quotes nothing", err)
		}
	})
}

func TestScenarioUpdateNeed(t *testing.T) {
	const want = bad + "an act that needs a capability the scenario does not need"
	expect := "  - operator: {act: update-expect, body: {sha256: \"" + strings.Repeat("ab", 32) + "\", refuse: x}}\n"
	clear := "  - operator: {act: update-expect-clear, body: {all: true}}\n"
	refuse := "  - operator: {act: update-refuse, body: {form: bad-image}}\n"
	unrefuse := "  - operator: {act: update-refuse-clear, body: {all: true}}\n"
	t.Run("an update act needs the capability", func(t *testing.T) {
		for name, body := range map[string]string{"an expectation with no needs": scHead + "steps:\n" + expect,
			"a clear that needs desync only":          scHead + "needs: [desync]\nsteps:\n" + clear,
			"a refusal with no needs":                 scHead + "steps:\n" + refuse,
			"a refusal clear that needs desync only":  scHead + "needs: [desync]\nsteps:\n" + unrefuse,
			"a refusal in the schedule with no needs": scSchedule("", scEntry("1m", "update-refuse", "{form: x}"))} {
			t.Run(name, func(t *testing.T) {
				if _, err := roost.ReadScenario([]byte(body)); err == nil || err.Error() != want {
					t.Errorf("ReadScenario = %v, want %q", err, want)
				}
			})
		}
		for name, body := range map[string]string{"an expectation that needs firmware-update": scHead +
			"needs: [firmware-update]\nsteps:\n" + expect, "a clear that needs it": scHead +
			"needs: [reset, firmware-update]\nsteps:\n" + clear,
			"a refusal that needs it":       scHead + "needs: [firmware-update]\nsteps:\n" + refuse,
			"a refusal clear that needs it": scHead + "needs: [firmware-update]\nsteps:\n" + unrefuse} {
			t.Run(name, func(t *testing.T) {
				if _, err := roost.ReadScenario([]byte(body)); err != nil {
					t.Errorf("ReadScenario = %v, want it read", err)
				}
			})
		}
	})
}

func TestScenarioSurfaceNeed(t *testing.T) {
	const want = bad + "an act that needs a capability the scenario does not need"
	set := "  - operator: {act: surface-set, body: {controller: bmc, surface: redfish, state: stuck, for: 1m}}\n"
	if _, err := roost.ReadScenario([]byte(scHead + "steps:\n" + set)); err == nil || err.Error() != want {
		t.Errorf("ReadScenario of a surface act with no need = %v, want %q", err, want)
	}
	if _, err := roost.ReadScenario([]byte(scHead + "needs: [surface-life]\nsteps:\n" + set)); err != nil {
		t.Errorf("ReadScenario of a surface act that needs surface-life = %v, want it taken", err)
	}
}
