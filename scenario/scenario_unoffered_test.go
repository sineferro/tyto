// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"testing"

	"github.com/sineferro/tyto/scenario"
)

// A node whose host is a virtual machine does not offer every act of the operator: a scenario that takes one is judged not
// applicable before it starts, naming the act.
func TestScenarioUnoffered(t *testing.T) {
	unoffered := []string{"machine-console-write", "clock-scale"}
	read := ses(get("/redfish/v1/Plain", ""))
	act := func(name string) string { return "  - operator: {act: " + name + ", body: {}}\n" }
	schedule := func(names ...string) string {
		head := "schedule:\n"
		for _, name := range names {
			head += "  - {after: 1m, act: " + name + ", body: {computer: c}}\n"
		}
		return head
	}
	refused := func(t *testing.T, head, steps string, step int, why string) {
		t.Helper()
		rep, ok := scenario.Unoffered(scn(t, head, steps), unoffered)
		want := scenario.Failure{Step: step, Request: -1, Check: -1, Why: why}
		if !ok || rep.Status != scenario.NotApplicable || rep.Failure != want {
			t.Errorf("Unoffered = %s, %v; want n/a with %v", rep, ok, want)
		}
	}
	taken := func(t *testing.T, head, steps string) {
		t.Helper()
		if rep, ok := scenario.Unoffered(scn(t, head, steps), unoffered); ok {
			t.Errorf("Unoffered = %s, want the scenario taken", rep)
		}
	}
	for _, name := range unoffered {
		t.Run("an operator step that takes "+name+" is named at its place", func(t *testing.T) {
			refused(t, "", read+read+act(name), 2, "unoffered "+name)
		})
		t.Run("a schedule entry that takes "+name+" is named at its place in the schedule", func(t *testing.T) {
			refused(t, schedule("machine-button", name), read, 1, "unoffered "+name)
		})
	}
	t.Run("the first is named, the schedule judged before the steps", func(t *testing.T) {
		refused(t, schedule("clock-scale"), act("machine-console-write"), 0, "unoffered clock-scale")
		refused(t, "", read+act("clock-scale")+act("machine-console-write"), 1, "unoffered clock-scale")
	})
	t.Run("acts the node offers are taken, the clock's advance among them", func(t *testing.T) {
		taken(t, schedule("machine-button"), read+act("machine-button")+act("clock-advance"))
	})
	t.Run("a scenario that takes an act is taken by a node that offers every act", func(t *testing.T) {
		if rep, ok := scenario.Unoffered(scn(t, schedule("clock-scale"), act("clock-scale")), nil); ok {
			t.Errorf("Unoffered = %s, want the scenario taken", rep)
		}
	})
}
