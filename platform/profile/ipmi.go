// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/yamlread"
)

// IPMI is how a controller that serves IPMI over LAN opens its sessions and refuses what it does not take. The baseline gives
// every value but the optional ones, so that a default in effect is listed as any other value is.
type IPMI struct {
	// Authentication is what the controller reports of how its users may log in.
	Authentication Value[IPMIAuthentication] `yaml:"authentication,omitempty" sourced:"authentication capabilities"`
	// CipherSuites are the cipher suites offered, in order.
	CipherSuites Value[[]CipherSuite] `yaml:"cipherSuites,omitempty" sourced:"cipher suites"`
	Sessions     IPMISessions         `yaml:"sessions,omitempty"`
	Statuses     IPMIStatuses         `yaml:"statuses,omitempty"`
	Codes        IPMICodes            `yaml:"codes,omitempty"`
	// CommandLevels override the levels that commands need.
	CommandLevels Value[[]CommandLevel] `yaml:"commandLevels,omitempty" sourced:"command levels,optional"`
	// Users says whether the users of IPMI are the accounts of Redfish or a table of their own.
	Users Value[IPMIUsers] `yaml:"users,omitempty" sourced:"users"`
	// Roles are the highest level an account of each role may have. A role not named has no access.
	Roles map[string]Value[Level] `yaml:"roles,omitempty" sourced:"level of role {key}"`
	// HideUsers answers a login that names no user as one whose password is wrong.
	HideUsers Value[bool] `yaml:"hideUsers,omitempty" sourced:"unknown users hidden"`
	// Lockout counts a login for the lockout of its account: a failed one toward it, and a right one clears the count.
	Lockout Value[bool] `yaml:"lockout,omitempty" sourced:"failed logins count to lockout"`
	// SuiteLimits holds a login to the limit that CipherSuites states of its suite, which IPMI otherwise only tells.
	SuiteLimits Value[bool] `yaml:"suiteLimits,omitempty" sourced:"logins held to suite limits"`
	// BadPasswords serves the LAN configuration's threshold of bad passwords.
	BadPasswords Value[bool] `yaml:"badPasswords,omitempty" sourced:"bad password threshold served"`
	// Device is what the controller says it is.
	Device Value[IPMIDevice] `yaml:"device,omitempty" sourced:"device"`
	// Version finds the major and the minor of a version, by its groups of those names.
	Version Value[string] `yaml:"version,omitempty" sourced:"version form"`
	// WarmReset is what Warm Reset does, which is not served where none is given.
	WarmReset Value[WarmReset] `yaml:"warmReset,omitempty" sourced:"warm reset,optional"`
	// BootFlagsExpire has the valid bit of the boot flags cleared where no boot begins within 60 seconds, as the controller
	// restarts and as it loses its AC.
	BootFlagsExpire Value[bool] `yaml:"bootFlagsExpire,omitempty" sourced:"boot flags expire"`
	// UnservedBootOptions are the parameters of the system boot options, of those that tyto has, that are not supported.
	UnservedBootOptions Value[[]BootOption] `yaml:"unservedBootOptions,omitempty" sourced:"boot options not served,optional"`
	// InvalidSensor is the answer of a sensor whose reading the controller cannot obtain.
	InvalidSensor Value[IPMIInvalidSensor] `yaml:"invalidSensor,omitempty" sourced:"invalid sensor"`
	// SELAddsDropped has Add SEL Entry store nothing, and answer with the id FFFFh.
	SELAddsDropped Value[bool] `yaml:"selAddsDropped,omitempty" sourced:"event log adds dropped"`
	// SELReadsWhole has Get SEL Entry give whole records alone, and refuse a read of a part.
	SELReadsWhole Value[bool] `yaml:"selReadsWhole,omitempty" sourced:"event log read whole"`
	// SOLNotices has serial over LAN tell its console when the host goes off or on and when another ends it, and refuse what is
	// typed while the host is off.
	SOLNotices Value[bool] `yaml:"solNotices,omitempty" sourced:"serial over LAN notices"`
	// FRURead is the most bytes that a read of a FRU inventory device gives, whatever it asks for.
	FRURead Value[int] `yaml:"fruRead,omitempty" sourced:"most bytes per FRU read"`
	// OEM are the rows of the OEM and group-extension commands, of which tyto has none of its own. The first that takes a request
	// answers it.
	OEM Value[[]OEMCommand] `yaml:"oem,omitempty" sourced:"OEM commands,optional"`
}

