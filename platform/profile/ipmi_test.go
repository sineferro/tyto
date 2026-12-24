// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/platform/profile"
)

// ipmiWhole states every IPMI key, each apart from its default.
const ipmiWhole = "{authentication: {value: {authTypes: [none, md2, md5, password, oem], login: [anonymous, null-names, " +
	"other-names, user-level-auth-off, per-message-auth-off], legacySessions: false}, from: manual}, " +
	"cipherSuites: {value: [{id: 17, limit: operator}, {id: 0x03}], from: manual}, " +
	"sessions: {cap: {value: 63, from: manual}, timeout: {value: 24h, from: manual}}, " +
	"statuses: {noSuite: {value: 0x12, from: manual}, integrity: {value: 255, from: manual}}, " +
	"codes: {unserved: {value: 0xd5, from: manual}, samePassword: {value: 0xce, from: manual}, " +
	"noDevice: {value: 0xd3, from: manual}}, fruRead: {value: 24, from: manual}, " +
	"selAddsDropped: {value: true, from: manual}, selReadsWhole: {value: true, from: manual}, " +
	"solNotices: {value: true, from: manual}, " +
	"commandLevels: {value: [{netFn: 0, command: 0, level: callback}, {netFn: 0x06, command: 0x3d, level: oem}, " +
	"{netFn: 0x3e, command: 0x38, level: user}], from: manual}, " +
	"users: {value: split, from: manual}, " +
	"roles: {ReadOnly: {value: none, from: manual}, Operator: null, Auditor: {value: callback, from: manual}}, " +
	"hideUsers: {value: true, from: manual}, lockout: {value: true, from: manual}, " +
	"suiteLimits: {value: true, from: manual}, badPasswords: {value: true, from: manual}, " +
	"device: {value: {id: 0x21, revision: 3, support: [sensors, sel, chassis], manufacturer: 0x0a0b0c, " +
	"product: 0x1234, auxiliary: [1, 2, 3, 0xff]}, from: manual}, " +
	"version: {value: '^v(?P<minor>[0-9]+)[.](?P<major>[0-9]+)$', from: manual}, " +
	"warmReset: {value: controller-reset, from: manual}, bootFlagsExpire: {value: true, from: manual}, " +
	"unservedBootOptions: {value: [0, 4], from: manual}, " +
	"invalidSensor: {value: {unavailable: true, raw: 0x7f}, from: manual}}"

func withIPMI(keys string) string { return head + "defaults: {ipmi: " + keys + "}\n" }

