// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/redfish"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	sys1          = "/redfish/v1/Systems/1"
	sys2          = "/redfish/v1/Systems/2"
	reset1        = sys1 + "/Actions/ComputerSystem.Reset"
	reset2        = sys2 + "/Actions/ComputerSystem.Reset"
	sys3          = "/redfish/v1/Systems/3"
	reset3        = sys3 + "/Actions/ComputerSystem.Reset"
	syslog        = "/redfish/v1/Managers/1/Oem/Vendor/Syslog"
	biosLive      = sys1 + "/Bios"
	biosPending   = sys1 + "/Bios/Settings"
	updateService = "/redfish/v1/UpdateService"
	inventory     = updateService + "/FirmwareInventory"
	pushURI       = updateService + "/upload"
	multiURI      = updateService + "/MultipartUpload"
	simpleURI     = updateService + "/Actions/UpdateService.SimpleUpdate"
	bootPause     = 30 * time.Second
)

// Pointers into the system body.
const (
	target  = "/Boot/BootSourceOverrideTarget"
	enabled = "/Boot/BootSourceOverrideEnabled"
	mode    = "/Boot/BootSourceOverrideMode"
	tag     = "/AssetTag"
	power   = "/PowerState"
	locate  = "/LocationIndicatorActive"
	host    = "/HostName"
	uefi    = "/Boot/UefiTargetBootSourceOverride"
)

// The ResetTypes each system advertises: the first the eight a BMC may list, the second one the model
// carries out and one it does not.
var (
	advertised1 = []string{"On", "ForceOff", "GracefulShutdown", "GracefulRestart", "ForceRestart", "Nmi", "ForceOn",
		"PowerCycle"}
	advertised2 = []string{"PushPowerButton", "FullPowerCycle"}
)

// systemBody is a system resource advertising resets; nil advertises none inline.
func systemBody(path string, resets []string) string {
	list := ""
	if resets != nil {
		b, _ := json.Marshal(resets)
		list = `,"ResetType@Redfish.AllowableValues":` + string(b)
	}
	return `{"@odata.id":"` + path + `","Id":"x","AssetTag":"","HostName":"","PowerState":"On",` +
		`"LocationIndicatorActive":false,"Boot":{"BootSourceOverrideEnabled":"Disabled",` +
		`"BootSourceOverrideEnabled@Redfish.AllowableValues":["Disabled","Once","Continuous"],` +
		`"BootSourceOverrideTarget":"None",` +
		`"BootSourceOverrideTarget@Redfish.AllowableValues":["None","Pxe","Hdd","Cd","BiosSetup"],` +
		`"BootSourceOverrideMode":"UEFI","BootSourceOverrideMode@Redfish.AllowableValues":["Legacy","UEFI"],` +
		`"UefiTargetBootSourceOverride":""},` +
		`"Actions":{"#ComputerSystem.Reset":{"target":"` + path + `/Actions/ComputerSystem.Reset"` + list + `}}}`
}

func allowing(allow, body string) controller.Resource {
	return controller.Resource{Status: 200, Header: []wire.Header{{Name: "Allow", Value: allow}}, Body: []byte(body)}
}

// writeTree is a captured tree with resources to write: two systems, an OEM manager resource of controller
// state, a BIOS resource whose settings object takes its writes, and an update service with every upload form.
func writeTree() captured {
	tree := treeWith(420)
	tree[sys1] = allowing("GET, PATCH", systemBody(sys1, advertised1))
	tree[sys2] = allowing("GET, PATCH", systemBody(sys2, advertised2))
	tree[sys3] = allowing("GET, PATCH", systemBody(sys3, nil))
	tree[syslog] = allowing("GET, PATCH", `{"@odata.id":"`+syslog+`","EnableSyslog":false,"SyslogPortNumber":514,`+
		`"SyslogServer":"","SyslogProtocol":"UDP","SyslogProtocol@Redfish.AllowableValues":["UDP","TCP"],`+
		`"Facility":null}`)
	tree[biosLive] = allowing("GET", `{"@odata.id":"`+biosLive+`","Attributes":{"QuietBoot":"Enabled"},`+
		`"@Redfish.Settings":{"SettingsObject":{"@odata.id":"`+biosPending+`"}}}`)
	tree[biosPending] = allowing("GET, PATCH", `{"@odata.id":"`+biosPending+
		`","Attributes":{"QuietBoot":"Enabled","BootMode":"UEFI","Banner":"x"}}`)
	tree[updateService] = allowing("GET", `{"@odata.id":"`+updateService+`","HttpPushUri":"`+pushURI+`",`+
		`"MultipartHttpPushUri":"`+multiURI+`","FirmwareInventory":{"@odata.id":"`+inventory+`"},`+
		`"Actions":{"#UpdateService.SimpleUpdate":{"target":"`+simpleURI+`"}}}`)
	tree[inventory] = allowing("GET", `{"@odata.id":"`+inventory+`","Members":[],"Members@odata.count":0}`)
	return tree
}

