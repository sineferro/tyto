// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform"
)

// listOf is a YAML flow list of n short values.
func listOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("v%d", i)
	}
	return "[" + strings.Join(vs, ", ") + "]"
}

// posts is a YAML flow list of n POST states, each held a second.
func posts(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("{state: S%d, for: 1s}", i)
	}
	return "[" + strings.Join(vs, ", ") + "]"
}

// pointersOf is a YAML flow list of n stored pointers.
func pointersOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("{pointer: /v%d, kind: boolean}", i)
	}
	return "[" + strings.Join(vs, ", ") + "]"
}

// mapOf is a YAML flow map of n short entries.
func mapOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("T%d: on", i)
	}
	return "{" + strings.Join(vs, ", ") + "}"
}

// Each capability's parameters load in their forms, at each bound and in each switch position, and are refused one
// past a bound, out of a position, or not well formed.
func TestCapabilityParameters(t *testing.T) {
	long := strings.Repeat("x", 512)
	mirror := func(over string) string {
		return "mirrored-boot-order: {resource: '{system}/Oem/Fixed', pointer: /Order, modePointer: /Mode, modes: [A], " +
			"deviceAfter: ':'" + over + "}"
	}
	post := "post-code: {resource: '{manager}/Post', pointer: /Code, off: '0', init: [a]"
	for _, c := range []struct {
		name, caps string
		loads      bool
	}{
		{"every capability, at its defaults where it has them", "{reset: {}, boot-override: {}, boot-order: {}, " +
			mirror("") + ", staged-settings: {}, stored-settings: {resources: [/redfish/v1/X]}, " + post +
			"}, virtual-media: {protocols: [HTTP]}}", true},
		{"none", "{}", true},
		{"a capability of null", "{boot-order: null}", false},
		{"a capability of a tilde", "{boot-order: ~}", false},
		{"a capability left empty", "\n  boot-order:\n  reset: {}", false},
		{"64 reset acts", "{reset: {acts: " + mapOf(64) + "}}", true},
		{"65 reset acts", "{reset: {acts: " + mapOf(65) + "}}", false},
		{"a reset act of no name", "{reset: {acts: {On: ''}}}", false},
		{"every reset act", "{reset: {acts: {A: on, B: off, C: shutdown, D: restart, E: nmi, F: button, G: host-reset, " +
			"H: dc-cycle}}}", true},
		{"a reset act no system takes", "{reset: {acts: {On: explode}}}", false},
		{"64 override modes", "{boot-override: {modes: " + listOf(64) + "}}", true},
		{"65 override modes", "{boot-override: {modes: " + listOf(65) + "}}", false},
		{"an override that keeps its target once taken", "{boot-override: {targetAfterOnce: keep}}", true},
		{"an override that shows none once taken", "{boot-override: {targetAfterOnce: none}}", true},
		{"an override of another target once taken", "{boot-override: {targetAfterOnce: other}}", false},
		{"an enablement of 512 bytes", "{boot-override: {enablements: [" + long + "]}}", true},
		{"an enablement of 513 bytes", "{boot-override: {enablements: [x" + long + "]}}", false},
		{"a boot order with a parameter", "{boot-order: {at: x}}", false},
		{"sessions kept across a reset, with a parameter", "{reset-keeps-sessions: {for: 1s}}", false},
		{"a mirrored boot order of no modes", "{" + strings.Replace(mirror(""), "modes: [A]", "modes: []", 1) + "}", false},
		{"a mirrored boot order of no device rule or mode", "{mirrored-boot-order: {resource: '{system}/Oem/Fixed', " +
			"pointer: /Order, modes: [A]}}", true},
		{"a mirrored boot order shown elsewhere than written", "{" + mirror(", showPointer: /Shown, showModePointer: /M2") +
			"}", true},
		{"a mirrored boot order shown at a pointer badly escaped", "{" + mirror(", showPointer: /a~2") + "}", false},
		{"64 mirrored modes", "{" + strings.Replace(mirror(""), "modes: [A]", "modes: "+listOf(64), 1) + "}", true},
		{"65 mirrored modes", "{" + strings.Replace(mirror(""), "modes: [A]", "modes: "+listOf(65), 1) + "}", false},
		{"a path of 512 bytes", "{" + strings.Replace(mirror(""), "/Oem/Fixed", "/"+strings.Repeat("p", 503), 1) + "}", true},
		{"a path of 513 bytes", "{" + strings.Replace(mirror(""), "/Oem/Fixed", "/"+strings.Repeat("p", 504), 1) + "}", false},
		{"a pointer of 512 bytes", "{" + strings.Replace(mirror(""), "pointer: /Order", "pointer: /"+long[1:], 1) + "}",
			true},
		{"a pointer of 513 bytes", "{" + strings.Replace(mirror(""), "pointer: /Order", "pointer: /"+long, 1) + "}",
			false},
		{"a mirrored boot order at a path out of the tree", "{" + strings.Replace(mirror(""), "/Oem/Fixed", "/../x", 1) +
			"}", false},
		{"a mirrored boot order at a path under no root", "{" + strings.Replace(mirror(""), "'{system}/Oem/Fixed'",
			"Oem/Fixed", 1) + "}", false},
		{"a mirrored boot order at a pointer to the root", "{" + strings.Replace(mirror(""), "pointer: /Order",
			"pointer: ''", 1) + "}", false},
		{"a mirrored boot order at a pointer badly escaped", "{" + strings.Replace(mirror(""), "pointer: /Order",
			"pointer: /a~2", 1) + "}", false},
		{"staged settings staging, by delta, at the next POST", "{staged-settings: {object: '{system}/Settings/Pending', " +
			"livePatch: stage, copy: delta, applyOn: next-post}}", true},
		{"staged settings refusing, in full, at once", "{staged-settings: {livePatch: refuse, copy: full, " +
			"applyOn: immediate}}", true},
		{"staged settings of another live patch", "{staged-settings: {livePatch: merge}}", false},
		{"staged settings of another copy", "{staged-settings: {copy: half}}", false},
		{"staged settings of another apply", "{staged-settings: {applyOn: reboot}}", false},
		{"staged settings on the system itself", "{staged-settings: {resource: '{system}', attributes: /Settings}}", true},
		{"staged settings under a manager",
			"{staged-settings: {resource: '{manager}/Config', object: '{manager}/Config/Pending'}}", true},
		{"staged settings at a pointer to the root", "{staged-settings: {resource: '{system}', attributes: '/'}}", false},
		{"staged settings at a pointer badly escaped", "{staged-settings: {attributes: /a~2}}", false},
		{"staged settings that fail an apply keeping them", "{staged-settings: {applyFailure: {messages: [A.1.Failed, " +
			"B.1.Bad], settings: kept}}}", true},
		{"staged settings that fail an apply emptying them", "{staged-settings: {applyFailure: {messages: [A.1.Failed], " +
			"settings: emptied}}}", true},
		{"a failed apply leaving the settings otherwise", "{staged-settings: {applyFailure: {messages: [A.1], " +
			"settings: merged}}}", false},
		{"a failed apply of no message", "{staged-settings: {applyFailure: {messages: [], settings: kept}}}", false},
		{"a failed apply of settings applied at once", "{staged-settings: {applyOn: immediate, applyFailure: " +
			"{messages: [A.1], settings: kept}}}", false},
		{"a failed apply of a message not an id", "{staged-settings: {applyFailure: {messages: ['a b'], settings: kept}}}",
			false},
		{"a failed apply of a message twice", "{staged-settings: {applyFailure: {messages: [A.1, A.1], settings: kept}}}",
			false},
		{"a failed apply of 9 messages", "{staged-settings: {applyFailure: {messages: [A.1, A.2, A.3, A.4, A.5, A.6, " +
			"A.7, A.8, A.9], settings: kept}}}", false},
		{"certificate replacement of a certificate", "{certificate-replace: {certificate: /redfish/v1/C/1}}", true},
		{"certificate replacement of no certificate", "{certificate-replace: {}}", false},
		{"certificate replacement of a certificate at no path", "{certificate-replace: {certificate: C/1}}", false},
		{"stored settings by pointer", "{stored-settings: {pointers: [{pointer: /Oem/X, kind: boolean}]}}", true},
		{"stored settings of nothing", "{stored-settings: {}}", false},
		{"stored settings of another kind", "{stored-settings: {pointers: [{pointer: /X, kind: object}]}}", false},
		{"stored settings at an identity", "{stored-settings: {pointers: [{pointer: /Id, kind: string}]}}", false},
		{"stored settings at an annotation", "{stored-settings: {pointers: [{pointer: /Oem/@odata.type, kind: string}]}}",
			false},
		{"stored settings at a password", "{stored-settings: {pointers: [{pointer: /Password, kind: string}]}}", false},
		{"stored settings of an account", "{stored-settings: {resources: [/redfish/v1/AccountService/Accounts/1]}}", false},
		{"stored settings of a session", "{stored-settings: {resources: [/redfish/v1/SessionService/Sessions/1]}}", false},
		{"stored settings of 64 pointers", "{stored-settings: {pointers: " + pointersOf(64) + "}}", true},
		{"stored settings of 65 pointers", "{stored-settings: {pointers: " + pointersOf(65) + "}}", false},
		{"stored settings of 64 resources", "{stored-settings: {resources: " + strings.ReplaceAll(listOf(64), "v",
			"/redfish/v1/v") + "}}", true},
		{"stored settings of 65 resources", "{stored-settings: {resources: " + strings.ReplaceAll(listOf(65), "v",
			"/redfish/v1/v") + "}}", false},
		{"a post code of no init codes", "{" + strings.Replace(post, "init: [a]", "init: []", 1) + "}}", false},
		{"a post code of no off code", "{" + strings.Replace(post, "off: '0'", "off: ''", 1) + "}}", false},
		{"a post code of 64 init codes", "{" + strings.Replace(post, "init: [a]", "init: "+listOf(64), 1) + "}}", true},
		{"a post code of 65 init codes", "{" + strings.Replace(post, "init: [a]", "init: "+listOf(65), 1) + "}}", false},
		{"virtual media of no protocols", "{virtual-media: {protocols: []}}", false},
		{"virtual media of an eject rule not a boolean", "{virtual-media: {protocols: [HTTP], ejectKeepsImage: maybe}}",
			false},
		{"virtual media of every DMTF protocol, from a collection, the protocol optional", "{virtual-media: {protocols: " +
			"[CIFS, FTP, SFTP, HTTP, HTTPS, NFS, SCP, TFTP], collection: '{manager}/VirtualMedia', protocolOptional: true}}",
			true},
		{"virtual media of a protocol it has no URL rule for", "{virtual-media: {protocols: [OEM]}}", false},
		{"virtual media from a collection not a path", "{virtual-media: {protocols: [HTTP], collection: Media}}", false},
		{"network links of the system's interfaces", "{network-links: {}}", true},
		{"network links of a collection under the manager", "{network-links: {collection: '{manager}/Interfaces'}}", true},
		{"network links from a collection not a path", "{network-links: {collection: Interfaces}}", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fsys := tree(map[string]string{bmcSet: bmcWith(c.caps)})
			p, err := platform.Load(fsys, b1)
			if c.loads != (err == nil) {
				t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
			}
			if err != nil && (!errors.Is(err, platform.ErrMalformed) || strings.Contains(err.Error(), "Oem")) {
				t.Errorf("refused as %v, want malformed in fixed words", err)
			}
			if c.loads && c.caps != "{}" && p.Sets["bmc"].Capabilities.On() == nil {
				t.Error("loaded with no capability named")
			}
		})
	}
}

