// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp"
	proto "github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/view/ipmi"
)

// nobody is the accounts of an engine that no one logs in to.
type nobody struct{}

func (nobody) User(string) (ipmi.User, ipmi.Access) { return ipmi.User{}, ipmi.AccessUnknown }

func (nobody) Login(string, bool) {}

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
		Channel: 8, Limit: rmcp.PrivilegeOperator,
		Suites:       []ipmi.Suite{{ID: 17}, {ID: 3, Limit: rmcp.PrivilegeOperator}, {ID: 8, Limit: rmcp.PrivilegeUser}},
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
		Levels: map[ipmi.Command]rmcp.Privilege{{NetFn: 0x06, Number: 0x3d}: rmcp.PrivilegeOperator,
			{NetFn: 0x00, Number: 0x01}: rmcp.PrivilegeCallback},
		Device: ipmitable.Device{ID: 0x21, Revision: 3, Support: 0x8f, Manufacturer: 0x0a0b0c, Product: 0x0d0e,
			Auxiliary: &[4]byte{1, 2, 3, 4}},
		InvalidSensor: &ipmi.InvalidSensor{Raw: 0x7f, Unavailable: true}, WarmReset: true, SEL: true,
		OEM: []ipmi.OEMCommand{
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x10, Data: []byte{}}, Level: rmcp.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x2e, Command: 1, Group: []byte{0x0c, 0x0b, 0x0a}, Length: -1, Data: []byte{}},
				Level: rmcp.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x2e, Command: 2, Group: []byte{0x0c, 0x0b, 0x0a}, Length: -1, Data: []byte{1}},
				Level: rmcp.PrivilegeOperator, Runs: true, Guard: 0x80},
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x11, Length: 1, Data: []byte{0}}, Level: rmcp.PrivilegeUser},
			{OEMMatch: proto.OEMMatch{NetFn: 0x32, Command: 0x11, Length: 17, Data: []byte{1}},
				Level: rmcp.PrivilegeOperator, Runs: true}},
		LogAddsDropped: true, LogReadsWhole: true, SOLNotices: true,
	}
	of := func(name string, changes ...machines.Change) ipmi.Config {
		res := startOf(t, name, changes...)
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

// FuzzIPMIConfig holds the family's guard to the engine: whatever IPMI keys a family loads with, the engine takes, but for what
// a node is found to do without.
func FuzzIPMIConfig(f *testing.F) {
	for _, keys := range []string{"{}", "{authentication: {value: {authTypes: [none, oem], login: [anonymous]}, from: manual}}",
		"{cipherSuites: {value: [{id: 0, limit: callback}, {id: 15}], from: manual}}",
		"{authentication: {value: {}, from: manual}}", "{sessions: ~}",
		"{cipherSuites: {value: [{id: 3}, {id: 3}], from: manual}}", "{cipherSuites: {value: [{id: 4}, {id: 3}], from: manual}}",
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
			Data: []byte("apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\ndefaults: {ipmi: " + keys + "}\n")}})
		if err != nil {
			return
		}
		p, _, err := servable("fam", table.Defaults["fam"].IPMI)
		if err != nil {
			return
		}
		if _, err := engineOf(ipmiConfig(p, platform.IPMI{})); err != nil {
			t.Fatalf("the engine refuses what loaded: %v", err)
		}
	})
}

// What a family states and no node serves is left out and remarked on, and all else is as stated.
func TestServable(t *testing.T) {
	t.Parallel()
	of := func(keys string) profile.IPMI {
		table, err := profile.Families(fstest.MapFS{"fam.yaml": {Mode: 0o644,
			Data: []byte("apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\ndefaults: {ipmi: " + keys + "}\n")}})
		if err != nil {
			t.Fatal(err)
		}
		return table.Defaults["fam"].IPMI
	}
	const rest = ", which tyto does not serve, so the node "
	for name, c := range map[string]struct {
		stated, served string
		remarks        []string
	}{
		"nothing": {"{}", "{}", nil},
		"suites among others": {
			"{cipherSuites: {value: [{id: 4}, {id: 17, limit: user}, {id: 12, limit: oem}, {id: 3}], from: manual}}",
			"{cipherSuites: {value: [{id: 17, limit: user}, {id: 3}], from: manual}}",
			[]string{"states cipher suite 4 in its profile at /ipmi/cipherSuites/value/0/id" + rest + "does not offer it",
				"states cipher suite 12 in its profile at /ipmi/cipherSuites/value/2/id" + rest + "does not offer it"}},
		"legacy sessions": {"{authentication: {value: {authTypes: [md5], legacySessions: true}, from: manual}}",
			"{authentication: {value: {authTypes: [md5]}, from: manual}}",
			[]string{"states IPMI 1.5 sessions in its profile at /ipmi/authentication/value/legacySessions" + rest +
				"reports those of 2.0 alone"}},
		"device SDRs": {"{device: {value: {id: 3, sdrs: true}, from: manual}}", "{device: {value: {id: 3}, from: manual}}",
			[]string{"states device SDRs in its profile at /ipmi/device/value/sdrs" + rest + "reports none"}},
	} {
		got, remarks, err := servable("fam", of(c.stated))
		var texts []string
		for _, r := range remarks {
			if r.Family != "fam" || r.Controller != "" {
				t.Errorf("%s: a remark on %+v, want one on the family", name, r)
			}
			texts = append(texts, r.Text)
		}
		if err != nil || !reflect.DeepEqual(got, of(c.served)) || !slices.Equal(texts, c.remarks) {
			t.Errorf("%s: served %+v with the remarks %q, %v", name, got, texts, err)
		}
	}
	var none *SuitesError
	const want = "families/fam.yaml: /ipmi/cipherSuites/value: no cipher suite that tyto serves"
	if _, _, err := servable("fam", of("{cipherSuites: {value: [{id: 4}, {id: 19}], from: manual}}")); !errors.As(err, &none) ||
		none.Error() != want {
		t.Errorf("a family of no suite that is served: %v, want %q", err, want)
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
