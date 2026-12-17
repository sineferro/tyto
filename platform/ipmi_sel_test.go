// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"encoding/hex"
	"errors"
	"testing"

	"github.com/sineferro/tyto/platform"
)

// logged is a set that models the log `events` with one entry of an event, beside a log of an entry whose event no record
// holds, and serves IPMI with the keys.
func logged(event, keys string) string {
	const log = "service: /redfish/v1/Managers/1/LogServices/"
	return bmcWith("\n  event-log:\n    logs:\n" +
		"      events: {" + log + "Events, capacity: 4, full: wrap, entries: {one: {entryType: SEL, severity: OK, " +
		"message: One, event: " + event + "}, two: {entryType: Oem, severity: OK, message: Two}}}\n" +
		"      audit: {" + log + "Audit, capacity: 4, full: wrap, entries: {one: {entryType: SEL, severity: OK, message: One, " +
		"event: {generator: BMC, sensorType: Door, sensorNumber: 1, eventType: 255, direction: assert, data: \"00\"}}}}\n" +
		"ipmi: " + keys)
}

// sound is an event that a record holds.
const sound = `{generator: "0x0120", sensorType: Fan, sensorNumber: 255, eventType: 127, direction: deassert, data: "01A2"}`

func TestIPMISEL(t *testing.T) {
	t.Parallel()
	const clockAt, entry = "/redfish/v1/Managers/1#/DateTime", "/capabilities/event-log/logs/events/entries/one/event/"
	const another = "/ipmi/sel/clockAt: the place of another key"
	const ntp = "/redfish/v1/Managers/1/NetworkProtocol#/NTP/ProtocolEnabled"
	for _, c := range []struct{ name, event, keys, said string }{
		{"a log", sound, "{sel: {log: events}}", ""},
		{"a log and its clock", sound, `{sel: {log: events, clockAt: "` + clockAt + `"}}`, ""},
		{"no log", `{generator: BMC, sensorType: Door, sensorNumber: 1, eventType: 255, direction: assert, data: "00"}`,
			"{}", ""},
		{"a log there is not", sound, "{sel: {log: zqcanary}}", "/ipmi/sel/log: no log that the event-log capability models"},
		{"a log of no name", sound, "{sel: {}}", "/ipmi/sel/log: no log that the event-log capability models"},
		{"a null", sound, "{sel: ~}", "/ipmi: a null, which would read as left out"},
		{"a clock at no place", sound, "{sel: {log: events, clockAt: /redfish/v1}}",
			"/ipmi/sel/clockAt: no place, which is a path and the pointer of a member"},
		{"a clock at the switch", sound,
			`{enabledAt: "` + clockAt + `", sel: {log: events, clockAt: "` + clockAt + `"}}`, another},
		{"a clock at the restore policy", sound,
			`{restorePolicyAt: "` + clockAt + `", sel: {log: events, clockAt: "` + clockAt + `"}}`, another},
		{"a clock at the indicator", sound,
			`{identify: {at: "` + clockAt + `", lit: a, off: b}, sel: {log: events, clockAt: "` + clockAt + `"}}`, another},
		{"a log, its clock and NTP", sound, `{sel: {log: events, clockAt: "` + clockAt + `", ntpAt: "` + ntp + `"}}`, ""},
		{"NTP at no place", sound, "{sel: {log: events, ntpAt: /redfish/v1}}",
			"/ipmi/sel/ntpAt: no place, which is a path and the pointer of a member"},
		{"NTP at the clock", sound, `{sel: {log: events, clockAt: "` + clockAt + `", ntpAt: "` + clockAt + `"}}`,
			"/ipmi/sel/ntpAt: the place of another key"},
		{"NTP at the switch", sound, `{enabledAt: "` + ntp + `", sel: {log: events, ntpAt: "` + ntp + `"}}`,
			"/ipmi/sel/ntpAt: the place of another key"},
		{"a generator of a word",
			`{generator: BMC, sensorType: Fan, sensorNumber: 1, eventType: 1, direction: assert, data: "00"}`,
			"{sel: {log: events}}",
			entry + "generator: not two bytes in hex, as 0x0020, which a record of the log of IPMI holds"},
		{"a sensor of no type",
			`{generator: "0x0020", sensorType: Door, sensorNumber: 1, eventType: 1, direction: assert, data: "00"}`,
			"{sel: {log: events}}", entry + "sensorType: no type of sensor that DMTF names, nor a byte in hex, as 0xc1"},
		{"an event type too high",
			`{generator: "0x0020", sensorType: "0xc1", sensorNumber: 1, eventType: 128, direction: assert, ` +
				`data: "00"}`, "{sel: {log: events}}",
			entry + "eventType: over 127, the most that a record of the log of IPMI holds"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := platform.Load(tree(map[string]string{bmcSet: logged(c.event, c.keys)}), b1)
			if c.said == "" {
				if err != nil {
					t.Errorf("Load = %v, want it to load", err)
				}
				return
			}
			if want := "platform: " + bmcSet + " is not valid platform data: " + c.said; !errors.Is(err, platform.ErrMalformed) ||
				err.Error() != want {
				t.Errorf("Load = %v, want %q", err, want)
			}
		})
	}
	p := load(t, tree(map[string]string{bmcSet: logged(sound, "{sel: {log: events}}")}), b1)
	r, err := p.Sets["bmc"].Capabilities.EventLog.Logs["events"].Entries["one"].Event.Record()
	if got := hex.EncodeToString(r[:]); err != nil || got != "0000020000000020010404ffff01a2ff" {
		t.Errorf("the record is %s, %v", got, err)
	}
}

func TestIPMISELWithoutModel(t *testing.T) {
	t.Parallel()
	_, err := platform.Load(tree(map[string]string{bmcSet: ipmiWith("{sel: {log: events}}")}), b1)
	want := "platform: " + bmcSet + " is not valid platform data: /ipmi/sel/log: no log that the event-log capability models"
	if err == nil || err.Error() != want {
		t.Errorf("Load = %v, want %q", err, want)
	}
}
