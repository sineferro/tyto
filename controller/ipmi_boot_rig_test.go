// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/ipmi"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
)

const (
	bootSystem   = "/redfish/v1/Systems/1"
	bootSettings = bootSystem + "/Settings"
	bootPost     = 90 * time.Second // from a reset of the host to its boot
	bootExpiry   = time.Minute      // of flags that no boot takes
)

// The controls of Chassis Control that the tests ask for.
const (
	chassisUp    ipmitable.ChassisControl = 1
	chassisReset ipmitable.ChassisControl = 3
)

// Flags for one boot in UEFI mode, by the device they select, and those of no device that a boot leaves.
var (
	pxeOnce  = ipmitable.BootFlags{Valid: true, EFI: true, Device: 1}
	diskOnce = ipmitable.BootFlags{Valid: true, EFI: true, Device: 2}
	noFlags  = ipmitable.BootFlags{EFI: true}
)

// notValid is f without its valid bit, and asking is f with more that it asks for.
func notValid(f ipmitable.BootFlags) ipmitable.BootFlags { f.Valid = false; return f }

func asking(f ipmitable.BootFlags, clearCMOS bool, verbosity uint8) ipmitable.BootFlags {
	f.More = ipmitable.BootMore{ClearCMOS: clearCMOS, Verbosity: verbosity}
	return f
}

// The boot stores of a controller. A boot takes the one named, where there are two; flags expire but for those that last.
var (
	oneStore     = controller.BootStore{}
	ipmiTaken    = controller.BootStore{Split: true}
	lastingOne   = controller.BootStore{Lasting: true}
	redfishTaken = controller.BootStore{Split: true, Redfish: true}
)

// bootWorld is what a rig of the boot override is made of. The zero one has an override of each enablement and mode, spent, in
// one store whose flags expire.
type bootWorld struct {
	store      controller.BootStore
	caps       platform.BootOverride
	noOverride bool // the set names no override
	noIPMI     bool
	settings   bool   // a settings resource alone takes the override, and the order too
	next       string // the BootNext of the capture, null where empty
	target     string // the target of the capture, None where empty
	allowed    string // the targets that it lists
	desync     platform.DesyncEffect
}

// outOfStep has a write of the override be dropped, or put off to a reset of the controller.
func outOfStep(outcome, reports string) platform.DesyncEffect {
	e := platform.DesyncEffect{Effect: "boot-override", Outcome: outcome, Reports: reports}
	if outcome == platform.DesyncDeferred {
		e.Until = "controller-reset"
	}
	return e
}

// booter is a controller whose system has a boot override, on a machine whose host is on and boots bootPost after a reset.
type booter struct {
	t     *testing.T
	clk   *clock.Driven
	m     *machine.Core
	b     *belief.Machine // nil where the world has no desync
	world bootWorld
	c     *controller.Sim
}

// bootCapture is a capture of the paths it holds, each answered 200 with its body.
type bootCapture map[string]string

func (c bootCapture) Captured(p string) (controller.Resource, bool) {
	b, ok := c[p]
	return controller.Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: "GET, PATCH"}}, Body: []byte(b)}, ok
}

func (bootCapture) Query(string, string) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (bootCapture) Example(profile.Form) (controller.Resource, bool) {
	return controller.Resource{}, false
}
func (bootCapture) Head() []wire.Header { return nil }