// ipmiRefusals are IPMI keys a family is refused for: the place named, within the profile's ipmi, and the words.
var ipmiRefusals = []struct{ name, keys, at, said string }{
	{"IPMI 1.5 sessions", "{authentication: {value: {legacySessions: true}, from: manual}}",
		"/authentication/value/legacySessions", "IPMI 1.5 sessions, which tyto does not serve"},
	{"device SDRs", "{device: {value: {sdrs: true}, from: manual}}", "/device/value/sdrs",
		"device SDRs, which tyto does not serve"},
	{"an invalid sensor of a code and more", "{invalidSensor: {value: {code: 0xcb, scanning: true}, from: manual}}",
		"/invalidSensor/value", "a completion code beside a reading, which it stands in place of"},
	{"a FRU read of nothing", "{fruRead: {value: 0, from: manual}}", "/fruRead/value", "a read outside 1 to 246 bytes"},
	{"a FRU read past an answer", "{fruRead: {value: 247, from: manual}}", "/fruRead/value", "a read outside 1 to 246 bytes"},
	{"an invalid sensor of null", "{invalidSensor: ~}", "/invalidSensor", "a null where IPMI needs a value"},
	{"an authentication type twice", "{authentication: {value: {authTypes: [md5, none, md5]}, from: manual}}",
		"/authentication/value/authTypes/2", "an item given twice"},
	{"a login status twice", "{authentication: {value: {login: [null-names, null-names]}, from: manual}}",
		"/authentication/value/login/1", "an item given twice"},
	{"a null among the authentication types", "{authentication: {value: {authTypes: [~]}, from: manual}}",
		"/authentication", "a null within a value"},
	{"a suite of RC4", "{cipherSuites: {value: [{id: 3}, {id: 4}], from: manual}}", "/cipherSuites/value/1/id",
		"a cipher suite that tyto does not serve"},
	{"a suite with no id", "{cipherSuites: {value: [{limit: user}], from: manual}}", "/cipherSuites/value/0/id",
		"a cipher suite without its id"},
	{"a suite twice", "{cipherSuites: {value: [{id: 3}, {id: 3, limit: user}], from: manual}}", "/cipherSuites/value/1/id",
		"an item given twice"},
	{"a suite at no level", "{cipherSuites: {value: [{id: 3, limit: none}], from: manual}}", "/cipherSuites/value/0/limit",
		"a level no session has"},
	{"no suites", "{cipherSuites: {value: [], from: manual}}", "/cipherSuites/value", "an empty list"},
	{"a session cap of none", "{sessions: {cap: {value: 0, from: manual}}}", "/sessions/cap/value",
		"a session cap outside 1 to 63"},
	{"a session cap past what IPMI counts", "{sessions: {cap: {value: 64, from: manual}}}", "/sessions/cap/value",
		"a session cap outside 1 to 63"},
	{"a timeout of zero", "{sessions: {timeout: {value: 0s, from: manual}}}", "/sessions/timeout/value",
		"a duration not over zero and at most a day"},
	{"a timeout past a day", "{sessions: {timeout: {value: 25h, from: manual}}}", "/sessions/timeout/value",
		"a duration not over zero and at most a day"},
	{"a command with no function", "{commandLevels: {value: [{command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0", "a command without its netFn, its command or its level"},
	{"a command with no number", "{commandLevels: {value: [{netFn: 6, level: user}], from: manual}}",
		"/commandLevels/value/0", "a command without its netFn, its command or its level"},
	{"a command with no level", "{commandLevels: {value: [{netFn: 6, command: 1}], from: manual}}",
		"/commandLevels/value/0", "a command without its netFn, its command or its level"},
	{"a command at no level", "{commandLevels: {value: [{netFn: 6, command: 1, level: none}], from: manual}}",
		"/commandLevels/value/0/level", "a level no session has"},
	{"a response", "{commandLevels: {value: [{netFn: 7, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a network function that no request has"},
	{"a function over six bits", "{commandLevels: {value: [{netFn: 0x40, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a network function that no request has"},
	{"a command of a group extension", "{commandLevels: {value: [{netFn: 0x2c, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a command that its netFn and its number do not name whole"},
	{"a command of an OEM group", "{commandLevels: {value: [{netFn: 0x2e, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a command that its netFn and its number do not name whole"},
	{"a response of a group extension", "{commandLevels: {value: [{netFn: 0x2d, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a network function that no request has"},
	{"a response of an OEM group", "{commandLevels: {value: [{netFn: 0x2f, command: 1, level: user}], from: manual}}",
		"/commandLevels/value/0/netFn", "a network function that no request has"},
	{"a command every login starts with", "{commandLevels: {value: [{netFn: 6, command: 0x38, level: user}], from: manual}}",
		"/commandLevels/value/0", "a level for a command asked before there is a session"},
	{"the other command a login starts with",
		"{commandLevels: {value: [{netFn: 6, command: 0x54, level: user}], from: manual}}",
		"/commandLevels/value/0", "a level for a command asked before there is a session"},
	{"a command twice", "{commandLevels: {value: [{netFn: 6, command: 1, level: user}, {netFn: 6, command: 2, level: user}, " +
		"{netFn: 6, command: 1, level: oem}], from: manual}}", "/commandLevels/value/2", "an item given twice"},
	{"no boot options", "{unservedBootOptions: {value: [], from: manual}}", "/unservedBootOptions/value", "an empty list"},
	{"a boot option twice", "{unservedBootOptions: {value: [3, 5, 3], from: manual}}", "/unservedBootOptions/value/2",
		"an item given twice"},
	{"a boot option there is not", "{unservedBootOptions: {value: [3, 1], from: manual}}", "/unservedBootOptions/value/1",
		"a boot option that tyto does not serve"},
	{"no command levels", "{commandLevels: {value: [], from: manual}}", "/commandLevels/value", "an empty list"},
	{"a role of no name", "{roles: {'': {value: user, from: manual}}}", "/roles",
		"a role whose name is not printable text of 1 to 64 bytes"},
	{"a role with a control character", `{roles: {"zq9\u0007": {value: user, from: manual}}}`, "/roles",
		"a role whose name is not printable text of 1 to 64 bytes"},
	{"a role not in ASCII", `{roles: {"zq9\u00e9": {value: user, from: manual}}}`, "/roles",
		"a role whose name is not printable text of 1 to 64 bytes"},
	{"a role over 64 bytes", "{roles: {" + strings.Repeat("r", 65) + ": {value: user, from: manual}}}", "/roles",
		"a role whose name is not printable text of 1 to 64 bytes"},
	{"a role at a null", "{roles: {zq9: {value: ~, from: manual}}}", "/roles", "a null within a value"},
	{"a switch at a null", "{hideUsers: {value: ~, from: manual}}", "/hideUsers", "a null within a value"},
	{"users at a null", "{users: {value: ~, from: manual}}", "/users", "a null within a value"},
	{"a device revision past its bits", "{device: {value: {revision: 16}, from: manual}}", "/device/value/revision",
		"a device revision over 15"},
	{"a manufacturer past its bits", "{device: {value: {manufacturer: 0x100000}, from: manual}}",
		"/device/value/manufacturer", "a manufacturer of over 20 bits"},
	{"support twice", "{device: {value: {support: [sel, fru, sel]}, from: manual}}", "/device/value/support/2",
		"an item given twice"},
	{"three auxiliary bytes", "{device: {value: {auxiliary: [1, 2, 3]}, from: manual}}", "/device/value/auxiliary",
		"auxiliary bytes that are not four"},
	{"no auxiliary bytes", "{device: {value: {auxiliary: []}, from: manual}}", "/device/value/auxiliary",
		"auxiliary bytes that are not four"},
	{"a null among the support", "{device: {value: {support: [~]}, from: manual}}", "/device", "a null within a value"},
	{"a null for the device", "{device: ~}", "/device", "a null where IPMI needs a value"},
	{"a null for the version", "{version: ~}", "/version", "a null where IPMI needs a value"},
	{"a version form that is none", "{version: {value: '(?P<major>[0-9]', from: manual}}", "/version/value",
		"a pattern this build cannot read, or over 1 KiB"},
	{"a version form too long", "{version: {value: '(?P<major>1)(?P<minor>2)" + strings.Repeat("x", 1024) +
		"', from: manual}}", "/version/value", "a pattern this build cannot read, or over 1 KiB"},
	{"a version form with no minor", "{version: {value: '(?P<major>[0-9]+)', from: manual}}", "/version/value",
		"a pattern whose named groups are not major and minor, each once"},
	{"a version form of more", "{version: {value: '(?P<major>1)(?P<minor>2)(?P<patch>3)', from: manual}}", "/version/value",
		"a pattern whose named groups are not major and minor, each once"},
	{"a version form of another", "{version: {value: '(?P<major>1)(?P<patch>2)', from: manual}}", "/version/value",
		"a pattern whose named groups are not major and minor, each once"},
	{"a null for the users", "{users: ~}", "/users", "a null where IPMI needs a value"},
	{"a null for IPMI whole", "~", "", "a null where IPMI needs a value"},
	{"a null for a group", "{sessions: ~}", "/sessions/cap", "a null where IPMI needs a value"},
	{"a null for a value", "{statuses: {disabled: ~}}", "/statuses/disabled", "a null where IPMI needs a value"},
	{"a code in octal", "{codes: {level: {value: 010, from: manual}}}", "/codes/level/value", misread},
	{"a code below zero", "{codes: {field: {value: -1, from: manual}}}", "/codes/field/value", misread},
	{"a suite in octal", "{cipherSuites: {value: [{id: 3}, {id: 021}], from: manual}}", "/cipherSuites/value/1/id", misread},
	{"a session cap in octal", "{sessions: {cap: {value: 010, from: manual}}}", "/sessions/cap/value", misread},
	{"a command in octal", "{commandLevels: {value: [{netFn: 6, command: 010, level: user}], from: manual}}",
		"/commandLevels/value/0/command", misread},
	{"a manufacturer in octal", "{device: {value: {manufacturer: 010}, from: manual}}", "/device/value/manufacturer", misread},
	{"an auxiliary byte in octal", "{device: {value: {auxiliary: [1, 2, 3, 010]}, from: manual}}",
		"/device/value/auxiliary/3", misread},
	{"a boot option in octal", "{unservedBootOptions: {value: [03], from: manual}}", "/unservedBootOptions/value/0", misread},
	{"a raw value in octal", "{invalidSensor: {value: {raw: 010}, from: manual}}", "/invalidSensor/value/raw", misread},
	{"a read in octal", "{fruRead: {value: 010, from: manual}}", "/fruRead/value", misread},
}

