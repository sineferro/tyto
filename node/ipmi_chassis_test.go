// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/ipmitable"
	proto "github.com/sineferro/tyto/internal/ipmi"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// The device and chassis commands, and the controls of Chassis Control.
const (
	getDeviceID = 0x01
	coldReset   = 0x02
	warmReset   = 0x03
	getWatchdog = 0x25

	chassisStatus   = 0x01
	chassisControl  = 0x02
	chassisIdentify = 0x04

	down       = 0
	up         = 1
	cycle      = 2
	hardReset  = 3
	diagnostic = 4
	soft       = 5
)

const (
	surfaceHardware = "platforms/surface/hardware.yaml"

	theSystem   = "/redfish/v1/Systems/1"
	systemReset = theSystem + "/Actions/ComputerSystem.Reset"
	updateSet   = "platforms/update/controllers/bmc/L1.yaml"
	bmcImage    = "/redfish/v1/UpdateService/FirmwareInventory/BMC"
	plainFamily = "families/plain.yaml"
)

// chassis is runs of a Chassis command.
func (l *lan) chassis(what string, s *ipmiclient.Session, code, command uint8, data ...byte) []byte {
	l.t.Helper()
	return l.answers(what, s, code, ipmitable.NetFnChassis, command, data...)
}

// last is a command that the controller answers nothing after.
func (l *lan) last(what string, s *ipmiclient.Session, netFn, command uint8, data ...byte) {
	l.t.Helper()
	l.c.Fence = false
	defer func() { l.c.Fence = true }()
	l.answers(what, s, 0, netFn, command, data...)
}

func (l *lan) wantChassis(what string, s *ipmiclient.Session, want ...byte) {
	l.t.Helper()
	if got := l.chassis(what, s, 0, chassisStatus); !bytes.Equal(got, want) {
		l.t.Errorf("%s: the chassis status is % x, want % x", what, got, want)
	}
}

// revision is the firmware revision of Get Device ID.
func (l *lan) revision(s *ipmiclient.Session) [2]byte {
	l.t.Helper()
	got := l.runs("Get Device ID", s, 0, getDeviceID)
	if len(got) < 11 {
		l.t.Fatalf("Get Device ID gives % x", got)
	}
	return [2]byte(got[2:4])
}

// booted has the controller of n boot to its end.
func booted(t *testing.T, n *Node) {
	t.Helper()
	testkit.Must(t, n.clk.Advance(n.model.bootTime("bmc")))
}

func powerState(t *testing.T, r *replay) string {
	t.Helper()
	return strings.Trim(servedLiteral(t, r, theSystem, "/PowerState"), `"`)
}

func powered(t *testing.T, r *replay, kind string) {
	t.Helper()
	if got := r.fetch(t, "POST", systemReset, `{"ResetType":"`+kind+`"}`); got.Status/100 != 2 {
		t.Fatalf("%s = %d %s", kind, got.Status, got.Body)
	}
}

// updating is the machine whose controller has an image of its own, with what its family says of IPMI.
func updating(t *testing.T, ipmi string, more ...machines.Change) *replay {
	t.Helper()
	more = append([]machines.Change{machines.Replace(updateSet, "stated:\n",
		"ipmi: {}\nstated:\n  - {at: \""+bmcImage+"#/Version\", source: bmc.image.active}\n")}, more...)
	if ipmi != "" {
		more = append(more, machines.Replace(plainFamily, "defaults:\n", "defaults:\n  ipmi: "+ipmi+"\n"))
	}
	return modelServed(t, levelRig(t, "update", more...))
}