// IPMIInvalidSensor is the answer to Get Sensor Reading of a sensor without a reading, whole: either its completion code, or
// the raw value it gives and whether it says that the reading is unavailable and that the sensor is scanned.
type IPMIInvalidSensor struct {
	Code        uint8 `yaml:"code,omitempty"`
	Raw         uint8 `yaml:"raw,omitempty"`
	Unavailable bool  `yaml:"unavailable,omitempty"`
	Scanning    bool  `yaml:"scanning,omitempty"`
}

func (s IPMIInvalidSensor) String() string {
	if s.Code != 0 {
		return fmt.Sprintf("completion code 0x%02x", s.Code)
	}
	reading, scanned := "reading available", "not scanned"
	if s.Unavailable {
		reading = "reading unavailable"
	}
	if s.Scanning {
		scanned = "scanned"
	}
	return fmt.Sprintf("raw 0x%02x, %s, %s", s.Raw, reading, scanned)
}

// BootOption is a parameter of the system boot options.
type BootOption uint8

// IPMIDevice is what a controller says it is, whole: what is left out is zero, which says that it is not told.
type IPMIDevice struct {
	ID       uint8 `yaml:"id,omitempty"`
	Revision uint8 `yaml:"revision,omitempty"`
	// SDRs says that the device gives the records of its sensors itself, by commands that tyto does not serve: true is refused.
	SDRs bool `yaml:"sdrs,omitempty"`
	// Support is nil where the family leaves it out, and then what the controller's set has served.
	Support      []DeviceSupport `yaml:"support,omitempty"`
	Manufacturer uint32          `yaml:"manufacturer,omitempty"`
	Product      uint16          `yaml:"product,omitempty"`
	Auxiliary    []uint8         `yaml:"auxiliary,omitempty"` // four bytes, or none
}

// WarmReset is what Warm Reset does. The zero WarmReset is none given.
type WarmReset uint8

// ResetsController has Warm Reset do what Cold Reset does.
const ResetsController WarmReset = 1

// DeviceSupport is a function that a device says it has, by its bit in what it reports.
type DeviceSupport uint8

// The functions that a controller has by what its set states.
const (
	SensorDevice  DeviceSupport = 0
	SDRRepository DeviceSupport = 1
	SELDevice     DeviceSupport = 2
	FRUDevice     DeviceSupport = 3
	ChassisDevice DeviceSupport = 7
)

// IPMIAuthentication are the authentication capabilities a controller reports, whole: what is left out is reported as not
// there. They change nothing of who may log in.
type IPMIAuthentication struct {
	AuthTypes []AuthType    `yaml:"authTypes,omitempty"` // of IPMI 1.5
	Login     []LoginStatus `yaml:"login,omitempty"`
	// LegacySessions says that the controller opens IPMI 1.5 sessions, which tyto does not: true is refused.
	LegacySessions bool `yaml:"legacySessions,omitempty"`
}

// CipherSuite is a cipher suite offered, by its id, and the highest level it is said to be for, every level where none is
// given.
type CipherSuite struct {
	ID    *uint8 `yaml:"id"`
	Limit Level  `yaml:"limit,omitempty"`
}

// CommandLevel is the level that a command needs.
type CommandLevel struct {
	NetFn   *uint8 `yaml:"netFn"`
	Command *uint8 `yaml:"command"`
	Level   Level  `yaml:"level"`
}