func TestIPMIRefusals(t *testing.T) {
	for _, c := range ipmiRefusals {
		t.Run(c.name, func(t *testing.T) {
			_, err := famOf(withIPMI(c.keys))
			refusedAs(t, err, valid("/defaults/ipmi"+c.at+": "+c.said))
			_, err = famOf(keyedFam + "images: [{line: g, channel: c, version: l}, {line: g1, channel: c, version: l, profile: " +
				"{ipmi: " + c.keys + "}}]\n")
			refusedAs(t, err, valid("/images/1/profile/ipmi"+c.at+": "+c.said))
		})
	}
	// A status or a code of zero says that nothing is wrong.
	for group, names := range map[string][]string{
		"statuses": {"noSuite", "noResources", "noSuchLevel", "unknownUser", "disabled", "nameLength", "levelRefused",
			"integrity"},
		"codes": {"unserved", "level", "length", "field", "busy", "state", "range", "absent"}} {
		for _, name := range names {
			_, err := famOf(withIPMI("{" + group + ": {" + name + ": {value: 0x00, from: manual}}}"))
			refusedAs(t, err, valid("/defaults/ipmi/"+group+"/"+name+
				"/value: a refusal of code zero, which says that all is well"))
		}
	}
	for _, same := range []string{"", "codes: {samePassword: {value: 0, from: manual}}"} {
		got := loads(t, withIPMI("{"+same+"}")).Defaults["fam"]
		if c := got.IPMI.Codes.SamePassword; c.V != 0 || (c.From == profile.Manual) != (same != "") {
			t.Errorf("{%s}: the code of the same password is %+v, want zero", same, c)
		}
		if !slices.ContainsFunc(got.Sourced(profile.Scope{IPMI: true}), func(s profile.Sourced) bool {
			return s.Name == "IPMI code of the password a user has" && s.Value == "0x00"
		}) {
			t.Errorf("{%s}: the code of the same password is not listed as zero", same)
		}
	}
	for _, c := range []struct{ name, keys, said string }{
		{"a key there is not", "{sol: {}}", "has an unknown field"},
		{"a key there is not, within a value", "{cipherSuites: {value: [{id: 3, level: user}], from: manual}}",
			"has an unknown field"},
		{"a key twice", "{hideUsers: {value: true, from: manual}, hideUsers: {value: true, from: manual}}", "has a key twice"},
		{"a suite past a byte", "{cipherSuites: {value: [{id: 256}], from: manual}}", "has a value of the wrong type"},
		{"a level there is not", "{roles: {Operator: {value: root, from: manual}}}", "has a value of the wrong type"},
		{"a level by its number", "{roles: {Operator: {value: 3, from: manual}}}", "has a value of the wrong type"},
		{"an authentication type there is not", "{authentication: {value: {authTypes: [sha1]}, from: manual}}",
			"has a value of the wrong type"},
		{"a warm reset there is not", "{warmReset: {value: host-reset, from: manual}}", "has a value of the wrong type"},
		{"support there is not", "{device: {value: {support: [sol]}, from: manual}}", "has a value of the wrong type"},
		{"a product past its bits", "{device: {value: {product: 65536}, from: manual}}", "has a value of the wrong type"},
		{"users that are neither", "{users: {value: both, from: manual}}", "has a value of the wrong type"},
		{"users by their number", "{users: {value: 2, from: manual}}", "has a value of the wrong type"},
		{"a login status there is not", "{authentication: {value: {login: [guest]}, from: manual}}",
			"has a value of the wrong type"},
		{"a value without its source", "{lockout: {value: true}}", valid("a value without its source")},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := famOf(withIPMI(c.keys))
			refusedAs(t, err, c.said)
		})
	}
}