var properties = map[controller.Place]controller.WriteRule{
	{Path: sys1, Pointer: target}:                         {Class: controller.WriteBound},
	{Path: sys1, Pointer: enabled}:                        {Class: controller.WriteBound},
	{Path: sys1, Pointer: mode}:                           {Class: controller.WriteBound},
	{Path: sys1, Pointer: uefi}:                           {Class: controller.WriteBound},
	{Path: sys1, Pointer: tag}:                            {Class: controller.WriteStored},
	{Path: sys1, Pointer: power}:                          {ReadOnly: true},
	{Path: sys1, Pointer: "/Id"}:                          {Class: controller.WriteStored, ReadOnly: true},
	{Path: sys1, Pointer: locate}:                         {Class: controller.WriteEffect},
	{Path: syslog, Pointer: "/EnableSyslog"}:              {Class: controller.WriteStored},
	{Path: syslog, Pointer: "/SyslogPortNumber"}:          {Class: controller.WriteStored},
	{Path: syslog, Pointer: "/SyslogServer"}:              {Class: controller.WriteStored},
	{Path: syslog, Pointer: "/SyslogProtocol"}:            {Class: controller.WriteStored},
	{Path: syslog, Pointer: "/Facility"}:                  {Class: controller.WriteStored},
	{Path: syslog, Pointer: "/SyslogTag"}:                 {Class: controller.WriteStored},
	{Path: biosPending, Pointer: "/Attributes/QuietBoot"}: {Class: controller.WriteStored},
	{Path: biosPending, Pointer: "/Attributes/BootMode"}:  {Class: controller.WriteBound},
	{Path: biosPending, Pointer: "/Attributes/Banner"}:    {Class: controller.WriteStored},
}

var computers = map[string]string{sys1: "host", sys2: "host2", sys3: "host3", biosPending: "host"}

// bindCall is the call a binder was given.
type bindCall struct {
	path  string
	props []controller.Property
}

// recBinder carries the boot override to the machine's boot request, as the binding does, and records each call.
// It carries nothing for the UEFI target, as a binding that has no act for a property.
type recBinder struct {
	mu    sync.Mutex
	calls []bindCall
}

func (b *recBinder) Act(path string, props []controller.Property, _ machine.Instant) machine.Act {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, bindCall{path, slices.Clone(props)})
	boot := machine.Boot{Computer: computers[path]}
	for _, p := range props {
		var s string
		_ = json.Unmarshal(p.Value, &s)
		switch p.Pointer {
		case uefi:
			return nil
		case target, "/Attributes/BootMode":
			boot.Target = s
		case mode:
			boot.Mode = s
		case enabled:
			boot.Continuous = s == "Continuous"
		}
	}
	return boot
}

func (b *recBinder) called() []bindCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

func refusalOf(status int, form profile.Form, message string) profile.Value[profile.Refusal] {
	return profile.Value[profile.Refusal]{V: profile.Refusal{Status: status, Form: form, Message: message}}
}

