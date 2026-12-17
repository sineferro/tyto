// SPDX-License-Identifier: BSD-3-Clause

package platform

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sineferro/tyto/internal/ipmi/sel"
)

// IPMISEL is the system event log that IPMI serves, which is one that the set's `event-log` models.
type IPMISEL struct {
	// Log is the name of its model.
	Log string `yaml:"log"`
	// ClockAt is the place, `<path>#<pointer>`, of the date and time of the controller's clock, which the log is dated on;
	// left out, no place shows that clock.
	ClockAt *string `yaml:"clockAt,omitempty"`
	// NTPAt is the place, `<path>#<pointer>`, of the boolean that says whether the controller's NTP is on, which has that
	// clock be the node's and keeps a client from setting it; left out, NTP is off.
	NTPAt *string `yaml:"ntpAt,omitempty"`
}

// checkSEL refuses a system event log that the capabilities c model no log of, or whose events no record could hold.
func (i *IPMI) checkSEL(c *Capabilities) error {
	if i.SEL == nil {
		return nil
	}
	var m LogModel
	if c.EventLog != nil {
		m = c.EventLog.Logs[i.SEL.Log]
	}
	if m.Entries == nil {
		return errors.New("/ipmi/sel/log: no log that the event-log capability models")
	}
	others := []*string{i.EnabledAt, i.RestorePolicyAt}
	if i.Identify != nil {
		others = append(others, &i.Identify.At)
	}
	for _, key := range []struct {
		name string
		at   *string
	}{{"clockAt", i.SEL.ClockAt}, {"ntpAt", i.SEL.NTPAt}} {
		switch {
		case key.at == nil:
			continue
		case !isPlace(*key.at):
			return fmt.Errorf("/ipmi/sel/%s: %w", key.name, errNoPlace)
		case slices.ContainsFunc(others, func(at *string) bool { return at != nil && *at == *key.at }):
			return fmt.Errorf("/ipmi/sel/%s: the place of another key", key.name)
		}
		others = append(others, key.at)
	}
	for _, name := range slices.Sorted(maps.Keys(m.Entries)) {
		if v := m.Entries[name].Event; v != nil {
			if _, err := v.Record(); err != nil {
				return fmt.Errorf("/capabilities/event-log/logs/%s/entries/%s/event/%w", i.SEL.Log, name, err)
			}
		}
	}
	return nil
}

// Record is the record of the event in a system event log, of no id and no time yet. Data it does not give are 0xff, as
// IPMI writes what is not told. An event that a record cannot hold is refused by its key.
func (v *LogEvent) Record() (sel.Record, error) {
	e := sel.Event{SensorNumber: uint8(v.SensorNumber), EventType: uint8(v.EventType), //nolint:gosec // both checked
		Deassert: v.Direction == LogDirections[1], Data: [3]byte{0xff, 0xff, 0xff}}
	generator, ok := sel.Hex(v.Generator, 2)
	if !ok {
		return sel.Record{}, errors.New("generator: not two bytes in hex, as 0x0020, which a record of the log of IPMI holds")
	}
	e.Generator = uint16(generator) //nolint:gosec // of two bytes
	if e.SensorType, ok = sel.SensorTypeOf(v.SensorType); !ok {
		return sel.Record{}, errors.New("sensorType: no type of sensor that DMTF names, nor a byte in hex, as 0xc1")
	}
	if v.EventType > 0x7f {
		return sel.Record{}, errors.New("eventType: over 127, the most that a record of the log of IPMI holds")
	}
	b, _ := hex.DecodeString(v.Data) // checked too
	copy(e.Data[:], b)
	return e.Record(), nil
}