func TestIPMIRead(t *testing.T) {
	i := loads(t, withIPMI(ipmiWhole)).Defaults["fam"].IPMI
	caps, suites, levels := i.Authentication.V, i.CipherSuites.V, i.CommandLevels.V
	if !slices.Equal(caps.AuthTypes, []profile.AuthType{0, 1, 2, 4, 5}) || !slices.Equal(caps.Login,
		[]profile.LoginStatus{0, 1, 2, 3, 4}) || caps.LegacySessions {
		t.Errorf("capabilities %+v", caps)
	}
	if len(suites) != 2 || *suites[0].ID != 17 || suites[0].Limit != profile.Operator || *suites[1].ID != 3 ||
		suites[1].Limit != 0 {
		t.Errorf("suites %+v", suites)
	}
	if i.Sessions.Cap.V != 63 || i.Sessions.Timeout.V != 24*time.Hour || i.Statuses.NoSuite.V != 0x12 ||
		i.Statuses.Integrity.V != 255 || i.Statuses.Disabled.From != profile.Provisional || i.Codes.Unserved.V != 0xd5 ||
		i.Codes.SamePassword.V != 0xce || i.Codes.NoDevice.V != 0xd3 || i.FRURead.V != 24 {
		t.Errorf("sessions %+v, statuses %+v, codes %+v", i.Sessions, i.Statuses, i.Codes)
	}
	if len(levels) != 3 || *levels[1].NetFn != 6 || *levels[1].Command != 0x3d || levels[1].Level != profile.OEM {
		t.Errorf("command levels %+v", levels)
	}
	if !i.HideUsers.V || !i.Lockout.V || i.Lockout.From != profile.Manual {
		t.Errorf("hidden users %+v, lockout %+v", i.HideUsers, i.Lockout)
	}
	if i.Users.V != profile.Split || i.Users.From != profile.Manual {
		t.Errorf("users %+v", i.Users)
	}
	if d := i.Device.V; d.ID != 0x21 || d.Revision != 3 ||
		!slices.Equal(d.Support, []profile.DeviceSupport{profile.SensorDevice, profile.SELDevice, profile.ChassisDevice}) ||
		d.Manufacturer != 0x0a0b0c || d.Product != 0x1234 || !slices.Equal(d.Auxiliary, []uint8{1, 2, 3, 0xff}) {
		t.Errorf("device %+v", d)
	}
	if got, _ := i.Versions()("v7.12"); got != (ipmi.Revision{Major: 12, Minor: 7}) || i.WarmReset.V != profile.ResetsController {
		t.Errorf("v7.12 is %+v, warm reset %v", got, i.WarmReset)
	}
	if v := i.InvalidSensor.V; v != (profile.IPMIInvalidSensor{Unavailable: true, Raw: 0x7f}) {
		t.Errorf("invalid sensor %+v", v)
	}
	longest := strings.Repeat("r", 64)
	l := loads(t, withIPMI("{roles: {"+longest+": {value: operator, from: manual}}}")).Defaults["fam"].IPMI
	if got := l.Roles[longest].V; got != profile.Operator {
		t.Errorf("a role of 64 bytes has level %d", got)
	}
	for role, want := range map[string]ipmi.Privilege{"Administrator": ipmi.PrivilegeAdministrator, "Operator": 0,
		"ReadOnly": 0, "Auditor": ipmi.PrivilegeCallback, "Nobody": 0} {
		if got := i.Roles[role].V.Privilege(); got != want {
			t.Errorf("a %s may have level %d, want %d", role, got, want)
		}
	}
}