// Two families' answers to writes, every status and message distinct within one, so no answer passes for another.
var (
	formsA = profile.Writes{
		Done:        refusalOf(200, profile.Redfish, "Success"),
		NotReady:    refusalOf(503, profile.Redfish, "ServiceTemporarilyUnavailable"),
		Lockdown:    refusalOf(423, profile.Redfish, "OperationNotAllowed"),
		NotWritable: refusalOf(400, profile.Redfish, "PropertyNotWritable"),
		NotInList:   refusalOf(400, profile.Redfish, "PropertyValueNotInList"),
		TypeError:   refusalOf(400, profile.Redfish, "PropertyValueTypeError"),
		Format:      refusalOf(400, profile.Redfish, "PropertyValueFormatError"),
		Malformed:   refusalOf(400, profile.Redfish, "MalformedJSON"),
		Unsupported: refusalOf(400, profile.Redfish, "ActionNotSupported"),
		Machine:     refusalOf(409, profile.Redfish, "ResourceInUse"),
		Exists:      refusalOf(400, profile.Redfish, "ResourceAlreadyExists"),
		Missing:     refusalOf(400, profile.Redfish, "PropertyMissing"),
		Limit:       refusalOf(400, profile.Redfish, "CreateLimitReachedForResource"),
		Annotated:   profile.Value[bool]{V: true},
	}
	formsB = profile.Writes{
		Done:        refusalOf(204, profile.Empty, ""),
		NotReady:    refusalOf(503, profile.Redfish, "ServiceInUnknownState"),
		Lockdown:    refusalOf(405, profile.Redfish, "OperationNotAllowed"),
		NotWritable: refusalOf(403, profile.Redfish, "PropertyNotWritable"),
		NotInList:   refusalOf(422, profile.Redfish, "PropertyValueNotInList"),
		TypeError:   refusalOf(400, profile.Redfish, "PropertyValueTypeError"),
		Format:      refusalOf(413, profile.Redfish, "PropertyValueFormatError"),
		Malformed:   refusalOf(415, profile.Redfish, "MalformedJSON"),
		Unsupported: refusalOf(501, profile.Redfish, "ActionNotSupported"),
		Machine:     refusalOf(500, profile.Redfish, "GeneralError"),
		Exists:      refusalOf(409, profile.Redfish, "ResourceAlreadyExists"),
		Missing:     refusalOf(406, profile.Redfish, "PropertyMissing"),
		Limit:       refusalOf(507, profile.Redfish, "CreateLimitReachedForResource"),
	}
)

// family is one family's session rules and write answers.
type family struct {
	name  string
	rules sessionRules
	forms profile.Writes
}

var families = []family{{"A", rulesA, formsA}, {"B", rulesB, formsB}}

// wrig drives a modelled controller on a scripted machine and a driven clock.
type wrig struct {
	*rig
	m       *machinetest.Machine
	spy     relaySpy
	f       family
	outcome machine.Outcome // how the machine answers every command; applied unless a test says otherwise
	pulses  int
	binder  *recBinder
}

const relayedWrite = "/redfish/v1/Chassis/RELAY_1"

func writeRig(t *testing.T, f family, opts ...controller.Option) *wrig {
	t.Helper()
	return writeRigOn(t, f, writeTree(), opts...)
}

func writeRigOn(t *testing.T, f family, tree captured, opts ...controller.Option) *wrig {
	t.Helper()
	return writeRigWith(t, f, direct, tree, opts...)
}

// writeRigWith is writeRigOn answering errors in errs' form.
func writeRigWith(t *testing.T, f family, errs profile.Errors, tree captured, opts ...controller.Option) *wrig {
	t.Helper()
	clk := clock.NewDriven(epoch)
	w := &wrig{f: f, outcome: machine.Applied, binder: &recBinder{}}
	w.m = machinetest.New(clk, map[statekey.Key]machine.Value{"host.power": ok("On"), "host2.power": ok("On")})
	w.m.Script(w.script)
	w.spy = relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
		return controller.Answer{Status: 200, Body: []byte("relayed")}
	})}
	all := append([]controller.Option{
		controller.WithSessions(sessionsFrom([]byte("seed-writes-"+f.name),
			[]controller.Account{admin, admin2, viewer, operator, roleless, auditor}, f.rules)),
		relaying(func(p string) bool { return p == relayedWrite || strings.HasPrefix(p, relayedWrite+"/") },
			w.spy),
		controller.WithWrites(withReset(writesWith(f.forms, w.binder))), controller.WithBootTime("bmc", bootPause),
	}, opts...)
	sim, err := controller.New(tree, errs, w.m, clk, all...)
	if err != nil {
		t.Fatal(err)
	}
	w.rig = &rig{t: t, sim: sim, clk: clk}
	return w
}