// IPMISessions bound the sessions.
type IPMISessions struct {
	Cap     Value[int]           `yaml:"cap,omitempty" sourced:"session cap"`
	Timeout Value[time.Duration] `yaml:"timeout,omitempty" sourced:"session timeout"` // how long a session may idle
}

// IPMIStatuses are the status codes that refuse the setup of a session, by what is wrong.
type IPMIStatuses struct {
	NoSuite      Value[uint8] `yaml:"noSuite,omitempty" sourced:"status where no cipher suite matches"`
	NoResources  Value[uint8] `yaml:"noResources,omitempty" sourced:"status where every session is taken"`
	NoSuchLevel  Value[uint8] `yaml:"noSuchLevel,omitempty" sourced:"status of a level there is not"`
	UnknownUser  Value[uint8] `yaml:"unknownUser,omitempty" sourced:"status of an unknown user"`
	Disabled     Value[uint8] `yaml:"disabled,omitempty" sourced:"status of a disabled user"`
	NameLength   Value[uint8] `yaml:"nameLength,omitempty" sourced:"status of a name too long"`
	LevelRefused Value[uint8] `yaml:"levelRefused,omitempty" sourced:"status of a level not allowed"`
	Integrity    Value[uint8] `yaml:"integrity,omitempty" sourced:"status of a wrong password"`
}

// IPMICodes are the completion codes that refuse a command, by what is wrong.
type IPMICodes struct {
	Unserved Value[uint8] `yaml:"unserved,omitempty" sourced:"code of a command not served"`
	Level    Value[uint8] `yaml:"level,omitempty" sourced:"code of a level too low"`
	Length   Value[uint8] `yaml:"length,omitempty" sourced:"code of a wrong length"`
	Field    Value[uint8] `yaml:"field,omitempty" sourced:"code of an invalid field"`
	Busy     Value[uint8] `yaml:"busy,omitempty" sourced:"code of a controller that takes no write now"`
	State    Value[uint8] `yaml:"state,omitempty" sourced:"code of a write refused in the present state"`
	Range    Value[uint8] `yaml:"range,omitempty" sourced:"code of a user id there is not"`
	Absent   Value[uint8] `yaml:"absent,omitempty" sourced:"code of a user id without a user"`
	// Full refuses an entry for a system event log that is full and stops.
	Full Value[uint8] `yaml:"full,omitempty" sourced:"code of a full event log"`
	// SamePassword answers a password that the user has already. Zero says that it was set.
	SamePassword Value[uint8] `yaml:"samePassword,omitempty" sourced:"code of the password a user has,zero=0x00"`
	NoDevice     Value[uint8] `yaml:"noDevice,omitempty" sourced:"code of a FRU device that is not there"`
}

// Level is a privilege level as a roost names it. The zero Level is none given, which is not NoAccess.
type Level uint8

// The levels, the lowest first.
const (
	NoAccess Level = iota + 1
	Callback
	User
	Operator
	Administrator
	OEM
)

// String is the level as a roost names it.
func (l Level) String() string { return levelNames[l] }

// Privilege is the level as IPMI numbers it, zero for no access and where none is given.
func (l Level) Privilege() ipmi.Privilege { return ipmi.Privilege(max(l, NoAccess) - NoAccess) }

// IPMIUsers is whose the users of IPMI are. The zero IPMIUsers is none given.
type IPMIUsers uint8

// Whose the users of IPMI are.
const (
	Joined IPMIUsers = iota + 1 // Redfish's accounts: what one surface changes of one, the other has at once
	Split                       // IPMI's own: they start as the accounts configured, and neither surface changes the other's
)

// String is the choice as a family names it.
func (u IPMIUsers) String() string { return ipmiUsersNames[u] }

// AuthType is an IPMI 1.5 authentication type, by its number, which is also its bit in what a controller reports.
type AuthType uint8

// The authentication types.
const (
	AuthNone     AuthType = 0
	AuthMD2      AuthType = 1
	AuthMD5      AuthType = 2
	AuthPassword AuthType = 4
	AuthOEM      AuthType = 5
)