func TestIPMIDeviceID(t *testing.T) {
	t.Parallel()
	const stated = `{device: {value: {id: 0x21, revision: 3, support: [sensors, chassis], manufacturer: 0x0a0b0c, ` +
		`product: 0x0d0e, auxiliary: [1, 2, 3, 4]}, from: manual}, ` +
		`version: {value: 'r(?P<minor>[0-9]+)\.(?P<major>[0-9]+)$', from: manual}}`
	versions := func(t *testing.T, r *replay, want string) {
		t.Helper()
		if got := servedLiteral(t, r, bmcImage, "/Version"); got != `"`+want+`"` {
			t.Errorf("the firmware inventory shows %s, want %s", got, want)
		}
	}
	staged := func(t *testing.T, r *replay, version string) {
		t.Helper()
		operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"pending","version":"`+version+`"}`)
	}
	const records, devices = "sdr: [{id: 1, fruLocator: {accessAddress: 0x20, logical: true}}]", "fru: [{id: 0, product: {}}]"
	set := func(keys string) []machines.Change {
		return []machines.Change{machines.Replace(updateSet, "ipmi: {}\n", "ipmi: {"+keys+"}\n")}
	}
	recorded := set(records)
	t.Run("T-IPMI-010", func(t *testing.T) {
		for _, c := range []struct {
			name, ipmi, version string
			want                []byte
			more                []machines.Change
		}{
			{"a family that states its form", stated, "r12.34",
				[]byte{0x21, 3, 34, 0x12, 2, 0x81, 0x0c, 0x0b, 0x0a, 0x0e, 0x0d, 1, 2, 3, 4}, recorded},
			{"one that states none", "", "1.0", []byte{0, 0, 1, 0, 2, 0x81, 0, 0, 0, 0, 0}, nil},
			{"one that states none, with records", "", "1.0", []byte{0, 0, 1, 0, 2, 0x83, 0, 0, 0, 0, 0}, recorded},
			{"one that states none, with devices", "", "1.0", []byte{0, 0, 1, 0, 2, 0x89, 0, 0, 0, 0, 0}, set(devices)},
			{"one that states all but its support", "{device: {value: {id: 5}, from: manual}}", "1.0",
				[]byte{5, 0, 1, 0, 2, 0x83, 0, 0, 0, 0, 0}, recorded},
			{"one that states no support", "{device: {value: {support: []}, from: manual}}", "1.0",
				[]byte{0, 0, 1, 0, 2, 0, 0, 0, 0, 0, 0}, set(records + ", " + devices)},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := updating(t, c.ipmi, append(c.more, machines.Replace("machines/update.yaml", `Version: "1.0"`,
					`Version: "`+c.version+`"`))...)
				l := lanOf(t, r)
				versions(t, r, c.version)
				if got := l.runs(c.name, l.in(replayAccount), 0, getDeviceID); !bytes.Equal(got, c.want) {
					t.Errorf("Get Device ID gives % x, want % x", got, c.want)
				}
			})
		}
	})
	t.Run("T-IPMI-011", func(t *testing.T) {
		r := updating(t, "")
		l := lanOf(t, r)
		both := func(what, version string, want [2]byte) {
			t.Helper()
			versions(t, r, version)
			if got := l.revision(l.in(replayAccount)); got != want {
				t.Errorf("%s: the firmware revision is % x, want % x", what, got, want)
			}
		}
		for _, c := range []struct {
			version string
			want    [2]byte
		}{{"2.71", [2]byte{2, 0x71}}, {"unnumbered", [2]byte{}}, {"11.5", [2]byte{11, 5}}} {
			version := strings.Trim(servedLiteral(t, r, bmcImage, "/Version"), `"`)
			was := l.revision(l.in(replayAccount))
			staged(t, r, c.version)
			both("staged", version, was)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			booted(t, r.n)
			both("realised", c.version, c.want)
		}
	})
	t.Run("a controller of no image has the version that its manager shows", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "surface", append(switched("true"),
			machines.Replace(surfaceMachine, "{Name: Manager, ", `{Name: Manager, FirmwareVersion: "3.21", `),
			machines.Replace(surfaceMachine, "      Name: System\n",
				"      Name: System\n      Links: {ManagedBy: [{\"@odata.id\": /redfish/v1/Managers/1}]}\n"))...))
		l := lanOf(t, r)
		if got := l.revision(l.in(replayAccount)); got != [2]byte{3, 0x21} {
			t.Errorf("the firmware revision is % x, want 03 21", got)
		}
		// The machine's slot holds no version where the tree does not say which.
		r = modelServed(t, levelRig(t, "update", machines.Replace(updateSet, "stated:\n", "ipmi: {}\nstated:\n"),
			machines.Replace("machines/update.yaml", "      Name: System\n",
				"      Name: System\n      Links: {ManagedBy: [{\"@odata.id\": /redfish/v1/Managers/1}]}\n"),
			machines.Replace("machines/update.yaml", "      UpdateService: {",
				"      Managers: {\"@odata.id\": /redfish/v1/Managers}\n"+
					"      UpdateService: {"),
			machines.Replace("machines/update.yaml", "\nresources:\n", "\nresources:\n"+
				"  - path: /redfish/v1/Managers\n    style: bmc\n    allow: GET\n"+
				"    collection: {type: ManagerCollection, name: Managers, members: [/redfish/v1/Managers/1]}\n"+
				"  - path: /redfish/v1/Managers/1\n    style: bmc\n    allow: GET\n    build: Manager\n    version: v1_25_0\n"+
				"    body: {Name: Manager, FirmwareVersion: \"4.56\"}\n")))
		l = lanOf(t, r)
		if got := l.revision(l.in(replayAccount)); got != [2]byte{4, 0x56} {
			t.Errorf("of a slot that holds no version the firmware revision is % x, want 04 56", got)
		}
		l = lanOf(t, surfaceAccounts(t))
		if got := l.revision(l.in(replayAccount)); got != [2]byte{} {
			t.Errorf("where no manager is the firmware revision is % x, want none", got)
		}
	})
}

func TestIPMIWatchdog(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-015", func(t *testing.T) {
		r := surfaceAccounts(t)
		l := lanOf(t, r)
		s := l.in(replayAccount)
		for range 2 {
			if got := l.runs("Get Watchdog Timer", s, 0, getWatchdog); !bytes.Equal(got, make([]byte, 8)) {
				t.Errorf("Get Watchdog Timer gives % x, want a timer that is stopped and was never set", got)
			}
			advanced(t, r.n, "1s")
		}
	})
}

// Get Chassis Status has the power that Redfish shows at the same instant.
func TestIPMIPowerState(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-020", func(t *testing.T) {
		t.Run("through each transition", powerMoves)
		t.Run("as the controller believes it", powerBelieved)
	})
}