// entry is a log entry of the model, appended on a key's change.
const entry = "{on: [{key: host.power}], entryType: Event, severity: OK, message: m}"

// logOf is an event log of one log holding entries, with over in its model.
func logOf(entries, over string) string {
	return "{event-log: {logs: {sel: {service: '{system}/Log', capacity: 8, full: wrap" + over + ", entries: " + entries +
		"}}}}"
}

// entryWith is entry with its fields edited from from to to.
func entryWith(from, to string) string { return "{e: " + strings.Replace(entry, from, to, 1) + "}" }

// entriesOf is n entries of the model.
func entriesOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("e%d: %s", i, entry)
	}
	return "{" + strings.Join(vs, ", ") + "}"
}

// logsOf is an event log of n logs.
func logsOf(n int) string {
	vs := make([]string, n)
	for i := range vs {
		vs[i] = fmt.Sprintf("l%d: {service: /redfish/v1/L%d, capacity: 1, full: stop, entries: {e: %s}}", i, i, entry)
	}
	return "{event-log: {logs: {" + strings.Join(vs, ", ") + "}}}"
}

// The parameters of the event logs and the event service load in their forms and at each bound, and are refused one
// past a bound, in a word the model does not take, or with a trigger that is neither a key nor an event.
func TestEventParameters(t *testing.T) {
	sel := "event: {generator: '0x20', sensorType: Fan, sensorNumber: 255, eventType: 111, direction: deassert, " +
		"data: 'A0FF00'}"
	for _, c := range []struct {
		name, caps string
		loads      bool
	}{
		{"a log of every field", logOf(entryWith("severity: OK", "severity: Warning, messageId: A.1.0.B, messageArgs: "+
			"[x], "+sel), ", firmwareClears: true, type: '#LogEntry.v1_9_0.LogEntry'"), true},
		{"an entry on an event, one on a key's value, one on its going, and one on none", logOf("{a: {on: [{event: "+
			"controller-reset}], entryType: SEL, severity: Critical, message: m}, b: {on: [{key: host.power, to: 'on'}], "+
			"entryType: Oem, severity: OK, message: m}, c: {on: [{key: 'f:board.absent', gone: true}], entryType: Event, "+
			"severity: OK, message: m}, d: {entryType: Event, severity: OK, message: m}}", ""), true},
		{"a log of capacity 4096", strings.Replace(logOf(entriesOf(1), ""), "capacity: 8", "capacity: 4096", 1), true},
		{"a log of capacity 4097", strings.Replace(logOf(entriesOf(1), ""), "capacity: 8", "capacity: 4097", 1), false},
		{"a log of capacity 0", strings.Replace(logOf(entriesOf(1), ""), "capacity: 8", "capacity: 0", 1), false},
		{"a log neither wrapping nor stopping", strings.Replace(logOf(entriesOf(1), ""), "full: wrap", "full: grow", 1),
			false},
		{"a log not at a path", strings.Replace(logOf(entriesOf(1), ""), "'{system}/Log'", "Log", 1), false},
		{"a log of an entry type not a type", logOf(entriesOf(1), ", type: LogEntry"), false},
		{"8 logs", logsOf(8), true},
		{"9 logs", logsOf(9), false},
		{"a log of a capacity in octal", strings.Replace(logOf(entriesOf(1), ""), "capacity: 8", "capacity: 010", 1), false},
		{"two logs at one service", strings.Replace(logsOf(2), "/redfish/v1/L1", "/redfish/v1/L0", 1), false},
		{"a log of no entries", logOf("{}", ""), false},
		{"a log of 64 entries", logOf(entriesOf(64), ""), true},
		{"a log of 65 entries", logOf(entriesOf(65), ""), false},
		{"an entry of 8 triggers", logOf(entryWith("[{key: host.power}]", "["+strings.Repeat("{key: k}, ", 7)+
			"{key: k}]"), ""), true},
		{"an entry of 9 triggers", logOf(entryWith("[{key: host.power}]", "["+strings.Repeat("{key: k}, ", 8)+
			"{key: k}]"), ""), false},
		{"an entry of 8 message args", logOf(entryWith("message: m", "message: m, messageArgs: "+listOf(8)), ""), true},
		{"an entry of 9 message args", logOf(entryWith("message: m", "message: m, messageArgs: "+listOf(9)), ""), false},
		{"an entry of another type", logOf(entryWith("Event", "Alert"), ""), false},
		{"an entry of another severity", logOf(entryWith("OK", "Fine"), ""), false},
		{"an entry of no message", logOf(entryWith("message: m", "message: ''"), ""), false},
		{"an entry of a message id not well formed", logOf(entryWith("message: m", "message: m, messageId: 'a b'"), ""),
			false},
		{"a trigger of a key and an event", logOf(entryWith("{key: host.power}", "{key: host.power, event: "+
			"controller-reset}"), ""), false},
		{"a trigger of an event no controller has", logOf(entryWith("{key: host.power}", "{event: power-on}"), ""), false},
		{"a trigger of neither", logOf(entryWith("{key: host.power}", "{}"), ""), false},
		{"a trigger of a value and its going", logOf(entryWith("{key: host.power}", "{key: host.power, to: 'on', "+
			"gone: true}"), ""), false},
		{"an event of a sensor number past a byte", logOf(entryWith("message: m", "message: m, "+
			strings.Replace(sel, "255", "256", 1)), ""), false},
		{"an event of another direction", logOf(entryWith("message: m", "message: m, "+
			strings.Replace(sel, "deassert", "sideways", 1)), ""), false},
		{"an event of data not one to three bytes in hex", logOf(entryWith("message: m", "message: m, "+
			strings.Replace(sel, "A0FF00", "A0FF0011", 1)), ""), false},
		{"an event service at its bounds", "{event-service: {subscriptions: 64, streams: 16, timeout: 5m}}", true},
		{"an event service of 65 subscriptions", "{event-service: {subscriptions: 65, streams: 1, timeout: 1s}}", false},
		{"an event service of no subscription", "{event-service: {subscriptions: 0, streams: 1, timeout: 1s}}", false},
		{"an event service of 17 streams", "{event-service: {subscriptions: 1, streams: 17, timeout: 1s}}", false},
		{"an event service of no stream", "{event-service: {subscriptions: 1, streams: 0, timeout: 1s}}", false},
		{"an event service of a timeout past 5m", "{event-service: {subscriptions: 1, streams: 1, timeout: 5m1s}}", false},
		{"an event service of no timeout", "{event-service: {subscriptions: 1, streams: 1}}", false},
		{"an event service at a path of its own", "{event-service: {service: '{manager}/Events', subscriptions: 1, " +
			"streams: 1, timeout: 1s}}", true},
		{"an event service not at a path", "{event-service: {service: Events, subscriptions: 1, streams: 1, timeout: 1s}}",
			false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(c.caps)}), b1)
			if c.loads != (err == nil) {
				t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
			}
			if err != nil && !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("refused as %v, want malformed", err)
			}
			if c.loads && p.Sets["bmc"].Capabilities.On() == nil {
				t.Error("loaded with no capability named")
			}
		})
	}
}