// Accounts whose roles may and may not write.
var (
	operator = controller.Account{UserName: "operator-d", Password: "pw-d-2345", RoleID: "Operator"}
	roleless = controller.Account{UserName: "nobody-e", Password: "pw-e-6789", RoleID: ""}
	auditor  = controller.Account{UserName: "auditor-f", Password: "pw-f-0246", RoleID: "Auditor"}
)

// acting is a behaviour that only carries bound writes to the machine: it shows nothing, judges nothing and takes no
// action.
type acting struct{ *recBinder }

func (acting) Shown(string, []byte, machine.Instant) []controller.Property { return nil }

func (acting) Check(string, controller.Property, machine.Instant) controller.Verdict {
	return controller.Unjudged
}

func (acting) Action(string, []controller.Property, machine.Instant) controller.ActionOutcome {
	return controller.ActionOutcome{}
}

func (acting) Form(string, string, []controller.Property, machine.Instant) controller.ActionOutcome {
	return controller.ActionOutcome{}
}

func (acting) Sole(string, []controller.Property) (sole, other string) { return "", "" }

// writesWith are the write rig's writes, whose behaviour is b's acts alone, or none for a nil b.
func writesWith(forms profile.Writes, b *recBinder) controller.Writes {
	w := controller.Writes{Properties: properties, Settings: map[string]string{biosLive: biosPending},
		Systems: computers, Forms: forms}
	if b != nil {
		w.Behaviour = acting{b}
	}
	return w
}

// withReset is w running the reset capability with the DMTF acts, as a write rig does unless a test gives its own writes.
func withReset(w controller.Writes) controller.Writes {
	w.Resets = resetSet(nil)
	return w
}

// resetSet is the reset capability over the write tree's systems, the acts of its ResetTypes given over the defaults.
func resetSet(acts map[string]platform.ResetAct) controller.Behaviour {
	set, err := capability.New(capability.Context{ID: "bmc", Source: writeTree(), Systems: computers},
		platform.Capabilities{Reset: &platform.Reset{Acts: acts}})
	if err != nil {
		panic(err)
	}
	return set
}

func (w *wrig) script(c machine.Command, now machine.Instant) (machine.Result, []machine.Change) {
	if w.outcome != machine.Applied {
		return machine.Result{Outcome: w.outcome}, nil
	}
	switch a := c.Act.(type) {
	case machine.Power:
		return machine.Result{Outcome: machine.Applied},
			[]machine.Change{{Key: statekey.Region(a.Computer, statekey.PowerRegion), Value: ok(string(a.Op))}}
	case machine.Reset:
		return machine.Result{Outcome: machine.Applied},
			[]machine.Change{{Key: statekey.Region(a.Target, statekey.PowerRegion), Value: ok(string(a.Class))}}
	case machine.Boot:
		return machine.Result{Outcome: machine.Applied},
			[]machine.Change{{Key: statekey.Region(a.Computer, statekey.BootTarget), Value: ok(a.Target)}}
	case machine.WriteSlot:
		return machine.Result{Outcome: machine.Applied},
			[]machine.Change{{Key: statekey.Slot(a.Component, a.Firmware, a.Slot), Value: ok(a.Version)}}
	case machine.Together:
		var all []machine.Change
		for _, one := range a.Acts {
			res, changes := w.script(machine.Command{From: c.From, Act: one}, now)
			if res.Outcome != machine.Applied {
				return res, nil
			}
			all = append(all, changes...)
		}
		return machine.Result{Outcome: machine.Applied}, all
	}
	return machine.Result{Outcome: machine.Invalid}, nil
}