func powerMoves(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	both := func(what, state string, want ...byte) {
		t.Helper()
		if got := powerState(t, r); got != state {
			t.Errorf("%s: Redfish shows %s, want %s", what, got, state)
		}
		l.wantChassis(what, s, want...)
	}
	const on, off, byIPMI = 0x61, 0x60, 0x10
	both("as captured", "On", on, 0, 0x40, 0)
	powered(t, r, "ForceOff")
	both("going off", "PoweringOff", on, 0, 0x40, 0)
	advanced(t, r.n, "2s")
	both("off", "Off", off, 0, 0x40, 0)
	powered(t, r, "On")
	both("going on", "PoweringOn", off, 0, 0x40, 0)
	advanced(t, r.n, "2s")
	both("on by Redfish", "On", on, 0, 0x40, 0)
	l.chassis("cycle", s, 0, chassisControl, cycle)
	both("cycled over IPMI", "On", on, byIPMI, 0x40, 0)
	powered(t, r, "PowerCycle")
	both("cycled over Redfish", "On", on, 0, 0x40, 0)
	l.chassis("down", s, 0, chassisControl, down)
	advanced(t, r.n, "2s")
	l.chassis("up", s, 0, chassisControl, up)
	both("going on over IPMI", "PoweringOn", off, 0, 0x40, 0)
	advanced(t, r.n, "2s")
	both("on over IPMI", "On", on, byIPMI, 0x40, 0)
	l.chassis("up when on", s, 0, chassisControl, up)
	both("still", "On", on, byIPMI, 0x40, 0)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	l.chassis("cycle when off", s, 0xd5, chassisControl, cycle)
	both("off again", "Off", off, 0, 0x40, 0)
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	l.chassis("up when on", s, 0, chassisControl, up)
	both("on by Redfish, and then asked for", "On", on, 0, 0x40, 0)

	operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
	booted(t, r.n)
	s = l.as(replayAccount, proto.PrivilegeOperator)
	l.wantChassis("after a loss of AC", s, on, 1, 0x40, 0)
	snap := snapshotOf(t, r.n)
	l.chassis("cycle", s, 0, chassisControl, cycle)
	l.wantChassis("cycled after it", s, on, byIPMI, 0x40, 0)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	l.wantChassis("restored, which tells of no power event", l.in(replayAccount), on, 0, 0x40, 0)
}

// What the controller believes of the power is what both surfaces show, and a request that the controller loses is answered
// as one that it carried out.
func powerBelieved(t *testing.T) {
	const set = "platforms/desync/controllers/bmc/L1.yaml"
	r := modelServed(t, levelRig(t, "desync", machines.Replace(set,
		"{effect: power-on, outcome: dropped}\n", "{effect: power-on, outcome: dropped}\n"+
			"      - {effect: power-cycle, outcome: dropped}\n")))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	both := func(what, state string, bit byte) {
		t.Helper()
		if got, status := powerState(t, r), l.chassis(what, s, 0, chassisStatus); got != state || status[0]&1 != bit {
			t.Errorf("%s: Redfish shows %s and the chassis status is % x, want %s and %d", what, got, status, state, bit)
		}
	}
	l.chassis("down", s, 0, chassisControl, down)
	advanced(t, r.n, "2s")
	both("off", "Off", 0)
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-on"}`)
	l.chassis("up, lost", s, 0, chassisControl, up)
	advanced(t, r.n, "2s")
	both("a power-on lost", "Off", 0)
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	both("on", "On", 1)
	l.wantChassis("a power-on lost, and then one of Redfish's", s, 0x61, 0, 0x40, 0)
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-cycle"}`)
	l.chassis("cycle, lost", s, 0, chassisControl, cycle)
	l.wantChassis("a cycle lost", s, 0x61, 0, 0x40, 0)

	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", believedOff(t, r.n))
	s = l.in(replayAccount)
	both("believed off", "Off", 0)
	if v, _ := r.n.model.m.View().Value(machine.Region("host", machine.PowerRegion)); v.Text != machine.PowerOn {
		t.Errorf("the machine is %s, want it on", v.Text)
	}
	if got := nodetest.AdminRead(t, r.n, "/admin/v1/status"); !strings.Contains(got,
		`"differs":[{"key":"host.power","truth":"on","belief":"off",`) {
		t.Error("the status does not list the truth of the power beside what the controller believes")
	}
}

// believedOff is a snapshot of n as it is, but that the BMC, which desyncs the boot order, believes the host to be off.
func believedOff(t *testing.T, n *Node) string {
	t.Helper()
	snap := strings.TrimSuffix(strings.TrimSpace(snapshotOf(t, n)), "}")
	before, _, _ := strings.Cut(snap, `,"desync":`)
	at := `"2026-03-04T05:06:07Z"`
	return before + `,"desync":{"bmc":{"now":` + at + `,"attempts":{},"dropped":0,"overflow":0,"armed":[],"deferred":[],` +
		`"overlay":[{"key":"host.power","text":"off","validity":"valid","gone":false,"entry":0,"cause":{"id":0,` +
		`"effect":"boot-order","outcome":"dropped","by":"pattern","at":` + at + `}}],"refused":[]}}}`
}

// since gives the acts that the BMC has the machine do from here on, where they change something.
func since(m machine.Machine) func() []machine.Act {
	batches, _, _ := m.Events(0)
	past := uint64(0)
	if n := len(batches); n > 0 {
		past = batches[n-1].Events[len(batches[n-1].Events)-1].Seq
	}
	return func() (out []machine.Act) {
		batches, _, _ := m.Events(past)
		for _, b := range batches {
			if b.Cause.From == (machine.Source{Kind: machine.Controller, ID: "bmc"}) {
				out = append(out, b.Cause.Act)
			}
		}
		return out
	}
}

// A control that the machine is already as it asks for is answered as one that was carried out.
func TestIPMIControlSatisfied(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface"))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	done := since(r.n.model.m)
	l.chassis("up when on", s, 0, chassisControl, up)
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	if got := done(); len(got) != 1 {
		t.Errorf("up when on, and then Redfish's power off, did %+v", got)
	}
	done = since(r.n.model.m)
	for _, c := range []byte{down, hardReset, diagnostic, soft} {
		l.chassis(fmt.Sprintf("control %d when off", c), s, 0, chassisControl, c)
	}
	advanced(t, r.n, "1m")
	if got := powerState(t, r); got != "Off" {
		t.Errorf("a system that is off is %s after every control but up and cycle", got)
	}
	if got := done(); len(got) != 0 {
		t.Errorf("a system that is off did %+v", got)
	}
}

