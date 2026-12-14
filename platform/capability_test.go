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
		{"an enablement of 512 bytes", "{boot-override: {enablements: [" + long + "]}}", true},
		{"an enablement of 513 bytes", "{boot-override: {enablements: [x" + long + "]}}", false},
		{"a boot order with a parameter", "{boot-order: {at: x}}", false},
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

// A set naming any one capability alone loads, and that one is what is on; the table holds a row for each capability.
func TestEveryCapabilityLoadsAlone(t *testing.T) {
	alone := map[string]string{"reset": "{}", "boot-override": "{}", "boot-order": "{}", "staged-settings": "{}",
		"mirrored-boot-order": "{resource: '{system}/Oem/Order', pointer: /Order}",
		"stored-settings":     "{pointers: [{pointer: /X, kind: boolean}]}",
		"post-code":           "{resource: '{manager}/Post', pointer: /Code, off: '0', init: [a]}",
		"virtual-media":       "{protocols: [HTTP]}", "password-keeps-sessions": "{}",
		"desync":          "{effects: [{effect: power-on, outcome: dropped}]}",
		"surface-life":    "{redfish: {restart: 1s}}",
		"firmware-update": "{}"}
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
	p = load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + hosts}), b1)
	h := p.Hardware.Hosts["host"]
	if len(h.Post) != 2 || h.Post[1] != (platform.PostStep{State: "B", For: 24 * time.Hour}) || h.Complete != "C" ||
		*h.ShutdownTime != 3*time.Second || *h.PowerTime != 4*time.Second {
		t.Errorf("host %+v, want it as stated", h)
	}
	sixtyFour := strings.Replace(hosts, "[{state: A, for: 2s}, {state: B, for: 24h}]", posts(64), 1)
	if p := load(t, tree(map[string]string{"hardware.yaml": base["hardware.yaml"] + sixtyFour}), b1); len(
		p.Hardware.Hosts["host"].Post) != 64 {
		t.Errorf("a POST of 64 states loads %d", len(p.Hardware.Hosts["host"].Post))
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
