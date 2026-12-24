// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// scenarioLine is the command line that serves scenario of the roost at dir, with the settings in extra after it.
func scenarioLine(dir, scenario string, extra ...string) []string {
	return append([]string{"--roost", dir, "--scenario", scenario, "--addr", testkit.Loopback(), "--admin-addr",
		testkit.Loopback()}, extra...)
}

// steps are a scenario's one step, for the scenarios a test writes.
const steps = "steps:\n  - session: {login: admin, requests: [{method: GET, path: /redfish/v1}]}\n"

func TestServeScenario(t *testing.T) {
	t.Setenv("TYTO_TEST_FAMILY", "") // a scenario's start names no capture directory, so no family is added to the line
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	dir := machines.Own(t)
	level := func(t *testing.T, args ...string) string {
		t.Helper()
		_, admin, _ := launched(t, "", scenarioLine(dir, args[0], args[1:]...)...)
		return adminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/status")
	}
	t.Run("T-MODEL-337", func(t *testing.T) {
		t.Run("a scenario's start serves the machine at the bundle it names", func(t *testing.T) {
			if got := level(t, "relevel-fresh", "--machine", "levels"); !strings.Contains(got, `"level":"L2"`) {
				t.Errorf("status = %.300s, want the L2 fixture the scenario starts on", got)
			}
			if got := level(t, "relevel", "--machine", "levels"); !strings.Contains(got, `"level":"L1"`) {
				t.Errorf("status = %.300s, want the L1 fixture the scenario starts on", got)
			}
		})
		t.Run("the only machine the scenario applies to is the default", func(t *testing.T) {
			if got := level(t, "level-steps"); !strings.Contains(got, `"level":"L1"`) {
				t.Errorf("status = %.300s, want the L1 fixture", got)
			}
		})
		t.Run("a machine's own entry in the scenario picks its bundle", func(t *testing.T) {
			if got := level(t, "client-read", "--machine", "levels"); !strings.Contains(got, `"level":"L1"`) {
				t.Errorf("status = %.300s, want the L1 fixture its entry names", got)
			}
		})
		t.Run("a node served at a scenario's start moves to another bundle of its tree", func(t *testing.T) {
			redfish, admin, _ := launched(t, "", scenarioLine(dir, "relevel", "--machine", "levels")...)
			n := listening{redfish, admin}
			nodetest.AdminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := adminRead(t, n, "/admin/v1/status"); !strings.Contains(got, `"level":"L2"`) {
				t.Errorf("status after the act = %.300s, want the L2 fixture", got)
			}
		})
		t.Run("a machine with no tree has no such act", func(t *testing.T) {
			bare := machines.Crafted(t, machines.Write("scenarios/bare.yaml", "apiVersion: roost/v1\nkind: Scenario\n"+steps))
			redfish, admin, _ := launched(t, "", scenarioLine(bare, "bare", "--machine", "plain")...)
			nodetest.AdminWant(t, listening{redfish, admin}, 404, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		})
	})
	t.Run("T-MODEL-338", func(t *testing.T) {
		const alone = "--machine names the machine"
		for name, c := range map[string]struct {
			extra []string
			want  string
		}{
			"a capture directory": {[]string{"--replay", t.TempDir()}, "excludes --replay"},
			"a platform":          {[]string{"--platform", "levels"}, "excludes --replay"},
			"a bundle":            {[]string{"--bundle", "b1"}, "excludes --replay"},
			"a family":            {[]string{"--family", "levels"}, "excludes --replay"},
		} {
			t.Run(name+" is refused beside --scenario", func(t *testing.T) {
				code, stdout, stderr := ranServe(t, "", scenarioLine(dir, "relevel-fresh", c.extra...)...)
				if code != 2 || stdout != "" || !strings.Contains(stderr, c.want) {
					t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, c.want)
				}
			})
		}
		t.Run("--scenario without a roost is refused", func(t *testing.T) {
			code, stdout, stderr := ranServe(t, "", "--scenario", "relevel-fresh", "--addr", testkit.Loopback())
			if code != 2 || stdout != "" || !strings.Contains(stderr, "--roost") {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 naming --roost", code, stdout, stderr)
			}
		})
		t.Run("--machine without a scenario is refused", func(t *testing.T) {
			code, stdout, stderr := ranServe(t, "", "--roost", dir, "--platform", "levels", "--bundle", "b1",
				"--machine", "levels")
			if code != 2 || stdout != "" || !strings.Contains(stderr, alone) {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, alone)
			}
		})
	})
	t.Run("T-MODEL-339", func(t *testing.T) {
		const noMachine, refused = "names no machine the scenario applies to", "--roost is refused"
		const head, graphed = "apiVersion: roost/v1\nkind: Scenario\n", "needs: [firmware-steps]\nroles: [image]\n"
		crafted := machines.Crafted(t,
			machines.Write("scenarios/nowhere.yaml", head+"roles: [nobody]\n"+steps),
			machines.Write("scenarios/nostart.yaml", head+graphed+steps),
			machines.Write("scenarios/farstart.yaml", head+graphed+"start: {bundle: b9}\n"+steps),
			machines.Write("scenarios/broken.yaml", head+"roles: [image]\n"))
		for name, c := range map[string]struct {
			dir      string
			scenario string
			extra    []string
			code     int
			want     string
		}{
			"a scenario the roost lacks":            {dir, "nope", nil, 2, "names no scenario"},
			"a machine the roost lacks":             {dir, "relevel-fresh", []string{"--machine", "nope"}, 2, noMachine},
			"a machine the scenario does not apply": {dir, "relevel-fresh", []string{"--machine", "plain"}, 2, noMachine},
			"several machines and none named":       {dir, "client-power", nil, 2, "applies to several machines"},
			"pinned writes of a modelled start": {dir, "relevel-fresh",
				[]string{"--machine", "levels", "--replay-writes", "pin"}, 2, "cannot pin them"},
			"no machine at all":                      {crafted, "nowhere", nil, 2, "applies to no machine"},
			"a tree of several bundles and no start": {crafted, "nostart", nil, 2, "names no start"},
			"a start the tree lacks":                 {crafted, "farstart", nil, 4, "start does not resolve"},
			"a scenario that does not read":          {crafted, "broken", nil, 4, refused},
		} {
			t.Run(name+" is refused", func(t *testing.T) {
				code, stdout, stderr := ranServe(t, "", scenarioLine(c.dir, c.scenario, c.extra...)...)
				if code != c.code || stdout != "" || !strings.Contains(stderr, c.want) {
					t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", code, stdout, stderr, c.code, c.want)
				}
			})
		}
	})
}
