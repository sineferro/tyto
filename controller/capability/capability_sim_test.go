// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

func refusalOf(status int, message string) profile.Value[profile.Refusal] {
	return profile.Value[profile.Refusal]{V: profile.Refusal{Status: status, Form: profile.Redfish, Message: message}}
}

// forms are a controller's answers to writes, each status and message its own.
var forms = profile.Writes{
	Done: refusalOf(200, "Success"), NotReady: refusalOf(503, "ServiceTemporarilyUnavailable"),
	Lockdown: refusalOf(423, "OperationNotAllowed"), NotWritable: refusalOf(403, "PropertyNotWritable"),
	NotInList: refusalOf(422, "PropertyValueNotInList"), TypeError: refusalOf(400, "PropertyValueTypeError"),
	Format: refusalOf(413, "PropertyValueFormatError"), Malformed: refusalOf(415, "MalformedJSON"),
	Unsupported: refusalOf(501, "ActionNotSupported"), Machine: refusalOf(500, "GeneralError"),
	Exists: refusalOf(409, "ResourceAlreadyExists"), Missing: refusalOf(406, "PropertyMissing"),
	Limit: refusalOf(507, "CreateLimitReachedForResource"),
}

// sim is a controller over the neutral capture with caps, on a machine whose host is off and boots in a POST of
// three states a second apart.
type sim struct {
	t   *testing.T
	clk *clock.Driven
	m   *machine.Core
	c   *controller.Sim
}

func simOf(t *testing.T, caps platform.Capabilities) *sim {
	t.Helper()
	return simOn(t, capture(), caps)
}