// LoginStatus is a fact of how users log in, by its bit in what a controller reports.
type LoginStatus uint8

// The facts of how users log in.
const (
	AnonymousLogin    LoginStatus = iota // the null user has no password
	NullNames                            // users with no name
	OtherNames                           // users with a name
	UserLevelAuthOff                     // a command of the user level is not authenticated in an IPMI 1.5 session
	PerMessageAuthOff                    // no message after the login is
)

var (
	levelNames = map[Level]string{NoAccess: "none", Callback: "callback", User: "user", Operator: "operator",
		Administrator: "administrator", OEM: "oem"}
	ipmiUsersNames = map[IPMIUsers]string{Joined: "joined", Split: "split"}
	authTypeNames  = map[AuthType]string{AuthNone: "none", AuthMD2: "md2", AuthMD5: "md5", AuthPassword: "password",
		AuthOEM: "oem"}
	loginStatusNames = map[LoginStatus]string{AnonymousLogin: "anonymous", NullNames: "null-names", OtherNames: "other-names",
		UserLevelAuthOff: "user-level-auth-off", PerMessageAuthOff: "per-message-auth-off"}
	warmResetNames     = map[WarmReset]string{ResetsController: "controller-reset"}
	deviceSupportNames = map[DeviceSupport]string{SensorDevice: "sensors", SDRRepository: "sdrs", SELDevice: "sel", 3: "fru",
		4: "ipmb-receiver", 5: "ipmb-generator", 6: "bridge", ChassisDevice: "chassis"}
)

// UnmarshalText reads a WarmReset by its name in a family file.
func (w *WarmReset) UnmarshalText(text []byte) error { return named(warmResetNames, text, w) }

// UnmarshalText reads a DeviceSupport by its name in a family file.
func (d *DeviceSupport) UnmarshalText(text []byte) error { return named(deviceSupportNames, text, d) }

func (w WarmReset) String() string { return warmResetNames[w] }

func (d IPMIDevice) String() string {
	support := "nothing"
	switch {
	case d.Support == nil:
		support = "what is served"
	case len(d.Support) > 0:
		support = spaced(d.Support, deviceSupportNames)
	}
	out := fmt.Sprintf("id %d, revision %d, manufacturer %d, product %d, supports %s", d.ID, d.Revision, d.Manufacturer,
		d.Product, support)
	if len(d.Auxiliary) > 0 {
		out += fmt.Sprintf(", auxiliary % x", d.Auxiliary)
	}
	return out
}

// Device is d as IPMI tells of it.
func (d IPMIDevice) Device() ipmi.Device {
	out := ipmi.Device{ID: d.ID, Revision: d.Revision, Manufacturer: d.Manufacturer, Product: d.Product}
	for _, s := range d.Support {
		out.Support |= 1 << s
	}
	if len(d.Auxiliary) > 0 {
		out.Auxiliary = (*[4]byte)(d.Auxiliary)
	}
	return out
}

// The groups of a version form.
const groupMajor, groupMinor = "major", "minor"

// Revisions is Versions with 0.00 for a version that the form finds no numbers in.
func (i IPMI) Revisions() func(version string) ipmi.Revision {
	revision := i.Versions()
	return func(version string) ipmi.Revision {
		r, _ := revision(version)
		return r
	}
}

// Revision is how IPMI shows a version, and whether the form of the family finds numbers in it.
type Revision func(version string) (ipmi.Revision, bool)

// Versions is how the profile, which loaded, has IPMI show a version: the major in seven bits, a year of four digits by its
// last two, and the minor in BCD, at most 99.
func (i IPMI) Versions() Revision {
	re := regexp.MustCompile(i.Version.V)
	major, minor := re.SubexpIndex(groupMajor), re.SubexpIndex(groupMinor)
	return func(version string) (ipmi.Revision, bool) {
		m := re.FindStringSubmatch(version)
		if m == nil {
			return ipmi.Revision{}, false
		}
		a, err := strconv.ParseUint(m[major], 10, 31)
		b, err2 := strconv.ParseUint(m[minor], 10, 31)
		if err != nil || err2 != nil {
			return ipmi.Revision{}, false
		}
		if a >= 2000 {
			a %= 100
		}
		b = min(b, 99)
		return ipmi.Revision{Major: uint8(a & 0x7f), Minor: uint8(b/10<<4 | b%10)}, true //nolint:gosec // both fit
	}
}

