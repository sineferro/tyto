// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

const (
	countedSet     = "platforms/counted/controllers/bmc/L1.yaml"
	countedFamily  = "families/counted.yaml"
	countedMachine = "machines/counted.yaml"
	countedChassis = "/redfish/v1/Chassis/1"
)

// fixedRate adds to the counted tree a signal fixed in exponent form.
var fixedRate = machines.Replace("platforms/counted/hardware.yaml", "signals:\n",
	"signals:\n  chassis.rate0: {from: \" 1.5e-254\"}\n")

// What a reading names must be of the machine, or the start is refused.
func TestIPMIReadingsRefused(t *testing.T) {
	t.Parallel()
	const temp, card, power = `"q:card1.temp0"}`, `"c:card1", states: {present: 1, absent: 2}}`,
		`host.power, states: {"on": 1, "off": 0x40}}`
	for _, c := range []struct {
		was, stated string
		at          string
		want        error
	}{
		{temp, `"q:chassis.rate0"}`, "/ipmi/sdr/0/reading/source", errFixed},
		{temp, `"q:card1.temp9"}`, "/ipmi/sdr/0/reading/source", errNoSource},
		{card, `"c:card9", states: {present: 1}}`, "/ipmi/sdr/2/reading/source", errNoPart},
		{card, `"c:card1", states: {gone: 1}}`, "/ipmi/sdr/2/reading/states", errNoWord},
		{power, `card9.power, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.link-set, states: {"4": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.bios.active, states: {"1.0": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `card9.boot-enabled, states: {once: 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `nothing, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.power, states: {"On": 1}}`, "/ipmi/sdr/3/reading/states", errNoWord},
	} {
		at := "controllers/bmc/L1.yaml: " + c.at
		err := refusal(t, "counted", machines.Replace(countedSet, "reading: {source: "+c.was, "reading: {source: "+c.stated),
			fixedRate)
		var r *ReadingError
		if !errors.As(err, &r) || r.Error() != at+": "+c.want.Error() {
			t.Errorf("%s: %v, want %v at %s", c.stated, err, c.want, at)
		}
	}
}