func TestMachineActs(t *testing.T) {
	t.Run("a set states forms bounded, each once, of a reset act", func(t *testing.T) {
		const (
			action   = "{path: '{system}/Actions/Oem/V.Reset', pointer: /ResetType, value: Cycle, act: ac-cycle}"
			property = "{path: '{system}', pointer: /Oem/V/Mains, value: Cycle, act: ac-cycle}"
		)
		with := func(acts ...string) string { return "{machine-acts: {acts: [" + strings.Join(acts, ", ") + "]}}" }
		by := func(form, method string) string { return strings.TrimSuffix(form, "}") + ", method: " + method + "}" }
		many := func(n int) []string {
			var out []string
			for i := range n {
				out = append(out, strings.Replace(action, "Cycle", fmt.Sprint("C", i), 1))
			}
			return out
		}
		for _, c := range []struct {
			name, caps string
			loads      bool
		}{
			{"an action and a property write", with(action, property), true},
			{"two values of one action, each its act", with(action, strings.Replace(action, "Cycle, act: ac-cycle",
				"Off, act: off", 1)), true},
			{"a reset type doing an AC cycle", "{reset: {acts: {FullPowerCycle: ac-cycle}}}", true},
			{"an action taken by PATCH, and a resource by POST", with(by(action, "PATCH"),
				by(property, "POST")), true},
			{"one form by each method", with(action, by(action, "PATCH")), true},
			{"a method neither POST nor PATCH", with(by(action, "GET")), false},
			{"one form with its method stated and implied", with(action, by(action, "POST")),
				false},
			{"no form", with(), false},
			{"one form given twice", with(action, strings.Replace(action, "ac-cycle", "dc-cycle", 1)), false},
			{"an act no reset does", with(strings.Replace(action, "ac-cycle", "reseat", 1)), false},
			{"a path that is no resource's", with(strings.Replace(action, "'{system}", "'/elsewhere", 1)), false},
			{"a pointer that is none", with(strings.Replace(action, "/ResetType", "ResetType", 1)), false},
			{"a pointer at an annotation", with(strings.Replace(action, "/ResetType", "/ResetType@Redfish.X", 1)), false},
			{"no value", with(strings.Replace(action, "value: Cycle", "value: ''", 1)), false},
			{"no act", with(strings.Replace(action, ", act: ac-cycle", "", 1)), false},
			{"past the bound of forms", with(many(65)...), false},
			{"at the bound of forms", with(many(64)...), true},
		} {
			t.Run(c.name, func(t *testing.T) {
				p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith(c.caps)}), b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil && !errors.Is(err, platform.ErrMalformed) {
					t.Errorf("refused as %v, want malformed", err)
				}
				if err == nil && strings.Contains(c.caps, "machine-acts") &&
					len(p.Sets["bmc"].Capabilities.MachineActs.Acts) != strings.Count(c.caps, "path:") {
					t.Errorf("read %+v, want every form", p.Sets["bmc"].Capabilities.MachineActs)
				}
			})
		}
	})
}