// A family may take away the command levels of its defaults, which the baseline has none of.
func TestIPMICommandLevelsTakenAway(t *testing.T) {
	table := loads(t, keyedFam+
		"defaults: {ipmi: {commandLevels: {value: [{netFn: 6, command: 1, level: user}], from: manual}}}\n"+
		"images: [{line: g, channel: c, version: l, profile: {ipmi: {commandLevels: ~}}}]\n")
	if n := len(table.Defaults["fam"].IPMI.CommandLevels.V); n != 1 {
		t.Errorf("the defaults have %d command levels, want 1", n)
	}
	for k, p := range table.Images {
		if p.IPMI.CommandLevels.From != "" {
			t.Errorf("%v keeps the command levels %+v", k, p.IPMI.CommandLevels)
		}
	}
}

// The baseline gives each default as its own, so that a node that serves IPMI lists it.
func TestIPMIBaseline(t *testing.T) {
	i := loads(t, head).Defaults["fam"].IPMI
	for role, want := range map[string]ipmi.Privilege{"Administrator": ipmi.PrivilegeAdministrator,
		"Operator": ipmi.PrivilegeOperator, "ReadOnly": ipmi.PrivilegeUser} {
		if got := i.Roles[role].V.Privilege(); got != want {
			t.Errorf("a %s may have level %d, want %d", role, got, want)
		}
	}
	if d := i.Device.V; !reflect.DeepEqual(d, profile.IPMIDevice{}) {
		t.Errorf("device %+v, want one of no number, maker or product that leaves its support to what is served", d)
	}
	if v := i.InvalidSensor.V; v != (profile.IPMIInvalidSensor{Unavailable: true, Scanning: true}) {
		t.Errorf("an invalid sensor %+v, want it unavailable and scanned", v)
	}
	if len(i.Roles) != 3 || i.Users.V != profile.Joined {
		t.Errorf("roles %v, users %v", i.Roles, i.Users)
	}
	for key, v := range map[string]profile.Value[bool]{"hideUsers": i.HideUsers, "lockout": i.Lockout,
		"suiteLimits": i.SuiteLimits, "badPasswords": i.BadPasswords, "bootFlagsExpire": i.BootFlagsExpire} {
		if v.V {
			t.Errorf("%s is true by default", key)
		}
	}
	var got []string
	for _, s := range loads(t, head).Defaults["fam"].Sourced(profile.Scope{IPMI: true}) {
		if strings.HasPrefix(s.Name, "IPMI ") {
			got = append(got, strings.TrimPrefix(s.Name, "IPMI "))
			if s.From != profile.Provisional {
				t.Errorf("%s is from %s, want provisional", s.Name, s.From)
			}
		}
	}
	if want := []string{"authentication capabilities", "cipher suites", "session cap", "session timeout",
		"status where no cipher suite matches", "status where every session is taken", "status of a level there is not",
		"status of an unknown user", "status of a disabled user", "status of a name too long", "status of a level not allowed",
		"status of a wrong password", "code of a command not served", "code of a level too low", "code of a wrong length",
		"code of an invalid field", "code of a controller that takes no write now",
		"code of a write refused in the present state", "code of a user id there is not", "code of a user id without a user",
		"code of a full event log",
		"code of the password a user has", "code of a FRU device that is not there", "users",
		"level of role Administrator", "level of role Operator", "level of role ReadOnly", "unknown users hidden",
		"failed logins count to lockout", "logins held to suite limits", "bad password threshold served",
		"device", "version form", "boot flags expire", "invalid sensor",
		"event log adds dropped", "event log read whole", "serial over LAN notices",
		"most bytes per FRU read"}; !slices.Equal(got, want) {
		t.Errorf("the baseline states %q, want %q", got, want)
	}
}