// The last power event is IPMI's where a control put the host on, whatever the control is called.
func TestIPMILastOn(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceSet, "ipmi: {}",
		"ipmi: {control: {soft: \"on\", hardReset: button}}")))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	for _, control := range []byte{soft, hardReset} {
		powered(t, r, "ForceOff")
		advanced(t, r.n, "2s")
		l.chassis("the control", s, 0, chassisControl, control)
		advanced(t, r.n, "2s")
		l.wantChassis(fmt.Sprintf("put on by control %d", control), s, 0x61, 0x10, 0x40, 0)
		powered(t, r, "PowerCycle")
		l.wantChassis("cycled by Redfish", s, 0x61, 0, 0x40, 0)
	}
}

// indicated is the surface machine with a place for the identify state and one for the restore policy, which Redfish can write
// where stored says so.
func indicated(stored bool, more ...machines.Change) []machines.Change {
	out := append(slices.Clone(more), machines.Replace(surfaceMachine, "      PowerState: \"On\"\n",
		"      PowerState: \"On\"\n      LocationIndicatorActive: false\n      PowerRestorePolicy: LastState\n"),
		machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {restorePolicyAt: \""+theSystem+"#/PowerRestorePolicy\", "+
			"identify: {at: \""+theSystem+"#/LocationIndicatorActive\", lit: true, off: false}}"),
		machines.Replace(surfaceMachine, "/Systems/1\n    style: bmc\n    allow: GET\n",
			"/Systems/1\n    style: bmc\n    allow: GET, PATCH\n"))
	if stored {
		out = append(out, machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: {pointers: ["+
			"{pointer: /LocationIndicatorActive, kind: boolean}, {pointer: /PowerRestorePolicy, kind: string}]}\n"+
			"  surface-life:"))
	}
	return out
}

// worded is the surface machine with an indicator of three words, which the set names where named says so, beside an asset tag.
func worded(named bool) []machines.Change {
	out := []machines.Change{machines.Replace(surfaceMachine, "      PowerState: \"On\"\n",
		"      PowerState: \"On\"\n      AssetTag: a\n      IndicatorLED: \"Off\"\n"+
			"      IndicatorLED@Redfish.AllowableValues: [Lit, Blinking, \"Off\"]\n"),
		machines.Replace(surfaceMachine, "/Systems/1\n    style: bmc\n    allow: GET\n",
			"/Systems/1\n    style: bmc\n    allow: GET, PATCH\n"),
		machines.Replace(surfaceSet, "  surface-life:", "  stored-settings: {pointers: ["+
			"{pointer: /IndicatorLED, kind: string}, {pointer: /AssetTag, kind: string}]}\n  surface-life:")}
	if named {
		out = append(out, machines.Replace(surfaceSet, "ipmi: {}",
			"ipmi: {identify: {at: \""+theSystem+"#/IndicatorLED\", lit: Lit, off: \"Off\"}}"))
	}
	return out
}

// A pin is of what Redfish shows alone: IPMI has the identify state and the restore policy that the controller has.
func TestIPMIChassisPinned(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", indicated(true)...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	for _, c := range [][3]string{{theSystem, "/LocationIndicatorActive", "true"},
		{theSystem, "/PowerRestorePolicy", `"AlwaysOn"`}} {
		adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
			`{"controller":"bmc","path":"`+c[0]+`","pointer":"`+c[1]+`","value":`+c[2]+`}`)
		if got := servedLiteral(t, r, c[0], c[1]); got != c[2] {
			t.Fatalf("Redfish shows %s at %s, want the pin", got, c[1])
		}
	}
	l.wantChassis("pinned lit", s, 0x21, 0, 0x40, 0)
	l.chassis("forced", s, 0, chassisIdentify, 0, 1)
	l.wantChassis("forced under the pin", s, 0x21, 0, 0x60, 0)
	l.chassis("off", s, 0, chassisIdentify, 0)
	l.wantChassis("told off under the pin", s, 0x21, 0, 0x40, 0)
}

