// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/internal/rmcp"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
	"github.com/sineferro/tyto/view/ipmi"
	"go.yaml.in/yaml/v3"
)

// nobody is the accounts of an engine that no one logs in to.
type nobody struct{}

func (nobody) User(string) (ipmi.User, ipmi.Access) { return ipmi.User{}, ipmi.AccessUnknown }
func (nobody) Login(string, bool)                   {}

func engineOf(cfg ipmi.Config) (*ipmi.Engine, error) {
	return ipmi.New(cfg, nobody{}, clock.NewDriven(time.Unix(0, 0)))
}

// noTable is for an engine that is asked nothing.
func noTable(func() error) ipmi.Table { return nil }

// settled is all an engine told cfg is set up with, its defaults filled in.
func settled(t *testing.T, cfg ipmi.Config) string {
	t.Helper()
	cfg.Table = noTable
	e, err := engineOf(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := reflect.ValueOf(e).Elem().FieldByName("cfg")
	if !s.IsValid() {
		t.Fatal("the engine holds no settings by that name")
	}
	return fmt.Sprintf("%+v", s)
}

// The counted machine's family and set state every key but those that leave its log of little use, which are stated here, each
// apart from its default and from the others of its kind. The
// surface machine's state none, so that the baseline's defaults are in effect, which must be the engine's own.
func TestIPMIConfig(t *testing.T) {
	t.Parallel()
	whole := ipmi.Config{
		Channel: 8, Limit: proto.PrivilegeOperator,
		Suites:       []ipmi.Suite{{ID: 17}, {ID: 3, Limit: proto.PrivilegeOperator}, {ID: 8, Limit: proto.PrivilegeUser}},
		SuiteLimits:  true,
		Sessions:     20,
		Timeout:      3 * time.Minute,
		Capabilities: &ipmi.Capabilities{Types: 0x05, Login: 0x14},
		HideUsers:    true,
		Statuses: ipmi.Statuses{NoSuite: 0x04, NoResources: 0x0b, Level: 0x12, UnknownUser: 0x0e, Disabled: 0x02,
			NameLength: 0x0d, Privilege: 0x09, Integrity: 0x10},
		Codes: ipmi.Codes{Unserved: 0xd5, Privilege: 0xd6, Length: 0xc8, Field: 0xc9, Busy: 0xcf, State: 0xcd, Range: 0xcc,
			Absent: 0xca, SamePassword: 0xce, NoDevice: 0xd3, Full: 0xd0},
		MostRead: 24,
		Levels: map[ipmi.Command]proto.Privilege{{NetFn: 0x06, Number: 0x3d}: proto.PrivilegeOperator,
			{NetFn: 0x00, Number: 0x01}: proto.PrivilegeCallback},
		Device: ipmitable.Device{ID: 0x21, Revision: 3, Support: 0x8f, Manufacturer: 0x0a0b0c, Product: 0x0d0e,
			Auxiliary: &[4]byte{1, 2, 3, 4}},
		InvalidSensor: &ipmi.InvalidSensor{Raw: 0x7f, Unavailable: true}, WarmReset: true, SEL: true,
		OEM: []ipmi.OEMCommand{
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x10, Data: []byte{}}, Level: proto.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x2e, Command: 1, Group: []byte{0x0c, 0x0b, 0x0a}, Length: -1, Data: []byte{}},
				Level: proto.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x2e, Command: 2, Group: []byte{0x0c, 0x0b, 0x0a}, Length: -1, Data: []byte{1}},
				Level: proto.PrivilegeOperator, Runs: true, Guard: 0x80},
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x11, Length: 1, Data: []byte{0}}, Level: proto.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x11, Length: 17, Data: []byte{1}},
				Level: proto.PrivilegeOperator, Runs: true}},
		LogAddsDropped: true, LogReadsWhole: true, SOLNotices: true,
	}
	of := func(name string, changes ...machines.Change) ipmi.Config {
		r := levelRig(t, name, changes...)
		res, err := r.resolved(t)
		if err != nil {
			t.Fatal(err)
		}
		_, set := res.Platform().Exposing()
		if set.IPMI == nil {
			t.Fatalf("the set of %s serves no IPMI", name)
		}
		p := res.Profile().Profile.IPMI
		p.Device.V = claimed(p.Device.V, set.IPMI)
		return ipmiConfig(p, *set.IPMI)
	}
	counted := of("counted", machines.Replace(countedFamily, "    solNotices:",
		"    selAddsDropped: {value: true, from: manual}\n"+
			"    selReadsWhole: {value: true, from: manual}\n    solNotices:"))
	if !reflect.DeepEqual(counted, whole) {
		t.Errorf("counted: %+v, want %+v", counted, whole)
	}
	defaults := settled(t, ipmi.Config{Device: ipmitable.Device{Support: 0x81}}) // which the engine leaves to the family
	if got := settled(t, of("surface")); got != defaults {
		t.Errorf("the baseline's defaults set an engine up with\n%s\nwant its own,\n%s", got, defaults)
	}
	if settled(t, counted) == defaults {
		t.Error("an engine told other settings has the defaults")
	}
	// What an engine may be told and no family or set can say is the caller's own.
	for v, f := range reflect.ValueOf(whole).Fields() {
		own := slices.Contains([]string{"Seed", "GUID", "Records", "SOL", "Handlers", "Table", "Came", "Later", "Opened", "Ran",
			"Ended"}, v.Name)
		if f.IsZero() != own {
			t.Errorf("%s: stated %v, want %v", v.Name, !f.IsZero(), !own)
		}
	}
}