// after moves the node clock on by d and has the machine publish, so its snapshots stand at the new instant.
func (w *wrig) after(d time.Duration) {
	w.clk.Advance(d)
	w.pulses++
	w.m.Publish(ticked, machine.Change{Key: "q:pulse", Value: ok(strconv.Itoa(w.pulses))})
}

// write sends a write whose body is given as JSON, parsed as the view parses it, with the admin's Basic
// credentials unless h names others.
func (w *wrig) write(method, path, body string, h ...wire.Header) controller.Answer {
	w.t.Helper()
	return w.writeAs(method, path, []byte(body), handed(w.t, body), h...)
}

func (w *wrig) writeAs(method, path string, body []byte, parsed *controller.Write, h ...wire.Header) controller.Answer {
	w.t.Helper()
	if h == nil {
		h = []wire.Header{basicFor(admin)}
	}
	return w.send(method, path, body, parsed, h)
}

// send hands the controller a request bearing exactly h.
func (w *wrig) send(method, path string, body []byte, parsed *controller.Write, h []wire.Header) controller.Answer {
	w.t.Helper()
	return w.sim.Do(context.Background(), &controller.Request{Method: method, Path: path, Header: h, Body: body,
		Write: parsed})
}

// handed is body as the view hands it over, parsed by the view's own rule; the test's own bodies always pass it.
func handed(t *testing.T, body string) *controller.Write {
	t.Helper()
	sets, ok := redfish.ReadPatch([]byte(body))
	if !ok {
		t.Fatalf("test body %.80q is refused by the view's parse", body)
	}
	return &controller.Write{Props: sets}
}

func (w *wrig) read(path string) controller.Answer {
	w.t.Helper()
	got := w.do("GET", path, "", basicFor(admin))
	if got.Status != 200 {
		w.t.Fatalf("GET %s = %d %q, want 200", path, got.Status, got.Body)
	}
	return got
}

