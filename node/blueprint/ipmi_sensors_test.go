// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"testing"

	"github.com/sineferro/libhootl/ipmi/records"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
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
	const temp, power = `"q:card1.temp0"}`,
		`host.power, states: {"on": 1, "off": 0x40}}`
	for _, c := range []struct {
		was, stated string
		at          string
		want        error
	}{
		{temp, `"q:card1.temp9"}`, "/ipmi/sdr/0/reading/source", errNoSource},
		{power, `card9.power, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.link-set, states: {"4": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `host.bios.active, states: {"1.0": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `card9.boot-enabled, states: {once: 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
		{power, `nothing, states: {"on": 1}}`, "/ipmi/sdr/3/reading/source", errNoSource},
	} {
		at := "controllers/bmc/L1.yaml: " + c.at
		err := refusal(t, "counted", machines.Replace(countedSet, "reading: {source: "+c.was, "reading: {source: "+c.stated))
		var r *ReadingError
		if !errors.As(err, &r) || r.Error() != at+": "+c.want.Error() {
			t.Errorf("%s: %v, want %v at %s", c.stated, err, c.want, at)
		}
	}
}

// What the sensors of a signal can tell is what any of its records can, and a hysteresis only where a record tells one.
func TestRangesOf(t *testing.T) {
	record := func(id uint16, m int16, support uint8) platform.IPMIRecord {
		full := &records.Full{Factors: records.Factors{M: m}, Maximum: 255}
		full.Owner, full.Number, full.Type, full.EventType = 0x20, uint8(id), 1, 1
		full.Capabilities.ThresholdAccess, full.Capabilities.HysteresisSupport = 2, support
		full.ReadingMask = 0x30
		return platform.IPMIRecord{ID: &id, Full: full, Reading: &platform.IPMIReading{Source: "q:gpu1.temp0"}}
	}
	for _, c := range []struct {
		name string
		sdr  []platform.IPMIRecord
		want machine.Range
	}{
		{"a wide one and a narrow", []platform.IPMIRecord{record(1, 2, 2), record(2, 1, 2)},
			machine.Range{High: 510_000_000, Hysteresis: 510_000_000}},
		{"a wide one that tells no hysteresis", []platform.IPMIRecord{record(1, 1, 1), record(2, 2, 0)},
			machine.Range{High: 510_000_000, Hysteresis: 255_000_000}},
		{"no hysteresis", []platform.IPMIRecord{record(1, 1, 0)}, machine.Range{High: 255_000_000}},
	} {
		if got := rangesOf(&platform.IPMI{SDR: c.sdr}); len(got) != 1 || got["gpu1.temp0"] != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
