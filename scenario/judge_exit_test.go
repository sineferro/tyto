// SPDX-License-Identifier: BSD-3-Clause

package scenario_test

import (
	"fmt"
	"testing"

	"github.com/sineferro/tyto/scenario"
)

func TestScenarioExitCodes(t *testing.T) {
	c, tg := oneClient(t)
	for _, exit := range []int{-1, 0, 1, 2, 17, 254, 255} { // -1 is a program that a signal ended
		c.out = scenario.Ran{Exit: exit}
		for _, want := range []int{0, 1, 2, 17, 254, 255} {
			rep := scRun(t, "", cStep(fmt.Sprintf("auth: basic, args: [x], expect: {exit: %d}", want)), tg)
			if (exit == want) != (rep.Status == scenario.Passed) {
				t.Errorf("a run that exits %d, held to exit %d: %s", exit, want, rep)
			}
			if exit != want {
				scFailed(t, rep, 0, -1, 0, "exit")
			}
		}
		rep := scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: nonzero}"), tg)
		if (exit != 0) != (rep.Status == scenario.Passed) {
			t.Errorf("a run that exits %d, held to nonzero: %s", exit, rep)
		}
	}
	t.Run("a run with no expect must exit 0, of a client or a tool, and one whose expect names no exit may exit as it does",
		func(t *testing.T) {
			tg.Tools = map[string]scenario.Client{"p": c}
			tool := "  - client: {tool: p, auth: basic, args: [x]}\n"
			c.out = scenario.Ran{}
			scPassed(t, scRun(t, "", cStep("auth: basic, args: [x]")+tool, tg))
			c.out = scenario.Ran{Exit: 1, Out: []byte("told")}
			scFailed(t, scRun(t, "", cStep("auth: basic, args: [x]"), tg), 0, -1, 0, "exit")
			scFailed(t, scRun(t, "", tool, tg), 0, -1, 0, "exit")
			scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {contains: [told]}"), tg))
		})
	t.Run("a number written as text is the same number", func(t *testing.T) {
		c.out = scenario.Ran{Exit: 17}
		scPassed(t, scRun(t, "", cStep("auth: basic, args: [x], expect: {exit: \"17\"}"), tg))
	})
}