// A lockdown leaves the place that the set names open to both surfaces, and that alone.
func TestIPMIIdentifyLocked(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{true, false} {
		r := modelServed(t, levelRig(t, "surface", worded(named)...))
		if got := r.fetch(t, "PATCH", theSystem, `{"AssetTag":"c"}`); got.Status/100 != 2 {
			t.Fatalf("a PATCH of the asset tag = %d", got.Status)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
		locked := r.fetch(t, "PATCH", theSystem, `{"AssetTag":"b"}`)
		if locked.Status/100 != 4 {
			t.Fatalf("a PATCH of the asset tag in lockdown = %d", locked.Status)
		}
		patched := func(path, body string, passes bool) {
			t.Helper()
			got := r.fetch(t, "PATCH", path, body)
			if refused := got.Status == locked.Status && bytes.Equal(got.Body, locked.Body); refused == passes {
				t.Errorf("named %v: a PATCH of %s = %d %s", named, body, got.Status, got.Body)
			}
		}
		patched(theSystem, `{"IndicatorLED":"Blinking"}`, named)
		patched(theSystem, `{"IndicatorLED":"Lit","AssetTag":"b"}`, false)
		patched("/redfish/v1/AccountService", `{"IndicatorLED":"Lit"}`, false)
		if !named {
			continue
		}
		l := lanOf(t, r)
		s := l.as(replayAccount, proto.PrivilegeOperator)
		is := func(what, word string, state byte) {
			t.Helper()
			l.wantChassis(what, s, 0x61, 0, state, 0)
			if got := servedLiteral(t, r, theSystem, "/IndicatorLED"); got != `"`+word+`"` {
				t.Errorf("%s: the indicator is %s, want %s", what, got, word)
			}
		}
		is("a third word, which reads as off", "Blinking", 0x40)
		l.chassis("identify", s, 0, chassisIdentify, 0, 1)
		is("lit over IPMI", "Lit", 0x60)
		l.chassis("identify", s, 0, chassisIdentify, 0)
		is("off over IPMI", "Off", 0x40)
	}
}

func TestIPMIRestorePolicy(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", indicated(true)...))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	l.wantChassis("as captured", s, 0x21, 0, 0x40, 0)
	for text, want := range map[string]byte{"AlwaysOff": 0x01, "AlwaysOn": 0x41, "Elsewhere": 0x61, "LastState": 0x21} {
		if got := r.fetch(t, "PATCH", theSystem, `{"PowerRestorePolicy":"`+text+`"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH of %s = %d %s", text, got.Status, got.Body)
		}
		l.wantChassis(text, s, want, 0, 0x40, 0)
	}
}

func TestIPMIIdentify(t *testing.T) {
	t.Parallel()
	const isOff, timed, forced = 0x40, 0x50, 0x60
	divergent := func(t *testing.T, n *Node, want bool) {
		t.Helper()
		one := operator.Divergence{Kind: operator.IPMIOnly, What: "the identify state"}
		if got := slices.Contains(n.Validity().Divergences, one); got != want {
			t.Errorf("run validity lists the identify state as IPMI's alone: %v, want %v", got, want)
		}
	}
	t.Run("T-IPMI-026", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			changes []machines.Change
			stated  bool
		}{
			{"a set that states a place Redfish writes", indicated(true), true},
			{"a set that states a place Redfish does not write", indicated(false), true},
			{"a set that states none", nil, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				r := modelServed(t, levelRig(t, "surface", c.changes...))
				divergent(t, r.n, !c.stated)
				l := lanOf(t, r)
				s := l.as(replayAccount, proto.PrivilegeOperator)
				first := string(r.fetch(t, "GET", theSystem).Body)
				is := func(what string, state byte) {
					t.Helper()
					if got := l.chassis(what, s, 0, chassisStatus); len(got) != 4 || got[2] != state {
						t.Errorf("%s: the chassis status is % x, want %02x in its third byte", what, got, state)
					}
					lit := fmt.Sprint(state != isOff)
					if c.stated && servedLiteral(t, r, theSystem, "/LocationIndicatorActive") != lit {
						t.Errorf("%s: Redfish does not show the indicator %s", what, lit)
					}
					if got := string(r.fetch(t, "GET", theSystem).Body); !c.stated && got != first {
						t.Errorf("%s: Redfish shows %s", what, got)
					}
				}
				is("at first", isOff)
				l.chassis("for the time it has", s, 0, chassisIdentify)
				is("at once", timed)
				advanced(t, r.n, "14s")
				is("a second before its end", timed)
				advanced(t, r.n, "1s")
				is("at its end", isOff)
				l.chassis("for 15 s", s, 0, chassisIdentify, 15)
				advanced(t, r.n, "10s")
				l.chassis("for 15 s again", s, 0, chassisIdentify, 15, 0)
				advanced(t, r.n, "14s")
				is("begun again", timed)
				l.chassis("off", s, 0, chassisIdentify, 0)
				is("told off", isOff)
				l.chassis("forced", s, 0, chassisIdentify, 5, 1)
				is("forced", forced)
				advanced(t, r.n, "24h")
				s = l.as(replayAccount, proto.PrivilegeOperator)
				is("a day later", forced)
				l.chassis("for 3 s", s, 0, chassisIdentify, 3)
				is("for a time, once forced", timed)
				advanced(t, r.n, "3s")
				is("which ends the one that was forced", isOff)
				l.chassis("forced again", s, 0, chassisIdentify, 0, 1)
				is("forced again", forced)
				l.chassis("told off", s, 0, chassisIdentify, 0)
				is("told off once forced", isOff)
			})
		}
	})
	t.Run("what Redfish writes and what IPMI sets are one state", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "surface", indicated(true, machines.Replace(surfaceMachine,
			"      Name: Account Service\n", "      Name: Account Service\n      LocationIndicatorActive: false\n"))...))
		l := lanOf(t, r)
		s := l.as(replayAccount, proto.PrivilegeOperator)
		patched := func(on bool) {
			t.Helper()
			if got := r.fetch(t, "PATCH", theSystem, fmt.Sprintf(`{"LocationIndicatorActive":%v}`, on)); got.Status/100 != 2 {
				t.Fatalf("PATCH of the indicator = %d %s", got.Status, got.Body)
			}
		}
		patched(true)
		l.wantChassis("lit by Redfish", s, 0x21, 0, forced, 0)
		l.chassis("off", s, 0, chassisIdentify, 0)
		if got := servedLiteral(t, r, theSystem, "/LocationIndicatorActive"); got != "false" {
			t.Errorf("turned off over IPMI the indicator is %s", got)
		}
		l.chassis("for a time", s, 0, chassisIdentify, 100)
		if got := servedLiteral(t, r, "/redfish/v1/AccountService", "/LocationIndicatorActive"); got != "false" {
			t.Errorf("another resource's indicator is %s", got)
		}
		patched(false)
		l.wantChassis("turned off by Redfish", s, 0x21, 0, isOff, 0)
		l.chassis("for a time", s, 0, chassisIdentify, 100)
		patched(true)
		l.wantChassis("lit by Redfish over a time", s, 0x21, 0, forced, 0)
		advanced(t, r.n, "101s")
		l.wantChassis("past that time", l.in(replayAccount), 0x21, 0, forced, 0)
	})
	for _, c := range []struct {
		name    string
		changes []machines.Change
		keeps   byte // of an identify that was forced
	}{
		{"in the store", indicated(true), forced},
		{"in memory", indicated(false), isOff},
		{"without a place", nil, isOff},
	} {
		t.Run("held "+c.name+" it outlasts", func(t *testing.T) {
			t.Parallel()
			for what, end := range map[string]func(t *testing.T, r *replay){
				"a reset": func(t *testing.T, r *replay) {
					adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
					booted(t, r.n)
				},
				"a restore": func(t *testing.T, r *replay) {
					adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
				},
			} {
				for _, set := range []struct {
					data  []byte
					after byte
				}{{[]byte{200}, isOff}, {[]byte{0, 1}, c.keeps}} {
					r := modelServed(t, levelRig(t, "surface", c.changes...))
					l := lanOf(t, r)
					l.chassis("set", l.as(replayAccount, proto.PrivilegeOperator), 0, chassisIdentify, set.data...)
					end(t, r)
					if got := l.chassis(what, l.in(replayAccount), 0, chassisStatus); got[2] != set.after {
						t.Errorf("%s leaves the identify of % x at %02x, want %02x", what, set.data, got[2], set.after)
					}
				}
			}
		})
	}
}

// A place that the capture holds nothing at, or that could not show the identify state, is refused at the start.
func TestIPMIPlacesRefused(t *testing.T) {
	t.Parallel()
	const account = "/redfish/v1/AccountService/Accounts/1"
	identify := func(at, lit, off string) string {
		return `identify: {at: "` + at + `", lit: ` + lit + `, off: ` + off + `}`
	}
	system := func(pointer, lit, off string) string { return identify(theSystem+"#"+pointer, lit, off) }
	for _, c := range []struct {
		key  string
		want error
	}{
		{`restorePolicyAt: "` + theSystem + `#/Missing"`, controller.ErrChassis},
		{`restorePolicyAt: "/redfish/v1/None#/Missing"`, controller.ErrChassis},
		{system("/Missing", "true", "false"), controller.ErrChassis},
		{system("/IndicatorLED", "true", "false"), controller.ErrIdentifyValue},
		{system("/IndicatorLED", "Bright", `"Off"`), controller.ErrIdentifyValue},
		{system("/IndicatorLED", "Lit", "Dark"), controller.ErrIdentifyValue},
		{system("/AssetTag", "true", "false"), controller.ErrIdentifyValue},
		{system("/PowerState", `"On"`, `"Off"`), controller.ErrIdentifyPlace},
		{system("/Status/State", "Enabled", "Disabled"), controller.ErrIdentifyPlace},
		{system("/Name", "Lit", `"Off"`), controller.ErrIdentifyPlace},
		{identify(account+"#/Enabled", "true", "false"), controller.ErrIdentifyPlace},
		{system("/Oem/Mode", "Lit", `"Off"`), controller.ErrIdentifyPlace},
		{system("/Oem/Other", "Lit", `"Off"`), nil},
		{system("/AssetTag", "Lit", `"Off"`), nil},
		{system("/IndicatorLED", "Blinking", "Lit"), nil},
	} {
		cfg := levelRig(t, "surface", append(worded(false), machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {"+c.key+"}"),
			machines.Replace(surfaceMachine, "      AssetTag: a\n", "      AssetTag: a\n      Oem: {Mode: a, Other: a}\n"+
				"      Status: {State: Enabled}\n"),
			machines.Replace(surfaceSet, "  surface-life:", "  machine-acts: {acts: [{path: "+theSystem+
				", pointer: /Oem/Mode, value: b, act: nmi}]}\n  surface-life:"),
			machines.Replace(surfaceMachine, "name: Accounts, members: []", "name: Accounts, members: ["+account+"]"),
			machines.Replace(surfaceMachine, "\nresources:\n", "\nresources:\n  - path: "+account+"\n    style: bmc\n"+
				"    allow: GET, PATCH\n    build: ManagerAccount\n    version: v1_13_0\n"+
				"    body: {Name: Account, UserName: made, Enabled: true}\n"))...)
		if err := cfg.Check(t); !errors.Is(err, c.want) {
			t.Errorf("a check of %s: %v, want %v", c.key, err, c.want)
		}
		if c.want == nil {
			modelServed(t, cfg)
			continue
		}
		var u *Unmodelled
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.As(err, &u) || !errors.Is(err, c.want) {
			t.Errorf("%s starts with %v, want it unmodelled for %v", c.key, err, c.want)
		}
	}
}

// An indicator that a row of the set binds to the machine is the machine's, where one that only the capture tells of is not.
func TestIPMIIndicatorBound(t *testing.T) {
	t.Parallel()
	cfg := levelRig(t, "surface", append(worded(true), machines.Replace(surfaceSet, "#/PowerState", "#/IndicatorLED"))...)
	if err := cfg.Check(t); !errors.Is(err, controller.ErrIdentifyPlace) {
		t.Errorf("a check: %v, want %v", err, controller.ErrIdentifyPlace)
	}
}

// An indicator that only the capture tells of is let go where it shows the identify state, and nowhere else.
func TestIPMIIndicatorFreed(t *testing.T) {
	t.Parallel()
	const chassis, lamp = "/redfish/v1/Chassis/1", "/IndicatorLED"
	for at, want := range map[string][2]bool{ // whether the system's is bound, and the chassis's
		theSystem + "#/AssetTag": {true, true}, theSystem + "#" + lamp: {false, true}, chassis + "#" + lamp: {true, false}} {
		r := modelServed(t, levelRig(t, "surface", append(worded(false),
			machines.Replace(surfaceSet, "ipmi: {}", "ipmi: {identify: {at: \""+at+"\", lit: Lit, off: \"Off\"}}"),
			machines.Replace(surfaceMachine, "      Name: System\n",
				"      Name: System\n      Links: {Chassis: [{\"@odata.id\": "+chassis+"}]}\n"),
			machines.Replace(surfaceMachine, "\nresources:\n", "\nresources:\n  - path: "+chassis+"\n    style: bmc\n"+
				"    allow: GET\n    build: Chassis\n    version: v1_29_0\n"+
				"    body: {Name: Chassis, ChassisType: RackMount, IndicatorLED: \"Off\"}\n"))...))
		if got := [2]bool{slices.Contains(r.n.BoundTo(theSystem), lamp),
			slices.Contains(r.n.BoundTo(chassis), lamp)}; got != want {
			t.Errorf("with the identify state at %s the indicators are bound: %v, want %v", at, got, want)
		}
	}
}

// parted is the update machine whose BMC has more firmware: that of parts, beside its image, and what its set says of IPMI.
func parted(ipmi, firmware, parts string) []machines.Change {
	const hw = "platforms/update/hardware.yaml"
	return []machines.Change{
		machines.Replace(updateSet, "stated:\n", "ipmi: "+ipmi+"\nstated:\n  - {at: \""+bmcImage+
			"#/Version\", source: bmc.image.active}\n"),
		machines.Replace(hw, "  bmc: {kind: bmc, firmware: [image]}\n", "  bmc: {kind: bmc, firmware: ["+firmware+"]}\n"+parts),
		machines.Replace(hw, "flash: [bios, bmc]", `flash: [bios, "bmc*"]`),
		machines.Replace(hw, "  bmc.image: {realisedBy: controller-reset}\n", "  bmc.image: {realisedBy: controller-reset}\n"+
			"  bmc.aboot: {realisedBy: controller-reset}\n  bmc/second.image: {realisedBy: controller-reset}\n"),
	}
}

// The version that Get Device ID gives is that of the firmware the set names, or of the one it can be.
func TestIPMIFirmware(t *testing.T) {
	t.Parallel()
	const second = "  bmc2: {kind: bmc, class: second, firmware: [image]}\n"
	const rule = "IPMI firmware revision"
	for _, c := range []struct {
		name, ipmi, firmware, parts string
		slot                        string // the part and the firmware whose version it gives
		row                         operator.Sourced
	}{
		{"one that its own reset realises", "{}", "image", "", "bmc image",
			operator.Sourced{Value: "bmc.image", From: "provisional"}},
		{"its image of two", "{firmware: bmc.image}", "aboot, image", "", "bmc image",
			operator.Sourced{Value: "bmc.image", From: "manual"}},
		{"its loader of two", "{firmware: bmc.aboot}", "aboot, image", "", "bmc aboot",
			operator.Sourced{Value: "bmc.aboot", From: "manual"}},
		{"that of a part by its class", "{firmware: bmc/second.image}", "image", second, "bmc2 image",
			operator.Sourced{Value: "bmc/second.image", From: "manual"}},
		{"one that another reset realises", "{firmware: bios.fw}", "image", "", "bios fw",
			operator.Sourced{Value: "bios.fw", From: "manual"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "update", parted(c.ipmi, c.firmware, c.parts)...))
			l := lanOf(t, r)
			part, firmware, _ := strings.Cut(c.slot, " ")
			operated(t, r.n, "firmware", `{"component":"`+part+`","firmware":"`+firmware+`","slot":"active","version":"7.8"}`)
			if got := l.revision(l.in(replayAccount)); got != [2]byte{7, 8} {
				t.Errorf("with the %s at 7.8 the firmware revision is % x", c.slot, got)
			}
			c.row.Controller, c.row.Name = "bmc", rule
			if rows := r.n.Validity().Source; !slices.Contains(rows, c.row) {
				t.Errorf("the status does not list %+v", c.row)
			}
		})
	}
	for _, c := range []struct{ name, ipmi, firmware, parts, want string }{
		{"two that its own reset realises", "{}", "aboot, image", "",
			"/ipmi/firmware: left out, where it could be any of bmc.aboot, bmc.image"},
		{"two parts", "{}", "image", second, "/ipmi/firmware: left out, where it could be any of bmc.image, bmc/second.image"},
		{"a key of two parts", "{firmware: bmc.image}", "image", strings.Replace(second, "class: second, ", "", 1),
			"/ipmi/firmware: bmc.image names the firmware of several parts: bmc, bmc2"},
		{"a firmware that another flashes", "{firmware: board.fw}", "image", "",
			"/ipmi/firmware: board.fw names no firmware that the controller flashes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "update", parted(c.ipmi, c.firmware, c.parts)...)
			_, started := cfg.New(t, clock.NewDriven(epoch))
			for what, err := range map[string]error{"a start": started, "a check": cfg.Check(t)} {
				var f *FirmwareError
				if !errors.As(err, &f) || f.Error() != c.want {
					t.Errorf("%s: %v, want %q", what, err, c.want)
				}
			}
		})
	}
}

func TestIPMIChassisRows(t *testing.T) {
	t.Parallel()
	at, cycles := "/redfish/v1/Systems/1#/A", platform.ActACCycle
	var got []string
	for _, r := range chassisRows(&platform.IPMI{RestorePolicyAt: &at, Control: platform.IPMIControl{Cycle: &cycles},
		Identify: &platform.IPMIIdentify{At: at + "B", Lit: "true", Off: "false"}}, &platform.Hardware{}) {
		got = append(got, fmt.Sprintf("%s: %s from %s", r.Name, r.Value, r.From))
	}
	want := []string{"IPMI firmware revision: the manager's FirmwareVersion from provisional",
		"IPMI chassis control down: off from provisional", "IPMI chassis control up: on from provisional",
		"IPMI chassis control cycle: ac-cycle from manual", "IPMI chassis control hardReset: host-reset from provisional",
		"IPMI chassis control diagnostic: nmi from provisional", "IPMI chassis control soft: shutdown from provisional",
		"IPMI restore policy place: " + at + " from manual",
		"IPMI identify place: " + at + "B, lit true and off false from manual"}
	if !slices.Equal(got, want) {
		t.Errorf("the rows are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A soft shutdown goes by how the OS answers it, as over Redfish.
func TestIPMISoftShutdown(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-022", func(t *testing.T) {
		for _, c := range []struct {
			os  string
			off time.Duration // until it goes off, zero for never
		}{{`"response":"honours"`, 4 * time.Second}, {`"response":"ignores"`, 0},
			{`"response":"delays","delay":"40s"`, 40 * time.Second}} {
			r := modelServed(t, levelRig(t, "surface", machines.Replace(surfaceHardware, "statechart:",
				"hosts: {host: {shutdownTime: 4s}}\nstatechart:")))
			advanced(t, r.n, "1m") // past its POST
			l := lanOf(t, r)
			s := l.as(replayAccount, proto.PrivilegeOperator)
			operated(t, r.n, "os", `{"computer":"host",`+c.os+`}`)
			l.chassis("soft shutdown", s, 0, chassisControl, soft)
			is := func(what, want string, bit byte) {
				t.Helper()
				if got, st := powerState(t, r), l.chassis(what, s, 0, chassisStatus); got != want || st[0]&1 != bit {
					t.Errorf("%s: %s: Redfish shows %s and the chassis status is % x, want %s", c.os, what, got, st, want)
				}
			}
			if c.off == 0 {
				for range 60 {
					advanced(t, r.n, "30s")
					is("later", "On", 1)
				}
				continue
			}
			testkit.Must(t, r.n.clk.Advance(c.off-time.Second))
			is("a second before", "On", 1)
			testkit.Must(t, r.n.clk.Advance(time.Second))
			is("at its time", "PoweringOff", 1)
			advanced(t, r.n, "2s")
			is("after the power", "Off", 0)
		}
	})
}

// Both surfaces set the indicator and read it at once, and have one state of it in the end.
func TestIPMIIdentifyAtOnce(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", indicated(true)...))
	l := lanOf(t, r)
	s := l.as(replayAccount, proto.PrivilegeOperator)
	const writes = 15 // whose reads beside them stay below what makes the surface machine stick
	done := make(chan int, 1)
	go func() {
		refused := 0
		for n := range writes {
			body := fmt.Sprintf(`{"LocationIndicatorActive":%v}`, n%2 == 0)
			if got := r.fetch(t, "PATCH", theSystem, body); got.Status/100 != 2 {
				refused++
			}
			r.fetch(t, "GET", theSystem)
		}
		done <- refused
	}()
	for n := range writes {
		l.chassis("set", s, 0, chassisIdentify, byte(n%3), byte(n%2))
		l.chassis("read", s, 0, chassisStatus)
	}
	if refused := nodetest.Within(t, done); refused != 0 {
		t.Errorf("%d writes of Redfish's are refused", refused)
	}
	got := l.chassis("in the end", s, 0, chassisStatus)
	if lit := servedLiteral(t, r, theSystem, "/LocationIndicatorActive"); lit != fmt.Sprint(got[2] != 0x40) {
		t.Errorf("in the end Redfish shows %s and the chassis status is % x", lit, got)
	}
}

// What is set of the identify state is set whole: nothing reads between a state and the next one that neither is. It is
// not parallel, as other tests would keep the readers from the instant between.
func TestIPMIIdentifyWhole(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface", indicated(true)...))
	ctl := r.n.current()
	table := ctl.IPMITable(t.Context(), func() error { return nil })
	lit := func() bool {
		got := ctl.Answer(t.Context(), &controller.Request{Method: "GET", Path: theSystem}, r.n.model.m.View())
		return bytes.Contains(got.Body, []byte(`"LocationIndicatorActive":true`))
	}
	const readers = 4 // which a state set in two holds would let in between them
	reading := func(seen func() bool, set ...func() error) {
		t.Helper()
		testkit.Must(t, set[0]())
		done, stopped := make(chan struct{}), make(chan int, readers)
		for range readers {
			go func() {
				torn := 0
				for {
					if !seen() {
						torn++
					}
					select {
					case <-done:
						stopped <- torn
						return
					default:
					}
				}
			}()
		}
		for n := range 20000 {
			if err := set[n%len(set)](); err != nil {
				t.Error(err)
			}
		}
		close(done)
		torn := 0
		for range readers {
			torn += nodetest.Within(t, stopped)
		}
		if torn != 0 {
			t.Errorf("%d reads are of no state that was set", torn)
		}
	}
	timed := func() error { return table.Identify(true, time.Hour) }
	reading(lit, timed)
	reading(func() bool { return table.Chassis().Identify != ipmitable.IdentifyForced }, timed,
		func() error { return table.Identify(false, 0) })
}