// UnmarshalText reads a Level by its name in a roost.
func (l *Level) UnmarshalText(text []byte) error { return named(levelNames, text, l) }

// UnmarshalText reads an IPMIUsers by its name in a family file.
func (u *IPMIUsers) UnmarshalText(text []byte) error { return named(ipmiUsersNames, text, u) }

// UnmarshalText reads an AuthType by its name in a family file.
func (a *AuthType) UnmarshalText(text []byte) error { return named(authTypeNames, text, a) }

// UnmarshalText reads a LoginStatus by its name in a family file.
func (s *LoginStatus) UnmarshalText(text []byte) error { return named(loginStatusNames, text, s) }

func (c IPMIAuthentication) String() string {
	types, login := "no IPMI 1.5 type", "no login status"
	if len(c.AuthTypes) > 0 {
		types = "IPMI 1.5 types " + spaced(c.AuthTypes, authTypeNames)
	}
	if len(c.Login) > 0 {
		login = "login " + spaced(c.Login, loginStatusNames)
	}
	return types + "; " + login
}

func spaced[T comparable](list []T, names map[T]string) string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = names[v]
	}
	return strings.Join(out, " ")
}

func suitesText(suites []CipherSuite) string {
	out := make([]string, len(suites))
	for i, s := range suites {
		out[i] = strconv.Itoa(int(*s.ID))
		if s.Limit != 0 {
			out[i] += " at " + s.Limit.String()
		}
	}
	return strings.Join(out, ", ")
}

func commandLevelsText(levels []CommandLevel) string {
	out := make([]string, len(levels))
	for i, c := range levels {
		out[i] = fmt.Sprintf("0x%02x/0x%02x at %s", *c.NetFn, *c.Command, c.Level)
	}
	return strings.Join(out, ", ")
}

func bootOptionsText(options []BootOption) string {
	out := make([]string, len(options))
	for i, o := range options {
		out[i] = strconv.Itoa(int(o))
	}
	return strings.Join(out, ", ")
}

// barred says whether no role has access, as when a family took every one away, which leaves no row of any.
func (i IPMI) barred() bool {
	for _, l := range i.Roles {
		if l.V.Privilege() != 0 {
			return false
		}
	}
	return true
}

// The most bytes of a role's name.
const maxRole = 64

// maxFRURead is the most bytes of a FRU inventory device that an answer holds.
const maxFRURead = 246