// A set naming any one capability alone loads, and that one is what is on; the table holds a row for each capability.
func TestEveryCapabilityLoadsAlone(t *testing.T) {
	alone := map[string]string{"reset": "{}", "boot-override": "{}", "boot-order": "{}", "staged-settings": "{}",
		"mirrored-boot-order": "{resource: '{system}/Oem/Order', pointer: /Order}",
		"stored-settings":     "{pointers: [{pointer: /X, kind: boolean}]}",
		"post-code":           "{resource: '{manager}/Post', pointer: /Code, off: '0', init: [a]}",
		"virtual-media":       "{protocols: [HTTP]}", "network-links": "{}", "password-keeps-sessions": "{}",
		"reset-keeps-sessions": "{}",
		"desync":               "{effects: [{effect: power-on, outcome: dropped}]}",
		"surface-life":         "{redfish: {restart: 1s}}",
		"load":                 "{silent: {when: {connections: 1}}}",
		"firmware-update":      "{}",
		"attestation":          "{parts: [{part: gpu1, integrity: /redfish/v1/ComponentIntegrity/G1}]}",
		"event-log":            "{logs: {sel: {service: '{system}/Log', capacity: 1, full: stop, entries: {e: " + entry + "}}}}",
		"event-service":        "{subscriptions: 1, streams: 1, timeout: 1s}",
		"certificate-replace":  "{certificate: '{manager}/NetworkProtocol/HTTPS/Certificates/1'}",
		"machine-acts":         "{acts: [{path: '{system}/Actions/Oem/V.Reset', pointer: /ResetType, value: X, act: ac-cycle}]}"}
	if len(alone) != len(platform.CapabilityNames()) {
		t.Fatalf("%d rows for %d capabilities", len(alone), len(platform.CapabilityNames()))
	}
	for _, name := range platform.CapabilityNames() {
		t.Run(name, func(t *testing.T) {
			fsys := tree(map[string]string{bmcSet: bmcWith("{" + name + ": " + alone[name] + "}")})
			p, err := platform.Load(fsys, b1)
			if err != nil {
				t.Fatalf("Load = %v", err)
			}
			if on := p.Sets["bmc"].Capabilities.On(); !slices.Equal(on, []string{name}) {
				t.Errorf("on = %v; want %s alone", on, name)
			}
		})
	}
}

