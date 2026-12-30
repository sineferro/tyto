// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
)

// orderedMachine is the host machine with a settings resource of its system that takes the boot order, showing body. more is what
// else its set states of that.
func orderedMachine(t *testing.T, body, more string) *machines.M {
	t.Helper()
	const options = "  - path: /redfish/v1/Systems/1/BootOptions\n"
	return machines.CraftedNamed(t, "host",
		machines.Replace("machines/host.yaml", options, "  - path: /redfish/v1/Systems/1/Settings\n    style: bmc\n"+
			"    allow: GET, PATCH\n    build: ComputerSystem\n    version: v1_29_0\n    body: "+body+"\n"+options),
		machines.Replace("machines/host.yaml", "      SKU: SKU-100\n", "      SKU: SKU-100\n      \"@Redfish.Settings\": "+
			"{SettingsObject: {\"@odata.id\": /redfish/v1/Systems/1/Settings}}\n"),
		machines.Replace("platforms/host/controllers/bmc/L1.yaml", "  boot-order: {}\n",
			"  boot-order: {settings: \"{system}/Settings\""+more+"}\n"))
}

// A system that takes its boot order at its settings resource holds it there until the next POST, and shows it from then; its
// own write goes on being taken at once.
func TestBootOrderAtSettings(t *testing.T) {
	t.Parallel()
	const (
		system, settings = "/redfish/v1/Systems/1", "/redfish/v1/Systems/1/Settings"
		first, second    = `["Boot0001","Boot0002"]`, `["Boot0002","Boot0001"]`
	)
	t.Run("T-SETTING-004", func(t *testing.T) {
		r := firstModelled(t, orderedMachine(t, "{Name: Pending, Boot: {BootOrder: [Boot0001, Boot0002]}}", ""))
		shows := func(when, inForce, pending string) {
			t.Helper()
			for path, want := range map[string]string{system: inForce, settings: pending} {
				if got := servedLiteral(t, r, path, "/Boot/BootOrder"); got != want {
					t.Errorf("%s the order at %s is %s, want %s", when, path, got, want)
				}
			}
		}
		patch := func(path, order string, status int) {
			t.Helper()
			if got := r.Fetch(t, "PATCH", path, `{"Boot":{"BootOrder":`+order+`}}`); got.Status/100 != status {
				t.Fatalf("PATCH %s of %s = %d %s, want %dxx", path, order, got.Status, got.Body, status)
			}
		}
		shows("as captured", first, first)
		patch(settings, `["Boot0002"]`, 4)
		patch(settings, second, 2)
		shows("before the POST", first, second)
		if got := r.Fetch(t, "POST", system+"/Actions/ComputerSystem.Reset", `{"ResetType":"On"}`); got.Status/100 != 2 {
			t.Fatalf("a power-on = %d %s", got.Status, got.Body)
		}
		r.clk.Advance(time.Hour)
		shows("after the POST", second, second)
		patch(system, first, 2)
		shows("after a write of the system", first, first)
	})
	t.Run("a settings resource that shows no order shows the one that waits alone", func(t *testing.T) {
		r := firstModelled(t, orderedMachine(t, "{Name: Pending}", ""))
		before := r.Fetch(t, "GET", settings)
		if got := r.Fetch(t, "PATCH", settings, `{"Boot":{"BootOrder":`+second+`}}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		if got := servedLiteral(t, r, settings, "/Boot/BootOrder"); got != second {
			t.Errorf("the order that waits is %s, want %s", got, second)
		}
		if got := r.Fetch(t, "POST", system+"/Actions/ComputerSystem.Reset", `{"ResetType":"On"}`); got.Status/100 != 2 {
			t.Fatalf("a power-on = %d %s", got.Status, got.Body)
		}
		r.clk.Advance(time.Hour)
		if got := servedLiteral(t, r, system, "/Boot/BootOrder"); got != second {
			t.Errorf("after the POST the system's order is %s, want %s", got, second)
		}
		if got := r.Fetch(t, "GET", settings); string(got.Body) != string(before.Body) {
			t.Errorf("after the POST the settings are %s, want them as captured: %s", got.Body, before.Body)
		}
	})
	t.Run("an order that the settings resource alone takes", func(t *testing.T) {
		r := firstModelled(t, orderedMachine(t, "{Name: Pending}", ", livePatch: refuse"))
		order := `{"Boot":{"BootOrder":` + second + `}}`
		got := r.Fetch(t, "PATCH", system, order)
		if body := string(got.Body); got.Status != 400 || !strings.Contains(body, "PropertyNotWritable") ||
			!strings.Contains(body, `"Boot/BootOrder"`) {
			t.Errorf("PATCH of the system = %d %s, want the order refused as not writable", got.Status, got.Body)
		}
		if got := r.Fetch(t, "PATCH", settings, order); got.Status/100 != 2 {
			t.Fatalf("PATCH of the settings = %d %s", got.Status, got.Body)
		}
	})
}