// A value that says nothing is reported as nothing, and is not a value left out.
func TestIPMIReportsNothing(t *testing.T) {
	t.Parallel()
	stated := profile.IPMI{Authentication: profile.Value[profile.IPMIAuthentication]{From: profile.Manual}}
	if got := ipmiConfig(stated, platform.IPMI{}).Capabilities; got == nil || *got != (ipmi.Capabilities{}) {
		t.Errorf("a family that reports nothing has the engine report %+v", got)
	}
	if got := ipmiConfig(profile.IPMI{}, platform.IPMI{}).Capabilities; got != nil {
		t.Errorf("a family that says nothing has the engine report %+v", got)
	}
}

func TestIPMIChannelRows(t *testing.T) {
	t.Parallel()
	number := uint8(8)
	for _, c := range []struct {
		name    string
		channel platform.IPMIChannel
		want    [2]string
	}{
		{"neither stated", platform.IPMIChannel{}, [2]string{"1 from provisional", "administrator from provisional"}},
		{"the number stated", platform.IPMIChannel{Number: &number},
			[2]string{"8 from manual", "administrator from provisional"}},
		{"the limit stated", platform.IPMIChannel{Limit: profile.User}, [2]string{"1 from provisional", "user from manual"}},
		{"a default stated", platform.IPMIChannel{Limit: profile.Administrator},
			[2]string{"1 from provisional", "administrator from manual"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, r := range channelRows(c.channel) {
				got = append(got, fmt.Sprintf("%s: %s from %s", r.Name, r.Value, r.From))
			}
			want := []string{"IPMI channel number: " + c.want[0], "IPMI channel limit: " + c.want[1]}
			if !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q", got, want)
			}
		})
	}
}

func TestIPMIInValidity(t *testing.T) {
	t.Parallel()
	rows := func(name string) (out []string) {
		n, err := levelRig(t, name).New(t, clock.NewDriven(time.Unix(0, 0)))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range n.Validity().Source {
			if strings.HasPrefix(s.Name, "IPMI ") {
				out = append(out, s.Name+": "+s.Value.(string)+" from "+s.From)
			}
		}
		return out
	}
	for name, want := range map[string][]string{
		"counted": {"IPMI cipher suites: 17, 3 at operator, 8 at user from manual",
			"IPMI level of role Administrator: administrator from provisional", "IPMI channel number: 8 from manual",
			"IPMI users: split from manual",
			"IPMI channel limit: operator from manual"},
		"surface": {"IPMI authentication capabilities: no IPMI 1.5 type; login other-names from provisional",
			"IPMI cipher suites: 3, 17 from provisional", "IPMI session cap: 15 from provisional",
			"IPMI status of an unknown user: 0x0d from provisional", "IPMI code of a level too low: 0xd4 from provisional",
			"IPMI users: joined from provisional", "IPMI channel number: 1 from provisional",
			"IPMI channel limit: administrator from provisional"},
	} {
		got := rows(name)
		for _, row := range want {
			if !slices.Contains(got, row) {
				t.Errorf("%s lists %q, want %q among them", name, got, row)
			}
		}
	}
	if got := rows("levels"); len(got) != 0 {
		t.Errorf("a controller that serves none lists %q", got)
	}
}