// A host's timings load as stated, each within a day, for a computer the hardware has; a controller's boot alike.
func TestHostTimings(t *testing.T) {
	hosts := "hosts:\n  host: {post: [{state: A, for: 2s}, {state: B, for: 24h}], complete: C, shutdownTime: 3s, powerTime: 4s}\n"
	day := "hosts:\n  host: {post: [{state: A, for: 24h}], complete: C, shutdownTime: 24h, powerTime: 24h}\n"
	p := load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + day}), b1)
	if h := p.Hardware.Hosts["host"]; *h.PowerTime != 24*time.Hour || *h.ShutdownTime != 24*time.Hour {
		t.Errorf("a host of timings of a day loads %+v", p.Hardware.Hosts["host"])
	}
	p = load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + strings.Replace(hosts, "complete: C",
		"complete: C, noBoot: D, settings: {part: bios, firmware: fw, kept: true}", 1)}), b1)
	h := p.Hardware.Hosts["host"]
	if len(h.Post) != 2 || h.Post[1] != (platform.PostStep{State: "B", For: 24 * time.Hour}) || h.Complete != "C" ||
		h.NoBoot != "D" || *h.Settings != (platform.HostSettings{Part: "bios", Firmware: "fw", Kept: true}) ||
		*h.ShutdownTime != 3*time.Second || *h.PowerTime != 4*time.Second {
		t.Errorf("host %+v, want it as stated", h)
	}
	sixtyFour := strings.Replace(hosts, "[{state: A, for: 2s}, {state: B, for: 24h}]", posts(64), 1)
	if p := load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + sixtyFour}), b1); len(
		p.Hardware.Hosts["host"].Post) != 64 {
		t.Errorf("a POST of 64 states loads %d", len(p.Hardware.Hosts["host"].Post))
	}
	if h.ConsolePort != "" {
		t.Errorf("a host that states no console port loads %q", h.ConsolePort)
	}
	for _, port := range []string{"ttyS0", "ttyS1"} {
		at := strings.Replace(hosts, "complete: C", "complete: C, consolePort: "+port, 1)
		p := load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + at}), b1)
		if got := p.Hardware.Hosts["host"].ConsolePort; got != port {
			t.Errorf("a console on %s loads %q", port, got)
		}
	}
	unstated := strings.Replace(hosts, "shutdownTime: 3s", "shutdownTime: ", 1)
	unset := tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + unstated})
	if h := load(t, unset, b1).Hardware.Hosts["host"]; h.ShutdownTime != nil {
		t.Errorf("a shutdown left empty loads %v, want none", *h.ShutdownTime)
	}
	boot := with("hardware.yaml", "power: host, flash", "power: host, boot: 24h, flash")
	if p := load(t, tree(map[string]string{"hardware.yaml": boot}), b1); *p.Hardware.Wiring["bmc"].Boot != 24*time.Hour {
		t.Errorf("controller boot %v, want a day", *p.Hardware.Wiring["bmc"].Boot)
	}
	for _, c := range []struct {
		name, edit string
		want       error
	}{
		{"a host of no computer", strings.Replace(hosts, "  host:", "  gpu1:", 1), platform.ErrReference},
		{"a POST state held too long", strings.Replace(hosts, "24h", "24h1s", 1), platform.ErrMalformed},
		{"a POST state named twice", strings.Replace(hosts, "state: B", "state: A", 1), platform.ErrMalformed},
		{"a POST state of the boot complete", strings.Replace(hosts, "state: B", "state: C", 1), platform.ErrMalformed},
		{"a POST state unnamed", strings.Replace(hosts, "state: B", "state: ''", 1), platform.ErrMalformed},
		{"the old key shutdown", strings.Replace(hosts, "shutdownTime: 3s", "shutdown: 3s", 1), platform.ErrMalformed},
		{"the old key power", strings.Replace(hosts, "powerTime: 4s", "power: 4s", 1), platform.ErrMalformed},
		{"a shutdown of none", strings.Replace(hosts, "shutdownTime: 3s", "shutdownTime: 0s", 1), platform.ErrMalformed},
		{"a power delay of none", strings.Replace(hosts, "powerTime: 4s", "powerTime: 0s", 1), platform.ErrMalformed},
		{"a host that completes at nothing", strings.Replace(hosts, "complete: C", "complete: ''", 1), platform.ErrMalformed},
		{"a no-boot state of nothing", strings.Replace(hosts, "complete: C", "complete: C, noBoot: ''", 1),
			platform.ErrMalformed},
		{"a no-boot state of the POST", strings.Replace(hosts, "complete: C", "complete: C, noBoot: B", 1),
			platform.ErrMalformed},
		{"settings held by no part", strings.Replace(hosts, "complete: C",
			"complete: C, settings: {part: nic, firmware: fw}", 1), platform.ErrReference},
		{"settings held by a part with no firmware", strings.Replace(hosts, "complete: C",
			"complete: C, settings: {part: baseboard, firmware: fw}", 1), platform.ErrReference},
		{"settings held by a firmware the part lacks", strings.Replace(hosts, "complete: C",
			"complete: C, settings: {part: bios, firmware: me}", 1), platform.ErrReference},
		{"settings held by a part and no firmware", strings.Replace(hosts, "complete: C",
			"complete: C, settings: {part: bios}", 1), platform.ErrReference},
		{"a no-boot state of the boot complete", strings.Replace(hosts, "complete: C", "complete: C, noBoot: C", 1),
			platform.ErrMalformed},
		{"a console on a third port", strings.Replace(hosts, "complete: C", "complete: C, consolePort: ttyS2", 1),
			platform.ErrMalformed},
		{"a console on a device's path", strings.Replace(hosts, "complete: C", "complete: C, consolePort: /dev/ttyS1", 1),
			platform.ErrMalformed},
		{"a console on nothing", strings.Replace(hosts, "complete: C", "complete: C, consolePort: ''", 1),
			platform.ErrMalformed},
		{"a negative shutdown", strings.Replace(hosts, "shutdownTime: 3s", "shutdownTime: -1s", 1), platform.ErrMalformed},
		{"a power delay past a day", strings.Replace(hosts, "powerTime: 4s", "powerTime: 24h1s", 1), platform.ErrMalformed},
		{"65 POST states", strings.Replace(hosts, "[{state: A, for: 2s}, {state: B, for: 24h}]", posts(65), 1),
			platform.ErrMalformed},
	} {
		_, err := platform.Load(tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + c.edit}), b1)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: Load = %v, want %v", c.name, err, c.want)
		}
	}
	none := with("hardware.yaml", "power: host, flash", "power: host, boot: 0s, flash")
	if _, err := platform.Load(tree(map[string]string{"hardware.yaml": none}), b1); !errors.Is(err, platform.ErrMalformed) {
		t.Errorf("a controller boot of none: Load = %v, want refused", err)
	}
	long := with("hardware.yaml", "power: host, flash", "power: host, boot: 24h1s, flash")
	if _, err := platform.Load(tree(map[string]string{"hardware.yaml": long}), b1); !errors.Is(err, platform.ErrMalformed) {
		t.Errorf("a controller boot over a day: Load = %v, want refused", err)
	}
}