func TestIPMISourced(t *testing.T) {
	p := loads(t, withIPMI(ipmiWhole)).Defaults["fam"]
	rows := map[string]any{}
	for _, s := range p.Sourced(profile.Scope{IPMI: true}) {
		rows[s.Name] = s.Value
	}
	for name, want := range map[string]string{
		"IPMI authentication capabilities": "IPMI 1.5 types none md2 md5 password oem; login anonymous null-names other-names " +
			"user-level-auth-off per-message-auth-off",
		"IPMI cipher suites":                        "17 at operator, 3",
		"IPMI command levels":                       "0x00/0x00 at callback, 0x06/0x3d at oem, 0x3e/0x38 at user",
		"IPMI session cap":                          "63",
		"IPMI status where no cipher suite matches": "0x12",
		"IPMI users":                                "split",
		"IPMI level of role ReadOnly":               "none",
		"IPMI failed logins count to lockout":       "true",
		"IPMI logins held to suite limits":          "true",
		"IPMI bad password threshold served":        "true",
		"IPMI device": "id 33, revision 3, manufacturer 658188, product 4660, supports sensors sel chassis, " +
			"auxiliary 01 02 03 ff",
		"IPMI version form":            "^v(?P<minor>[0-9]+)[.](?P<major>[0-9]+)$",
		"IPMI warm reset":              "controller-reset",
		"IPMI boot flags expire":       "true",
		"IPMI boot options not served": "0, 4",
		"IPMI invalid sensor":          "raw 0x7f, reading unavailable, not scanned",
	} {
		if rows[name] != want {
			t.Errorf("%s: %v, want %q", name, rows[name], want)
		}
	}
	// What a controller reports none of is said, and so is that no role may log in.
	p = loads(t, withIPMI("{authentication: {value: {}, from: manual}}")).Defaults["fam"]
	if !slices.Contains(p.Sourced(profile.Scope{IPMI: true}), profile.Sourced{Name: "IPMI authentication capabilities",
		Value: "no IPMI 1.5 type; no login status", From: profile.Manual}) {
		t.Errorf("a family that reports nothing lists %v", p.Sourced(profile.Scope{IPMI: true}))
	}
	barred := profile.Sourced{Name: "IPMI roles", Value: "no role has access", From: profile.Manual}
	const none = "{value: none, from: manual}"
	for roles, want := range map[string]bool{"~": true, "{Administrator: ~, Operator: ~, ReadOnly: ~}": true,
		"{Administrator: " + none + ", Operator: " + none + ", ReadOnly: " + none + "}": true,
		"{Administrator: ~, Operator: " + none + "}":                                    false, "{}": false} {
		p := loads(t, withIPMI("{roles: "+roles+"}")).Defaults["fam"]
		if got := slices.Contains(p.Sourced(profile.Scope{IPMI: true}), barred); got != want {
			t.Errorf("roles %s: listed as none having access %v, want %v", roles, got, want)
		}
		if slices.Contains(p.Sourced(profile.Scope{}), barred) {
			t.Errorf("roles %s: listed though no IPMI is served", roles)
		}
	}
	for form, want := range map[string]string{"{scanning: true}": "raw 0x00, reading available, scanned",
		"{code: 0xcb}": "completion code 0xcb"} {
		p := loads(t, withIPMI("{invalidSensor: {value: "+form+", from: manual}}")).Defaults["fam"]
		if !slices.Contains(p.Sourced(profile.Scope{IPMI: true}), profile.Sourced{Name: "IPMI invalid sensor", Value: want,
			From: profile.Manual}) {
			t.Errorf("an invalid sensor of %s is not listed as %s", form, want)
		}
	}
	for _, s := range p.Sourced(profile.Scope{Modelled: true}) {
		if strings.HasPrefix(s.Name, "IPMI ") {
			t.Errorf("a node whose controller serves no IPMI lists %q", s.Name)
		}
	}
}