// The status has the channel's limit that is in force, and says whether a client set it.
func TestIPMILimitInValidity(t *testing.T) {
	t.Parallel()
	for name, stated := range map[string]string{"surface": "administrator from provisional", "counted": "operator from manual"} {
		n, err := levelRig(t, name).New(t, clock.NewDriven(time.Unix(0, 0)))
		testkit.Must(t, err)
		shows := func(what, want string) {
			t.Helper()
			var got []string
			for _, s := range n.Validity().Source {
				if s.Name == "IPMI channel limit" {
					got = append(got, s.Value.(string)+" from "+s.From)
				}
			}
			if !slices.Equal(got, []string{want}) {
				t.Errorf("%s, %s: %q, want %q", name, what, got, want)
			}
		}
		set := func(level proto.Privilege) {
			testkit.Must(t, n.current().IPMITable(t.Context(), func() error { return nil }).SetChannel(
				func(active, kept *ipmitable.ChannelAccess) bool {
					active.Limit, kept.Limit = level, proto.PrivilegeCallback
					return true
				}))
		}
		_, before := n.current().IPMITable(t.Context(), nil).Channel()
		shows("as stated", stated)
		set(proto.PrivilegeUser)
		shows("set", "user from client")
		set(before.Limit)
		shows("set as stated", stated)
	}
	rows := []operator.Sourced{{Name: channelLimit, Value: "administrator", From: "manual"}}
	if limitNow(rows, platform.IPMIChannel{}, 0); rows[0].From != "manual" {
		t.Errorf("without a channel the row is %+v, want it left as it is", rows[0])
	}
}

// FuzzIPMIConfig holds the family's guard to the engine: whatever IPMI keys a family loads with, the engine takes.
func FuzzIPMIConfig(f *testing.F) {
	for _, keys := range []string{"{}", "{authentication: {value: {authTypes: [none, oem], login: [anonymous]}, from: manual}}",
		"{cipherSuites: {value: [{id: 0, limit: callback}, {id: 15}], from: manual}}",
		"{authentication: {value: {}, from: manual}}", "{sessions: ~}",
		"{cipherSuites: {value: [{id: 3}, {id: 3}], from: manual}}", "{cipherSuites: {value: [{id: 4}], from: manual}}",
		"{sessions: {cap: {value: 63, from: manual}, timeout: {value: 1ns, from: manual}}}",
		"{sessions: {cap: {value: 64, from: manual}}}", "{statuses: {noSuchLevel: {value: 255, from: manual}}}",
		"{codes: {field: {value: 0, from: manual}}}",
		"{codes: {samePassword: {value: 0, from: manual}, absent: {value: 0xca, from: manual}}}",
		"{users: {value: split, from: manual}}",
		"{fruRead: {value: 1, from: manual}, codes: {noDevice: {value: 0xca, from: manual}}}",
		"{fruRead: {value: 247, from: manual}}",
		"{commandLevels: {value: [{netFn: 6, command: 0x47, level: operator}], from: manual}}",
		"{commandLevels: {value: [{netFn: 0x3e, command: 255, level: oem}], from: manual}}",
		"{commandLevels: {value: [{netFn: 6, command: 0x54, level: user}], from: manual}}",
		"{commandLevels: {value: [{netFn: 6, command: 1, level: none}], from: manual}}"} {
		f.Add(keys)
	}
	f.Fuzz(func(t *testing.T, keys string) {
		table, err := profile.Families(fstest.MapFS{"fam.yaml": {Mode: 0o644,
			Data: []byte("apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\ndefaults: {ipmi: " + keys + "}\n")}})
		if err != nil {
			return
		}
		if _, err := engineOf(ipmiConfig(table.Defaults["fam"].IPMI, platform.IPMI{})); err != nil {
			t.Fatalf("the engine refuses what loaded: %v", err)
		}
	})
}

func TestSOLSettings(t *testing.T) {
	for keys, want := range map[string]ipmitable.SOLSettings{
		"{}": {Enabled: true, Level: proto.PrivilegeUser, Accumulate: 20, Threshold: 1, Retries: 7, RetryInterval: 10},
		"{enabled: false, level: operator, accumulate: 50ms, sendThreshold: 96, retries: 2, retryInterval: 500ms, " +
			"bitRate: 115200}": {Level: proto.PrivilegeOperator, Accumulate: 10, Threshold: 96, Retries: 2, RetryInterval: 50},
	} {
		var s platform.IPMISOL
		if err := yaml.Unmarshal([]byte(keys), &s); err != nil {
			t.Fatalf("%s: %v", keys, err)
		}
		if got := solSettings(&s); got != want {
			t.Errorf("%s is read as %+v, want %+v", keys, got, want)
		}
	}
}