// simOn is simOf over src.
func simOn(t *testing.T, src neutral, caps platform.Capabilities) *sim {
	t.Helper()
	clk := clock.NewDriven(time.Unix(0, 0))
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	const p = "propagate"
	m, err := machine.New(machine.Config{SKU: "neutral", Clock: clk, History: 1 << 10,
		Hardware: &platform.Hardware{SKU: "neutral", Computers: map[string]platform.Computer{"host": {}},
			Components:    map[string]platform.Component{"bios": {Kind: "bios", Firmware: []string{"fw"}}},
			Power:         platform.Power{Sources: map[string]platform.PowerSource{"feed": {External: true}}},
			Wiring:        map[string]platform.Wiring{"ctl": {Power: "host", Flash: []string{"bios"}}},
			FirmwareRules: map[string]platform.FirmwareRule{"bios.fw": {RealisedBy: "host-reset"}},
			Statechart: map[string]platform.Chart{"host": {Regions: []string{statekey.PowerRegion, statekey.BootProgress},
				ParentEvents: map[string]string{"ac-loss": p, "ac-restore": p, "host-reset": p, "dc-cycle": p}},
				"bios": {Parent: "host", Regions: []string{"firmware-activation"},
					ParentEvents: map[string]string{"host-reset": p, "dc-cycle": p}}}},
		State: map[statekey.Key]machine.Value{statekey.Region(statekey.Unit, statekey.PowerRegion): valid(statekey.Standby),
			statekey.Region("host", statekey.PowerRegion):  valid(statekey.PowerOff),
			statekey.Region("host", statekey.BootProgress): valid(statekey.BootNone),
			statekey.Slot("bios", "fw", statekey.Active):   valid("1.0")},
		Hosts: map[string]machine.Host{"host": {Complete: "Booted", OS: machine.OSHonours, Post: []machine.Step{
			{State: "Init", For: time.Second}, {State: "Memory", For: time.Second}, {State: "Booted"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	set := built(t, over(src), caps)
	table, err := profile.Families()
	if err != nil {
		t.Fatal(err)
	}
	c, err := controller.New(src, table.Defaults[profile.DMTF].Errors, m, clk, controller.WithWrites(set.Writes(controller.Writes{
		Systems: map[string]string{sysAt: "host"}, Forms: forms})), controller.WithBootTime("ctl", 0))
	if err != nil {
		t.Fatal(err)
	}
	return &sim{t: t, clk: clk, m: m, c: c}
}

// send is a request as the view hands it over.
func (s *sim) send(method, path, body string) controller.Answer {
	s.t.Helper()
	r := &controller.Request{Method: method, Path: path, Body: []byte(body)}
	if method != "GET" {
		if sets, ok := redfish.ReadPatch([]byte(body)); ok {
			r.Write = &controller.Write{Props: sets}
		}
	}
	return s.c.Do(context.Background(), r)
}

// wantStatus fails unless a answers with the form's status.
func (s *sim) wantStatus(what string, a controller.Answer, f profile.Value[profile.Refusal]) {
	s.t.Helper()
	if a.Status != f.V.Status {
		s.t.Errorf("%s = %d %s, want %d", what, a.Status, a.Body, f.V.Status)
	}
}

// holds fails unless the body at path holds text, or, with held false, does not.
func (s *sim) holds(what, path, text string, held bool) {
	s.t.Helper()
	a := s.send("GET", path, "")
	if a.Status != 200 || bytes.Contains(a.Body, []byte(text)) != held {
		s.t.Errorf("%s: GET %s = %d %s; want %q held %v", what, path, a.Status, a.Body, text, held)
	}
}

// The staged settings' switches end to end, each in both positions, through a controller and its machine.
func TestStagedEndToEnd(t *testing.T) {
	with := func(st platform.StagedSettings) platform.Capabilities {
		caps := full()
		caps.StagedSettings = &st
		return caps
	}
	t.Run("applyOn", func(t *testing.T) {
		s := simOf(t, with(platform.StagedSettings{ApplyOn: "immediate"}))
		s.wantStatus("PATCH applied at once", s.send("PATCH", pendingAt, `{"Attributes":{"Count":8}}`), forms.Done)
		s.holds("applied at once", biosAt, `"Count":8`, true)
		s.holds("nothing left staged", pendingAt, `"Count"`, false)
		n := simOf(t, with(platform.StagedSettings{ApplyOn: "next-post"}))
		n.wantStatus("PATCH staged", n.send("PATCH", pendingAt, `{"Attributes":{"Count":8}}`), forms.Done)
		n.holds("staged, not applied", biosAt, `"Count":8`, false)
		n.holds("staged", pendingAt, `"Count":8`, true)
	})
	t.Run("copy", func(t *testing.T) {
		s := simOf(t, with(platform.StagedSettings{Copy: "full"}))
		s.wantStatus("PATCH", s.send("PATCH", pendingAt, `{"Attributes":{"Count":8}}`), forms.Done)
		s.holds("a full copy", pendingAt, `"Mode":"Fast","Count":8,"Ratio":1.5`, true)
		d := simOf(t, with(platform.StagedSettings{Copy: "delta"}))
		d.wantStatus("PATCH", d.send("PATCH", pendingAt, `{"Attributes":{"Count":8}}`), forms.Done)
		d.holds("the change alone", pendingAt, `"Mode"`, false)
	})
	t.Run("livePatch", func(t *testing.T) {
		s := simOf(t, with(platform.StagedSettings{LivePatch: "refuse"}))
		s.wantStatus("PATCH of the current settings", s.send("PATCH", biosAt, `{"Attributes":{"Count":8}}`),
			forms.NotWritable)
		if got := s.c.Unmodelled(); len(got) != 0 {
			t.Errorf("a refused live PATCH is recorded as unmodelled: %+v", got)
		}
		st := simOf(t, with(platform.StagedSettings{LivePatch: "stage"}))
		st.wantStatus("PATCH of the current settings", st.send("PATCH", biosAt, `{"Attributes":{"Count":8}}`), forms.Done)
		st.holds("staged from the current settings", pendingAt, `"Count":8`, true)
	})
}

// A system's reset is carried out where the reset capability runs, and refused where it does not.
func TestResetEndToEnd(t *testing.T) {
	s := simOf(t, full())
	s.wantStatus("Reset On", s.send("POST", resetAt, `{"ResetType":"On"}`), forms.Done)
	caps := full()
	caps.Reset = nil
	off := simOf(t, caps)
	off.wantStatus("Reset On with no reset capability", off.send("POST", resetAt, `{"ResetType":"On"}`), forms.Unsupported)
	if v, _ := off.m.View().Value(statekey.Region("host", statekey.PowerRegion)); v.Text != statekey.PowerOff {
		t.Errorf("a refused reset moved the host's power to %q", v.Text)
	}
}

// A password written to a resource whose settings are stored is refused and never shown back.
func TestPasswordNotStored(t *testing.T) {
	s := simOf(t, full())
	s.wantStatus("PATCH a password", s.send("PATCH", logAt, `{"Password":"hunter-secret"}`), forms.NotWritable)
	s.wantStatus("PATCH a setting", s.send("PATCH", logAt, `{"Server":"log.example"}`), forms.Done)
	s.holds("after the writes", logAt, "hunter-secret", false)
	s.holds("after the writes", logAt, "log.example", true)
}

// A system that shows an override takes one, whether or not its capture lists boot options or an order.
func TestOverrideWithoutOptions(t *testing.T) {
	with := func(boot string) *sim {
		src := capture()
		src[sysAt] = `{"Boot":` + boot + `}`
		return simOn(t, src, platform.Capabilities{BootOverride: &platform.BootOverride{}})
	}
	const once = `{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`
	const shown = `{"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None","BootSourceOverrideMode":"UEFI"}`
	t.Run("an override is taken, shown, and spent by a boot", func(t *testing.T) {
		s := with(shown)
		s.wantStatus("PATCH Once", s.send("PATCH", sysAt, once), forms.Done)
		s.holds("armed", sysAt, `"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"`, true)
		on := s.m.Do(machine.Command{From: operator, Act: machine.Power{Computer: "host", Op: machine.On}})
		if on.Outcome != machine.Applied {
			t.Fatalf("power on = %+v", on)
		}
		s.clk.Advance(time.Minute)
		s.holds("spent", sysAt, `"BootSourceOverrideEnabled":"Disabled","BootSourceOverrideTarget":"None"`, true)
	})
	t.Run("it has no next boot to take", func(t *testing.T) {
		s := with(shown)
		s.wantStatus("PATCH BootNext", s.send("PATCH", sysAt, `{"Boot":{"BootNext":"B1"}}`), forms.NotWritable)
	})
	t.Run("a system that shows no override takes and grows none", func(t *testing.T) {
		s := with(`{"StopBootOnFault":"Never"}`)
		s.wantStatus("PATCH Once", s.send("PATCH", sysAt, once), forms.NotWritable)
		s.holds("as captured", sysAt, "BootSourceOverride", false)
	})
}