func TestIPMIRevisions(t *testing.T) {
	ipmiOf := loads(t, head).Defaults["fam"].IPMI
	versions := ipmiOf.Versions()
	for version, want := range map[string]ipmi.Revision{
		"0.00":                   {},
		"1.0":                    {Major: 1},
		"1.9":                    {Major: 1, Minor: 0x09},
		"v2.16.3-rc1":            {Major: 2, Minor: 0x16},
		"25.07":                  {Major: 25, Minor: 0x07},
		"2025.11":                {Major: 25, Minor: 0x11},
		"2000.1":                 {Minor: 0x01},
		"127.99":                 {Major: 127, Minor: 0x99},
		"128.100":                {Minor: 0x99},
		"1999.250":               {Major: 1999 & 0x7f, Minor: 0x99},
		"":                       {},
		"nightly":                {},
		"7":                      {},
		"99999999999999999999.1": {},
		"1.99999999999999999999": {},
	} {
		if got, found := versions(version); got != want || found != (version == "0.00" || want != ipmi.Revision{}) {
			t.Errorf("%q is %+v, %v, want %+v, found unless it is none", version, got, found, want)
		}
	}
}

// FuzzIPMIRevision holds the form to what Get Device ID can carry: a major of seven bits and a minor of two BCD digits, the
// same for a version with other text about it.
func FuzzIPMIRevision(f *testing.F) {
	for _, s := range []string{"1.0", "2025.11", "nightly", "128.100", "1.99999999999999999999"} {
		f.Add(s)
	}
	versions := loads(f, head).Defaults["fam"].IPMI.Versions()
	form := func(version string) ipmi.Revision {
		r, _ := versions(version)
		return r
	}
	f.Fuzz(func(t *testing.T, version string) {
		r := form(version)
		if r.Major > 0x7f || r.Minor>>4 > 9 || r.Minor&0x0f > 9 {
			t.Fatalf("%q is %+v", version, r)
		}
		if got := form("v" + version + "\n"); got != r {
			t.Fatalf("%q is %+v, and %+v with text about it", version, r, got)
		}
	})
}