// check refuses what the view could not serve, or would read as left out, and names the place in fixed words: at is where
// i stands in its file. The place never holds a role, whose name is the file's own.
func (i IPMI) check(at string) error {
	bad := func(place, says string) error { return invalid(at + place + ": " + says) }
	if err := checkGiven(reflect.ValueOf(i), "", bad); err != nil {
		return err
	}
	c := i.Authentication.V
	if c.LegacySessions {
		return bad("/authentication/value/legacySessions", "IPMI 1.5 sessions, which tyto does not serve")
	}
	if n, ok := twice(c.AuthTypes); ok {
		return bad(fmt.Sprintf("/authentication/value/authTypes/%d", n), "an item given twice")
	}
	if n, ok := twice(c.Login); ok {
		return bad(fmt.Sprintf("/authentication/value/login/%d", n), "an item given twice")
	}
	if err := checkSuites(i.CipherSuites, bad); err != nil {
		return err
	}
	if n := i.Sessions.Cap.V; n < 1 || n > ipmi.MaxSessions {
		return bad("/sessions/cap/value", fmt.Sprintf("a session cap outside 1 to %d", ipmi.MaxSessions))
	}
	if outOfBounds(i.Sessions.Timeout) {
		return bad("/sessions/timeout/value", badDuration)
	}
	if err := checkCommandLevels(i.CommandLevels, bad); err != nil {
		return err
	}
	if err := i.checkOEM(bad); err != nil {
		return err
	}
	if err := checkDevice(i.Device.V, i.Version.V, bad); err != nil {
		return err
	}
	if err := checkBootOptions(i.UnservedBootOptions, bad); err != nil {
		return err
	}
	if s := i.InvalidSensor.V; s.Code != 0 && s != (IPMIInvalidSensor{Code: s.Code}) {
		return bad("/invalidSensor/value", "a completion code beside a reading, which it stands in place of")
	}
	if n := i.FRURead.V; n < 1 || n > maxFRURead {
		return bad("/fruRead/value", fmt.Sprintf("a read outside 1 to %d bytes", maxFRURead))
	}
	for role := range i.Roles {
		if role == "" || len(role) > maxRole || strings.ContainsFunc(role, func(r rune) bool { return r < ' ' || r > '~' }) {
			return bad("/roles", "a role whose name is not printable text of 1 to 64 bytes")
		}
	}
	return nil
}

// bootOptions are the parameters of the system boot options that tyto has.
var bootOptions = []BootOption{BootOption(ipmi.BootProgress), BootOption(ipmi.BootClearing), BootOption(ipmi.BootAcknowledge),
	BootOption(ipmi.BootFlagsOption)}

func checkBootOptions(options Value[[]BootOption], bad func(place, says string) error) error {
	if options.From != "" && len(options.V) == 0 {
		return bad("/unservedBootOptions/value", "an empty list")
	}
	for n, o := range options.V {
		if !slices.Contains(bootOptions, o) {
			return bad(fmt.Sprintf("/unservedBootOptions/value/%d", n), "a boot option that tyto does not serve")
		}
	}
	if n, again := twice(options.V); again {
		return bad(fmt.Sprintf("/unservedBootOptions/value/%d", n), "an item given twice")
	}
	return nil
}

func checkDevice(d IPMIDevice, version string, bad func(place, says string) error) error {
	switch n, again := twice(d.Support); {
	case again:
		return bad(fmt.Sprintf("/device/value/support/%d", n), "an item given twice")
	case d.SDRs:
		return bad("/device/value/sdrs", "device SDRs, which tyto does not serve")
	case d.Revision > 0x0f:
		return bad("/device/value/revision", "a device revision over 15")
	case d.Manufacturer >= 1<<20:
		return bad("/device/value/manufacturer", "a manufacturer of over 20 bits")
	case d.Auxiliary != nil && len(d.Auxiliary) != 4:
		return bad("/device/value/auxiliary", "auxiliary bytes that are not four")
	}
	re, err := regexp.Compile(version)
	if err != nil || len(version) > maxPattern {
		return bad("/version/value", "a pattern tyto cannot read, or over 1 KiB")
	}
	var groups []string
	for _, g := range re.SubexpNames()[1:] {
		if g != "" {
			groups = append(groups, g)
		}
	}
	if slices.Sort(groups); !slices.Equal(groups, []string{groupMajor, groupMinor}) {
		return bad("/version/value", "a pattern whose named groups are not major and minor, each once")
	}
	return nil
}

const noValue = "a null where IPMI needs a value"

// checkGiven refuses a value that the family took away, which would leave a default in effect that nothing lists, and a
// status or a code of zero, but for one whose zero says something. v is a group of IPMI's values at at.
func checkGiven(v reflect.Value, at string, bad func(place, says string) error) error {
	for n := range v.NumField() {
		f := v.Type().Field(n)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		place := at + "/" + name
		value, ok := v.Field(n).Interface().(sourcedValue)
		if !ok {
			if f.Type.Kind() == reflect.Struct {
				if err := checkGiven(v.Field(n), place, bad); err != nil {
					return err
				}
			}
			continue
		}
		from, val := value.origin()
		tg, _ := parseTag(f.Tag.Get("sourced"))
		switch {
		case from == "" && !tg.optional:
			return bad(place, noValue)
		case from != "" && val == any(uint8(0)) && tg.zero == "":
			return bad(place+"/value", "a refusal of code zero, which says that all is well")
		}
	}
	return nil
}