func (w bootWorld) capture() bootCapture {
	const options = bootSystem + "/BootOptions"
	return bootCapture{
		bootSystem: `{"Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideMode":"UEFI",` +
			`"BootSourceOverrideTarget":"` + cmp.Or(w.target, "None") + `","BootSourceOverrideTarget@Redfish.AllowableValues":` +
			cmp.Or(w.allowed, `["None","Pxe","Hdd","BiosSetup","UefiBootNext"]`) + `,"BootNext":` + cmp.Or(w.next, "null") +
			`,"BootOptions":{"@odata.id":"` + options + `"},"BootOrder":["Boot000A","Boot000B"]},` +
			`"Actions":{"#ComputerSystem.Reset":{"target":"` + bootSystem + `/Actions/ComputerSystem.Reset",` +
			`"ResetType@Redfish.AllowableValues":["On","ForceOff","ForceRestart"]}}}`,
		options:        `{"Members":[{"@odata.id":"` + options + `/A"},{"@odata.id":"` + options + `/B"}]}`,
		options + "/A": `{"Id":"A","BootOptionReference":"Boot000A","DisplayName":"Device 1"}`,
		options + "/B": `{"Id":"B","BootOptionReference":"Boot000B","DisplayName":"Device 2"}`,
		bootSettings:   `{"Boot":{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None"}}`,
	}
}

func bootMachine(t *testing.T, clk clock.Clock) *machine.Core {
	t.Helper()
	const p = "propagate"
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	m, err := machine.New(machine.Config{SKU: "neutral", Clock: clk, History: 1 << 10,
		Hardware: &platform.Hardware{SKU: "neutral", Computers: map[string]platform.Computer{"host": {}},
			Power:  platform.Power{Sources: map[string]platform.PowerSource{"feed": {External: true}}},
			Wiring: map[string]platform.Wiring{"bmc": {Power: "host"}},
			Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion, statekey.BootProgress},
				ParentEvents: map[string]string{"ac-loss": p, "ac-restore": p, "host-reset": p, "dc-cycle": p, "ac-cycle": p}}}},
		State: map[statekey.Key]machine.Value{statekey.UnitPower: valid(statekey.Main),
			statekey.Region("host", statekey.PowerRegion):  valid(statekey.PowerOn),
			statekey.Region("host", statekey.BootProgress): valid("Booted")},
		Hosts: map[string]machine.Host{"host": {Complete: "Booted", OS: machine.OSHonours,
			Post: []machine.Step{{State: "Memory", For: bootPost}, {State: "Booted"}}}}})
	testkit.Must(t, err)
	t.Cleanup(m.Stop)
	return m
}

func bootOf(t *testing.T, w bootWorld) *booter {
	t.Helper()
	b := &booter{t: t, clk: clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)), world: w}
	b.m = bootMachine(t, b.clk)
	if w.desync.Effect != "" {
		ids := 0
		var err error
		b.b, err = belief.New(b.m, belief.Config{ID: "bmc", Computer: "host", Effects: []platform.DesyncEffect{w.desync},
			Seed: []byte("desync"), Clock: b.clk, Next: func() int { ids++; return ids }})
		testkit.Must(t, err)
		b.m.Hook("bmc", b.b)
	}
	var err error
	b.c, err = b.made(w)
	testkit.Must(t, err)
	return b
}

// made is a controller of w on the machine.
func (b *booter) made(w bootWorld) (*controller.Sim, error) {
	b.t.Helper()
	src := w.capture()
	caps := platform.Capabilities{BootOverride: &w.caps, BootOrder: &platform.BootOrder{},
		Reset: &platform.Reset{Acts: map[string]platform.ResetAct{"On": platform.ActOn, "ForceOff": platform.ActOff,
			"ForceRestart": platform.ActRestart}}}
	if w.settings {
		w.caps.Settings, w.caps.LivePatch, caps.BootOrder.Settings = bootSettings, "refuse", bootSettings
	}
	if w.noOverride {
		caps.BootOverride = nil
	}
	set, err := capability.New(capability.Context{ID: "bmc", Source: src, Paths: slices.Sorted(maps.Keys(src)),
		System: bootSystem, Computer: "host", Post: []string{"Memory", "Booted"}, Complete: "Booted",
		Systems: map[string]string{bootSystem: "host"}}, caps)
	testkit.Must(b.t, err)
	table, err := profile.Families()
	testkit.Must(b.t, err)
	family := table.Defaults[profile.DMTF]
	var m machine.Machine = b.m
	if b.b != nil {
		m = b.b
	}
	opts := []controller.Option{controller.WithBootTime("bmc", 0),
		controller.WithWrites(set.Writes(controller.Writes{Systems: map[string]string{bootSystem: "host"},
			Forms: family.Writes})),
		controller.WithSessions(controller.Sessions{Seed: []byte("boot"), Accounts: []controller.Account{bootAdmin},
			Profile: family.Sessions})}
	if !w.noIPMI {
		opts = append(opts, controller.WithIPMI(controller.IPMISettings{
			Levels: map[string]rmcp.Privilege{"Administrator": rmcp.PrivilegeAdministrator},
			Chassis: controller.Chassis{Computer: "host", Boot: w.store, Acts: map[ipmitable.ChassisControl]platform.ResetAct{
				ipmitable.PowerDown: platform.ActOff, chassisUp: platform.ActOn, chassisReset: platform.ActRestart}}}))
	}
	return controller.New(src, family.Errors, m, b.clk, opts...)
}

