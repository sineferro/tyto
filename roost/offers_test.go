// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
)

func TestRelayed(t *testing.T) {
	relay := map[string]profile.Relay{"sat": {}}
	table := profile.Table{
		Defaults: map[string]profile.Profile{"none": {}, "defaults": {Relays: relay}, "level": {}, "two": {Relays: relay}},
		Images: map[profile.Key]profile.Profile{{Family: "level", Version: "L1"}: {Relays: relay},
			{Family: "two", Version: "L1"}: {Relays: map[string]profile.Relay{"other": {}}}},
	}
	for _, c := range []struct {
		family string
		want   []string
	}{
		{"none", nil}, {"defaults", []string{"sat"}}, {"level", []string{"sat"}}, {"two", []string{"other", "sat"}},
		{"absent", nil},
	} {
		if got := roost.Relayed(table, c.family); !slices.Equal(got, c.want) {
			t.Errorf("Relayed(%s) = %v; want %v", c.family, got, c.want)
		}
	}
}

const (
	built = "  - {path: /redfish/v1/Sensors/1, style: c, build: Sensor, version: v1_0_0, body: {}}\n"
	port  = "  - {path: /redfish/v1/Ports/1, style: c, build: Port, version: v1_0_0, body: {}}\n"
	rep   = "  - {path: /redfish/v1/Reports/1, style: c, build: MetricReport, version: v1_0_0, body: {}}\n"
)

func TestOffers(t *testing.T) {
	table := profile.Table{Defaults: map[string]profile.Profile{"plain": {},
		"relayed": {Relays: map[string]profile.Relay{"sat": {}}},
		"paired":  {Relays: map[string]profile.Relay{"sat": {}, "other": {}}}}}
	for _, c := range []struct {
		name, body, family string
		tree, want         []string
	}{
		{"a machine of nothing", root, "plain", nil, nil},
		{"each built kind, once", root + built + strings.Replace(built, "/1", "/2", 1) + port + rep, "plain", nil,
			[]string{"metric-report", "ports", "sensors"}},
		{"a kind built only in the variant with no switch on", machine + "switches: [sw]\nresources:\n" +
			"  - {path: /redfish/v1, style: c, body: {Id: r}}\n" +
			strings.Replace(port, "build:", "when: [sw], build:", 1) +
			strings.Replace(built, "build:", "when: ['!sw'], build:", 1),
			"plain", nil, []string{"sensors"}},
		{"a host that goes off", root + "hostOff: {dark: [c], status: 503, form: e}\n", "plain", nil, []string{"host-off"}},
		{"a family that relays one controller", root, "relayed", nil, []string{"relay"}},
		{"a family that relays two", root, "paired", nil, []string{"relays"}},
		{"the needs of its platform tree, merged and sorted", root + port, "plain", []string{"reset", "divergences"},
			[]string{"divergences", "ports", "reset"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, err := roost.ReadMachine([]byte(c.body))
			if err != nil {
				t.Fatal(err)
			}
			m.Family = c.family
			if got := roost.Offers(m, table, c.tree); !slices.Equal(got, c.want) {
				t.Errorf("Offers = %v; want %v", got, c.want)
			}
		})
	}
	t.Run("a machine that declares what it has is refused", func(t *testing.T) {
		if _, err := roost.ReadMachine([]byte(root + "has: [relay]\n")); err == nil {
			t.Error("a machine with has: was read")
		}
	})
}