const noLevel = "a level no session has"

func checkSuites(suites Value[[]CipherSuite], bad func(place, says string) error) error {
	if len(suites.V) == 0 {
		return bad("/cipherSuites/value", "an empty list")
	}
	seen := map[uint8]bool{}
	for n, s := range suites.V {
		at := fmt.Sprintf("/cipherSuites/value/%d", n)
		if s.ID == nil {
			return bad(at+"/id", "a cipher suite without its id")
		}
		if _, ok := ipmi.LookupSuite(*s.ID); !ok {
			return bad(at+"/id", "a cipher suite that tyto does not serve")
		}
		if seen[*s.ID] {
			return bad(at+"/id", "an item given twice")
		}
		if s.Limit == NoAccess {
			return bad(at+"/limit", noLevel)
		}
		seen[*s.ID] = true
	}
	return nil
}

func checkCommandLevels(levels Value[[]CommandLevel], bad func(place, says string) error) error {
	if levels.From != "" && len(levels.V) == 0 {
		return bad("/commandLevels/value", "an empty list")
	}
	seen := map[[2]uint8]bool{}
	for n, c := range levels.V {
		at := fmt.Sprintf("/commandLevels/value/%d", n)
		switch {
		case c.NetFn == nil || c.Command == nil || c.Level == 0:
			return bad(at, "a command without its netFn, its command or its level")
		case c.Level == NoAccess:
			return bad(at+"/level", noLevel)
		case !ipmi.IsRequest(*c.NetFn):
			return bad(at+"/netFn", "a network function that no request has")
		case *c.NetFn == ipmi.NetFnGroup || *c.NetFn == ipmi.NetFnOEMGroup:
			return bad(at+"/netFn", "a command that its netFn and its number do not name whole")
		case ipmi.Sessionless(*c.NetFn, *c.Command):
			return bad(at, "a level for a command asked before there is a session")
		case seen[[2]uint8{*c.NetFn, *c.Command}]:
			return bad(at, "an item given twice")
		}
		seen[[2]uint8{*c.NetFn, *c.Command}] = true
	}
	return nil
}

// twice is the first item of list that stands before it too.
func twice[T comparable](list []T) (int, bool) {
	for n, v := range list {
		if slices.Contains(list[:n], v) {
			return n, true
		}
	}
	return 0, false
}

// nulledIPMI refuses a null for the IPMI of the profile p at at, or within one of its values: the decoder drops one from a
// list, and reads one as false or as none given elsewhere. It refuses a number that yamlread.Numbers does too.
func nulledIPMI(p *yaml.Node, at string) error {
	if p.Kind != yaml.MappingNode {
		return nil
	}
	at += "/ipmi"
	for i := 0; i+1 < len(p.Content); i += 2 {
		if p.Content[i].Value != "ipmi" {
			continue
		}
		v := p.Content[i+1]
		if v.ShortTag() == "!!null" {
			return invalid(at + ": " + noValue)
		}
		var err error
		valuesOf(ipmiType, v, at, func(at string, v *yaml.Node) {
			if err == nil && slices.ContainsFunc(v.Content, anyNull) {
				err = invalid(at + ": a null within a value")
			}
		})
		if err != nil {
			return err
		}
		if err := yamlread.Numbers(ipmiType, v, at); err != nil {
			return invalid(err.Error())
		}
	}
	return nil
}

var ipmiType = reflect.TypeFor[IPMI]()

func anyNull(n *yaml.Node) bool {
	return n.ShortTag() == "!!null" || slices.ContainsFunc(n.Content, anyNull)
}