var bootAdmin = controller.Account{UserName: "admin", Password: "admin-pw-01", RoleID: "Administrator"}

// sends is a request over Redfish that is taken.
func (b *booter) sends(method, path, body string) controller.Answer {
	b.t.Helper()
	r := &controller.Request{Method: method, Path: path, Body: []byte(body), Header: []wire.Header{{Name: "Authorization",
		Value: "Basic " + base64.StdEncoding.EncodeToString([]byte(bootAdmin.UserName+":"+bootAdmin.Password))}}}
	if sets, ok := redfish.ReadPatch(r.Body); ok {
		r.Write = &controller.Write{Props: sets}
	}
	a := b.c.Do(b.t.Context(), r)
	if a.Status/100 != 2 {
		b.t.Fatalf("%s %s %s = %d %s", method, path, body, a.Status, a.Body)
	}
	return a
}

// patches writes the members of Boot in body over Redfish, and overrides the whole override.
func (b *booter) patches(body string) {
	b.t.Helper()
	b.sends("PATCH", bootSystem, `{"Boot":{`+body+`}}`)
}

func (b *booter) overrides(enabled, target, mode string) {
	b.t.Helper()
	b.patches(`"BootSourceOverrideEnabled":"` + enabled + `","BootSourceOverrideTarget":"` + target +
		`","BootSourceOverrideMode":"` + mode + `"`)
}

func (b *booter) resetAs(kind string) {
	b.t.Helper()
	b.sends("POST", bootSystem+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+kind+`"}`)
}

func (b *booter) table() controller.IPMITable {
	return b.c.IPMITable(b.t.Context(), func() error { return nil })
}

func (b *booter) sets(f ipmitable.BootFlags) {
	b.t.Helper()
	b.option(ipmi.BootFlagsOption, ipmitable.BootOptions{Flags: f})
}

func (b *booter) option(parameter uint8, v ipmitable.BootOptions) {
	b.t.Helper()
	b.changes(ipmitable.BootChange{Parameter: parameter, Mask: 0xff, Value: &v}, nil)
}

// clears sets what clears the flags, of parameter 3.
func (b *booter) clears(bits uint8) {
	b.t.Helper()
	b.option(ipmi.BootClearing, ipmitable.BootOptions{Clearing: bits})
}

func (b *booter) changes(c ipmitable.BootChange, want error) {
	b.t.Helper()
	if err := b.table().SetBootOption(c); !errors.Is(err, want) {
		b.t.Errorf("a Set of boot option %d: %v, want %v", c.Parameter, err, want)
	}
}

func (b *booter) controls(c ipmitable.ChassisControl) {
	b.t.Helper()
	testkit.Must(b.t, b.table().Control(c))
}

func (b *booter) after(d time.Duration) { b.t.Helper(); b.clk.Advance(d) }

// restarts has the host reset and boot.
func (b *booter) restarts() { b.t.Helper(); b.resetAs("ForceRestart"); b.after(bootPost) }