// valueAt is the JSON text at pointer in a's body, numbers as their decimal text, and whether it is there.
func valueAt(t *testing.T, a controller.Answer, pointer string) (string, bool) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.Body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("body %q: %v", a.Body, err)
	}
	for _, seg := range strings.Split(pointer, "/")[1:] {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		obj, isObj := v.(map[string]any)
		if !isObj {
			return "", false
		}
		if v, isObj = obj[seg]; !isObj {
			return "", false
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

// wantAt fails unless the resource at path reads, at each pointer of the pairs, the value after it.
func (w *wrig) wantAt(what, path string, pairs ...string) {
	w.t.Helper()
	a := w.read(path)
	for i := 0; i+1 < len(pairs); i += 2 {
		if got, held := valueAt(w.t, a, pairs[i]); !held || got != pairs[i+1] {
			w.t.Errorf("%s: %s#%s reads %s (%v), want %s", what, path, pairs[i], got, held, pairs[i+1])
		}
	}
}

// info is one extended message of a refusal.
type info struct {
	MessageID   string   `json:"MessageId"`
	MessageArgs []string `json:"MessageArgs"`
}

// wantForm fails unless got is the family answer f. A property's refusal, given with args whose last names the
// property, must carry exactly those arguments, and in an annotated family stand under the property's own key
// with no error object.
func (w *wrig) wantRefusal(what string, got controller.Answer, f profile.Value[profile.Refusal], args ...string) {
	w.t.Helper()
	want := f.V
	if got.Status != want.Status {
		w.t.Errorf("%s: %s = %d %q, want %d (%s)", w.f.name, what, got.Status, got.Body, want.Status, want.Message)
		return
	}
	if want.Form == profile.Empty {
		if len(got.Body) != 0 {
			w.t.Errorf("%s: %s body %q, want none", w.f.name, what, got.Body)
		}
		return
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(got.Body, &body); err != nil {
		w.t.Errorf("%s: %s body %q: %v", w.f.name, what, got.Body, err)
		return
	}
	raw := body["error"]
	var infos []info
	if len(args) > 0 && w.f.forms.Annotated.V {
		key := strings.TrimPrefix(args[len(args)-1], "/") + "@Message.ExtendedInfo"
		if _, has := body["error"]; has || len(body) != 1 {
			w.t.Errorf("%s: %s body %q, want only %s", w.f.name, what, got.Body, key)
			return
		}
		raw = body[key]
	} else {
		var e map[string]json.RawMessage
		_ = json.Unmarshal(raw, &e)
		raw = e["@Message.ExtendedInfo"]
	}
	if err := json.Unmarshal(raw, &infos); err != nil || len(infos) != 1 {
		w.t.Errorf("%s: %s body %q, want one extended message", w.f.name, what, got.Body)
		return
	}
	if !strings.HasSuffix(infos[0].MessageID, "."+want.Message) {
		w.t.Errorf("%s: %s message %s, want %s", w.f.name, what, infos[0].MessageID, want.Message)
	}
	if len(args) > 0 && !slices.Equal(infos[0].MessageArgs, args) {
		w.t.Errorf("%s: %s arguments %q, want %q", w.f.name, what, infos[0].MessageArgs, args)
	}
}

// wantDown fails unless got is no answer at all: the controller down while it boots.
func (w *wrig) wantDown(what string, got controller.Answer) {
	w.t.Helper()
	if !got.Unanswered || got.Status != 0 || len(got.Body) != 0 {
		w.t.Errorf("%s: %s = %d %q, want no answer while the controller boots", w.f.name, what, got.Status, got.Body)
	}
}

// wantNotReady fails unless got is the family's answer to a write sent while the controller boots.
func (w *wrig) wantNotReady(what string, got controller.Answer) {
	w.t.Helper()
	if got.Unanswered {
		w.t.Errorf("%s: %s unanswered, want the family's not-ready answer", w.f.name, what)
		return
	}
	w.wantRefusal(what, got, w.f.forms.NotReady)
}

// wantDone fails unless got is the family's answer to an applied write.
func (w *wrig) wantDone(what string, got controller.Answer) {
	w.t.Helper()
	w.wantRefusal(what, got, w.f.forms.Done)
}

// ownReset is the command a reset of the controller gives the machine.
var ownReset = machine.Reset{Target: "bmc", Class: machine.ControllerReset}

// wantNoCommand fails if the machine was given any command.
func (w *wrig) wantNoCommand(what string) {
	w.t.Helper()
	if cs := w.m.Commands(); len(cs) != 0 {
		w.t.Errorf("%s: the machine was given %+v, want nothing", what, cs)
	}
}

// wantCommands fails unless the machine was given exactly acts, each from this controller, in order.
func (w *wrig) wantCommands(what string, acts ...machine.Act) {
	w.t.Helper()
	var want []machine.Command
	for _, a := range acts {
		want = append(want, machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"}, Act: a})
	}
	if got := w.m.Commands(); !slices.EqualFunc(got, want, func(a, b machine.Command) bool {
		return a.From == b.From && reflect.DeepEqual(a.Act, b.Act)
	}) {
		w.t.Errorf("%s: the machine was given %+v, want %+v", what, got, want)
	}
}

// wantUnmodelled fails unless the controller lists exactly want.
func (w *wrig) wantUnmodelled(what string, want ...controller.UnmodelledWrite) {
	w.t.Helper()
	if got := w.sim.Unmodelled(); !slices.Equal(got, want) {
		w.t.Errorf("%s: unmodelled writes %+v, want %+v", what, got, want)
	}
}

// wantStore fails unless the configuration store holds exactly want.
func (w *wrig) wantStore(what string, want ...controller.StoredValue) {
	w.t.Helper()
	got := w.sim.Save().Store
	if !slices.EqualFunc(got, want, func(a, b controller.StoredValue) bool {
		return a.Place == b.Place && string(a.Value) == string(b.Value)
	}) {
		w.t.Errorf("%s: the store holds %+v, want %+v", what, got, want)
	}
}

func kept(path, pointer, value string) controller.StoredValue {
	return controller.StoredValue{Place: controller.Place{Path: path, Pointer: pointer}, Value: json.RawMessage(value)}
}

// forFamilies runs check once for each family, on a fresh write rig.
func forFamilies(t *testing.T, check func(f family, w *wrig)) {
	t.Helper()
	for _, f := range families {
		check(f, writeRig(t, f))
	}
}
