// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/node/nodetest"
)

// scheduled is a scenario of the levels machine that holds the schedule given, one entry to a line.
func scheduled(entries ...string) string {
	return "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\nwith: {feed: no-such-feed}\n" +
		"machines: {levels: {start: {bundle: b1}, with: {feed: other-feed}}}\nschedule:\n  - " + strings.Join(entries, "\n  - ") +
		"\n" + steps
}

// pastBound declares a list parameter of 64 KiB: two uses of it take a body past the bound of one as encoded.
var pastBound = "with: {l: [" + strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 1<<10)+", ", 64), ", ") + "]}\n"

func TestServeSchedule(t *testing.T) {
	t.Setenv("TYTO_TEST_FAMILY", "")
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	const failing = "{after: %s, act: machine-ac-loss, body: {feed: \"{feed}\"}}"
	at := func(after string) string { return fmt.Sprintf(failing, after) }
	dir := machines.Crafted(t,
		machines.Write("scenarios/mock.yaml", scheduled(at("0s"), at("5m"))),
		machines.Write("scenarios/level.yaml", scheduled("{after: 0s, act: level, body: {bundle: b2}}")),
		machines.Write("scenarios/role.yaml", strings.Replace(scheduled("{after: 1h, act: machine-button, body: "+
			"{computer: \"{system}\"}}"), "needs: [reset]\n", "needs: [reset]\nroles: [system]\n", 1)),
		machines.Write("scenarios/far.yaml", scheduled("{after: 721h, act: clock-scale, body: {scale: 2}}")),
		machines.Write("scenarios/big.yaml", "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\n"+pastBound+
			"machines: {levels: {start: {bundle: b1}}}\nschedule:\n"+
			"  - {after: 1h, act: machine-button, body: {computer: \"{l}\", other: \"{l}\"}}\n"+steps),
		machines.Write("scenarios/none.yaml", "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\n"+
			"machines: {levels: {start: {bundle: b1}}}\n"+steps))
	t.Run("T-MODEL-442", func(t *testing.T) {
		t.Run("the schedule is loaded before the node is announced, and falls due on the node clock", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "mock", "--machine", "levels")...)
			n := listening{redfish, admin}
			if got := adminRead(t, n, "/admin/v1/status"); !strings.Contains(got, `"scheduleFailed":1`) {
				t.Errorf("status = %.600s, want the entry due at once made and failed", got)
			}
			got := adminRead(t, n, "/admin/v1/schedule")
			for _, want := range []string{`"state":"failed"`, `"state":"pending"`, `"body":{"feed":"other-feed"}`} {
				if !strings.Contains(got, want) {
					t.Errorf("schedule = %.900s, want %s: the machine's own value, one entry made and one waiting", got, want)
				}
			}
			nodetest.AdminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"5m"}`)
			if got := adminRead(t, n, "/admin/v1/status"); !strings.Contains(got, `"scheduleFailed":2`) {
				t.Errorf("status after 5m = %.600s, want the second entry made", got)
			}
		})
		t.Run("an entry due at once is made before the node serves: a level move is in", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "level", "--machine", "levels")...)
			if got := adminRead(t, listening{redfish, admin}, "/admin/v1/status"); !strings.Contains(got, `"level":"L2"`) {
				t.Errorf("status = %.300s, want the L2 fixture the entry moved to", got)
			}
		})
		t.Run("the test roost's scheduled power cut is made and undone as the clock runs, and fails nothing", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "client-ac-scheduled", "--machine", "levels")...)
			n := listening{redfish, admin}
			states := func() string {
				got := adminRead(t, n, "/admin/v1/schedule")
				return fmt.Sprint(strings.Count(got, `"state":"pending"`), strings.Count(got, `"state":"fired"`))
			}
			if got := states(); got != "2 0" {
				t.Fatalf("pending and fired at the start = %s, want 2 0", got)
			}
			nodetest.AdminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"2m"}`)
			if got := states(); got != "1 1" {
				t.Errorf("pending and fired after 2m = %s, want 1 1: the cut made", got)
			}
			nodetest.AdminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"20m"}`)
			if got := states(); got != "0 2" {
				t.Errorf("pending and fired after 22m = %s, want 0 2: the AC restored", got)
			}
			if got := adminRead(t, n, "/admin/v1/status"); strings.Contains(got, "scheduleFailed") {
				t.Errorf("status = %.600s, want no scheduled act failed", got)
			}
		})
		t.Run("a role of the machine's family fills a body", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "role", "--machine", "levels")...)
			got := adminRead(t, listening{redfish, admin}, "/admin/v1/schedule")
			if !strings.Contains(got, `"computer":"/redfish/`) {
				t.Errorf("schedule = %.600s, want the role's path in the body", got)
			}
		})
		t.Run("a scenario with no schedule loads none", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "none", "--machine", "levels")...)
			if got := adminRead(t, listening{redfish, admin}, "/admin/v1/schedule"); !strings.Contains(got, `"entries":[]`) {
				t.Errorf("schedule = %.300s, want no entries", got)
			}
		})
		t.Run("every node of a count has it", func(t *testing.T) {
			_, admin, _ := launchedNodes(t, "", 2, scenarioLine(dir, "mock", "--machine", "levels", "--count", "2")...)
			for i, a := range admin {
				got := adminRead(t, nodetest.TCPAdmin(a), "/admin/v1/schedule")
				if strings.Count(got, `"act":"machine-ac-loss"`) != 2 {
					t.Errorf("node %d schedule = %.600s, want its two entries", i, got)
				}
			}
		})
		t.Run("an entry the machine's values take past the bound of a body ends the start", func(t *testing.T) {
			code, stdout, stderr := ranServe(t, "", scenarioLine(dir, "big", "--machine", "levels")...)
			if code != 4 || stdout != "" || !strings.Contains(stderr, "the scenario's schedule does not fill in on the machine") {
				t.Errorf("exit %d, stdout %q, stderr %.300q; want 4, nothing printed and the fixed words", code, stdout, stderr)
			}
		})
		t.Run("an entry the node refuses ends the start, naming nothing of it", func(t *testing.T) {
			code, stdout, stderr := ranServe(t, "", scenarioLine(dir, "far", "--machine", "levels")...)
			if code != 4 || stdout != "" || !strings.Contains(stderr, "the scenario's schedule is refused by the node") ||
				strings.Contains(stderr, "721h") {
				t.Errorf("exit %d, stdout %q, stderr %q; want 4, nothing printed and the fixed words", code, stdout, stderr)
			}
		})
	})
}