// powers has the machine carry out acts of the operator that take the controller's power or give it back, as a node does.
func (b *booter) powers(cuts bool, acts ...machine.Act) {
	b.t.Helper()
	release := b.c.Hold()
	if cuts {
		b.c.LosePower()
	}
	for _, act := range acts {
		if r := b.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: act}); r.Outcome != machine.Applied {
			b.t.Fatalf("%+v: %+v", act, r)
		}
	}
	release(controller.ByAC)
}

// losesAC is a loss of AC, which returns.
func (b *booter) losesAC() {
	b.t.Helper()
	b.powers(true, machine.Feed{Feed: "feed"})
	b.powers(false, machine.Feed{Feed: "feed", On: true})
}

// bootSaved is a snapshot of the machine and of its controller.
type bootSaved struct {
	machine []byte
	durable controller.Durable
}

func (b *booter) saves() bootSaved {
	b.t.Helper()
	var out bytes.Buffer
	testkit.Must(b.t, b.m.Save(&out, func() {}))
	return bootSaved{out.Bytes(), b.c.Snapshot()}
}

func (b *booter) restores(s bootSaved) {
	b.t.Helper()
	img, err := b.m.Prepare(bytes.NewReader(s.machine))
	testkit.Must(b.t, err)
	p, err := b.c.Prepare(s.durable)
	testkit.Must(b.t, err)
	testkit.Must(b.t, b.m.Install(img, func() {}))
	b.c.Commit(p)
}

// moves has a controller of w take the place of the one there is, with what it can take of its state.
func (b *booter) moves(w bootWorld) {
	b.t.Helper()
	next, err := b.made(w)
	testkit.Must(b.t, err)
	p, err := next.Prepare(next.Fit(b.c.Snapshot()))
	testkit.Must(b.t, err)
	b.c.Crashed()
	next.Commit(p)
	b.c, b.world = next, w
}

// arms has the next write of the override be out of step, as the world's desync says.
func (b *booter) arms() {
	b.t.Helper()
	_, err := b.b.Arm(belief.Arm{Effect: "boot-override", Count: 1})
	testkit.Must(b.t, err)
}

func (b *booter) flags() ipmitable.BootFlags { return b.table().BootOptions().Flags }

func (b *booter) wantFlags(what string, want ipmitable.BootFlags) {
	b.t.Helper()
	if got := b.flags(); got != want {
		b.t.Errorf("%s: the flags are %+v, want %+v", what, got, want)
	}
}

// shows is what Redfish shows at each of the members of the system's Boot.
func (b *booter) shows(members ...string) string {
	b.t.Helper()
	var body struct{ Boot map[string]json.RawMessage }
	testkit.Must(b.t, json.Unmarshal(b.sends("GET", bootSystem, "").Body, &body))
	var out []string
	for _, m := range members {
		out = append(out, strings.Trim(string(body.Boot[m]), `"`))
	}
	return strings.Join(out, " ")
}

// wantOverride checks the enablement, the target and the mode that Redfish shows.
func (b *booter) wantOverride(what, want string) {
	b.t.Helper()
	if got := b.shows("BootSourceOverrideEnabled", "BootSourceOverrideTarget", "BootSourceOverrideMode"); got != want {
		b.t.Errorf("%s: Redfish shows the override %s, want %s", what, got, want)
	}
}

func (b *booter) wantNext(what, want string) {
	b.t.Helper()
	if got := b.shows("BootNext"); got != want {
		b.t.Errorf("%s: Redfish shows the next boot %q, want %q", what, got, want)
	}
}

// wantTaken checks the target that the last boot took, empty for none.
func (b *booter) wantTaken(want string) {
	b.t.Helper()
	if v, _ := b.m.View().Value(statekey.Region("host", statekey.BootConsumed)); v.Text != want {
		b.t.Errorf("the boot took %q, want %q", v.Text, want)
	}
}