func TestConsoleOf(t *testing.T) {
	p := &platform.Platform{Hardware: platform.Hardware{Computers: map[string]platform.Computer{"host": {}, "other": {}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host"}}}}
	other := "other"
	for name, c := range map[string]struct {
		set  *platform.IPMI
		want string
	}{
		"no set":                   {nil, ""},
		"a set with no serial":     {&platform.IPMI{}, ""},
		"the computer it powers":   {&platform.IPMI{SOL: &platform.IPMISOL{}}, "host"},
		"a computer that it names": {&platform.IPMI{SOL: &platform.IPMISOL{Computer: &other}}, "other"},
	} {
		if got := consoleOf(p, "bmc", c.set); got != c.want {
			t.Errorf("%s: the console is %q, want %q", name, got, c.want)
		}
	}
}

func TestIPMIDevice(t *testing.T) {
	d := profile.IPMIDevice{ID: 0x21, Revision: 3, Manufacturer: 0x0a0b0c, Product: 0x1234, Auxiliary: []uint8{1, 2, 3, 0xff},
		Support: []profile.DeviceSupport{profile.SensorDevice, profile.SELDevice, profile.ChassisDevice}}
	if got := ipmiDevice(d); got.ID != 0x21 || got.Revision != 3 || got.Support != 0x85 || got.Manufacturer != 0x0a0b0c ||
		got.Product != 0x1234 || *got.Auxiliary != [4]byte{1, 2, 3, 0xff} {
		t.Errorf("device %+v", got)
	}
	if got := ipmiDevice(profile.IPMIDevice{}); got.Auxiliary != nil || got.Support != 0 {
		t.Errorf("a device that states nothing is %+v", got)
	}
}

func TestRevisionsOf(t *testing.T) {
	form := revisionsOf(profile.IPMI{Version: profile.Value[string]{V: "^v(?P<minor>[0-9]+)[.](?P<major>[0-9]+)$"}})
	for version, want := range map[string]proto.Revision{"v7.12": {Major: 12, Minor: 7}, "nightly": {}, "": {}} {
		if got := form(version); got != want {
			t.Errorf("%q is %+v, want %+v", version, got, want)
		}
	}
}

// The desync machine, whose family and set state nothing of IPMI, has every default, which must not move unnoticed.
func TestIPMIUnstated(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "desync")
	cfg.Accounts = append(cfg.Accounts, ipmiOperator)
	r := modelServed(t, cfg)
	for name, value := range map[string]string{"users": "joined", "unknown users hidden": "false",
		"failed logins count to lockout": "false", "logins held to suite limits": "false",
		"bad password threshold served": "false", "boot flags expire": "false", "boot store": "joined",
		"cipher suites": "3, 17"} {
		if !sourcedRow(r.n, operator.Sourced{Controller: "bmc", Name: "IPMI " + name, Value: value, From: "provisional"}) {
			t.Errorf("the status does not list %s as %s by default", name, value)
		}
	}
	l := lanOf(t, r)
	unknown := rakp(rmcp.PayloadRAKP2, rmcp.StatusUnauthorizedName)
	l.wantRefused("an unknown user", controller.Account{UserName: "stranger", Password: "stranger-pw-01"}, unknown, nil)
	wrong := named(ipmiOperator, "not-the-password")
	for range 3 {
		l.wantRefused("a wrong password", wrong, rmcp.ErrIntegrity, rakp(rmcp.PayloadRAKP4, rmcp.StatusInvalidCheckValue))
	}
	if got := r.redfish(t, ipmiOperator); got != 200 {
		t.Errorf("wrong passwords over IPMI leave Redfish answering %d, want 200", got)
	}
	for range 3 {
		r.redfish(t, wrong)
	}
	l.wantRefused("an account that Redfish locked", ipmiOperator, unknown, nil)

	s := l.as(replayAccount, proto.PrivilegeAdministrator)
	l.answers("the threshold of bad passwords", s, 0x80, ipmitable.NetFnTransport, getLAN, 0x0e, 26, 0, 0)
	l.setsFlags("PXE once", s, onceUEFI, toPXE)
	l.chassis("what clears the flags", s, 0, setBootOptions, clearing, 0)
	advanced(t, r.n, "2m")
	r.n.current().Reset()
	booted(t, r.n)
	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	booted(t, r.n)
	l.wantFlags("after two minutes, a reset and a loss of AC", l.operates(), spent, toNone)
	if got := consumed(t, r); got != "Pxe" {
		t.Errorf("the boot after them took %q, want Pxe", got)
	}
}
