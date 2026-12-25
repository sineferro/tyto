// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"maps"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

// refused fails unless New refuses caps over src in the package's one error, without a panic.
func refused(t *testing.T, what string, src neutral, caps platform.Capabilities) {
	t.Helper()
	if s, err := capability.New(over(src), caps); !errors.Is(err, capability.ErrConfig) || s != nil {
		t.Errorf("%s: New = %v, %v; want refused", what, s, err)
	}
}

// Two capabilities that claim one place are refused; two on one resource at places apart each keep their own, the
// resource showing what both show, and each judging and acting on its own properties.
func TestSharedResource(t *testing.T) {
	caps := full()
	caps.PostCode = &platform.PostCode{Resource: "{system}", Pointer: "/Boot/BootOrder", Off: "00", Init: []string{"I1"}}
	src := capture()
	src[sysAt] = src[sysAt][:len(src[sysAt])-1] + `,"PostCode":"B0"}`
	caps.PostCode.Pointer = "/Boot/BootSourceOverrideTarget"
	refused(t, "a post code at the override's target", src, caps)
	caps.PostCode.Pointer = "/PostCode"
	whole := caps
	whole.StoredSettings, whole.PostCode = &platform.StoredSettings{Resources: []string{"{system}"}}, nil
	refused(t, "the system's settings stored whole, over the boot override", src, whole)
	s := built(t, over(src), caps)
	got := shownAt(s, sysAt, snapOf(map[statekey.Key]string{"host.power": statekey.PowerOff,
		statekey.Region("host", statekey.BootTarget): "Cd"}))
	if got["/PostCode"] != `"00"` || got["/Boot/BootSourceOverrideTarget"] != `"Cd"` {
		t.Errorf("the system shows %v, want the post code and the override both", got)
	}
	if v := s.Check(sysAt, prop("/Boot/BootNext", `"B9"`), nil); v != controller.NotInList {
		t.Errorf("the override's next boot judged %v beside a post code, want not in list", v)
	}
	order := []controller.Property{prop("/Boot/BootOrder", `["B2","B1"]`)}
	if a, ok := s.Act(sysAt, order, snapOf(nil)).(machine.BootOrder); !ok ||
		len(a.Entries) != 2 {
		t.Errorf("the order acts %+v beside a post code", a)
	}
}

// New refuses parameters it cannot run, though the platform's checks are skipped: no codes, no modes, an identity
// or a password stored, a reset act or a protocol no one names.
func TestNewHolds(t *testing.T) {
	for what, change := range map[string]func(*platform.Capabilities){
		"no init codes": func(c *platform.Capabilities) { c.PostCode.Init = nil },
		"no mirrored modes": func(c *platform.Capabilities) {
			c.MirroredBootOrder.Modes = nil
		},
		"an account stored": func(c *platform.Capabilities) {
			c.StoredSettings.Resources = []string{accountAt}
		},
	} {
		caps := full()
		change(&caps)
		refused(t, what, capture(), caps)
	}
}

// With no settings object named, the one the capture links must sit below the system or the settings resource and
// be another resource than it; the settings may sit on the system itself, or under a manager.
func TestSettingsObject(t *testing.T) {
	linking := func(at, object string) neutral {
		src := capture()
		src[at] = `{"@Redfish.Settings":{"SettingsObject":{"@odata.id":"` + object + `"}},"Attributes":{"Mode":"Fast"},` +
			`"Settings":{"Count":3}}`
		return src
	}
	staged := func(st platform.StagedSettings) platform.Capabilities {
		return platform.Capabilities{StagedSettings: &st}
	}
	refused(t, "an object elsewhere", linking(biosAt, "/redfish/v1/Elsewhere"), staged(platform.StagedSettings{}))
	refused(t, "an object that is the BIOS", linking(biosAt, biosAt), staged(platform.StagedSettings{}))
	built(t, over(linking(biosAt, sysAt+"/Pending")), staged(platform.StagedSettings{}))

	onSystem := linking(sysAt, sysAt+"/SD")
	onSystem[sysAt+"/SD"] = `{"Settings":{}}`
	s := built(t, over(onSystem), staged(platform.StagedSettings{Resource: "{system}", Attributes: "/Settings"}))
	if !maps.Equal(s.Settings(), map[string]string{sysAt: sysAt + "/SD"}) {
		t.Errorf("settings on the system: %v", s.Settings())
	}
	if v := s.Check(sysAt+"/SD", prop("/Settings/Count", `"x"`), nil); v != controller.TypeError {
		t.Errorf("a count staged as text is judged %v, want a type error", v)
	}
	underManager := linking(mgrAt+"/Config", mgrAt+"/Config/SD")
	underManager[mgrAt+"/Config/SD"] = `{"Attributes":{}}`
	m := built(t, over(underManager), staged(platform.StagedSettings{Resource: "{manager}/Config"}))
	if !maps.Equal(m.Settings(), map[string]string{mgrAt + "/Config": mgrAt + "/Config/SD"}) {
		t.Errorf("settings under the manager: %v", m.Settings())
	}
}

// Virtual media reads the slots of the collection named, or the system's; takes every DMTF protocol by its URL
// rule; and, where the protocol is optional, takes one an image's scheme names.
func TestMediaParameters(t *testing.T) {
	src := capture()
	src[sysAt] = `{"Boot":{},"Bios":{"@odata.id":"` + biosAt + `"},"Links":{"ManagedBy":[{"@odata.id":"` + mgrAt + `"}]}}`
	caps := full()
	refused(t, "no collection, none linked", src, caps)
	caps.VirtualMedia = &platform.VirtualMedia{Protocols: []string{"HTTPS", "NFS", "FTP", "SFTP", "SCP", "TFTP"},
		Collection: "{manager}/Media"}
	caps.StagedSettings = nil
	s := built(t, over(src), caps)
	for _, c := range []struct {
		image, protocol string
		want            controller.Verdict
	}{
		{"https://images.example/x.iso", "HTTPS", controller.Passed}, {"nfs://share.example/x.iso", "NFS", controller.Passed},
		{"ftp://files.example/x.iso", "FTP", controller.Passed}, {"sftp://files.example/x.iso", "SFTP", controller.Passed},
		{"scp://files.example/x.iso", "SCP", controller.Passed}, {"tftp://files.example/x.iso", "TFTP", controller.Passed},
		{"http://images.example/x.iso", "HTTPS", controller.FormatError},
		{"http://images.example/x.iso", "HTTP", controller.NotInList},
	} {
		got := s.Action(insertAt, []controller.Property{prop("/Image", `"`+c.image+`"`),
			prop("/TransferProtocolType", `"`+c.protocol+`"`)}, nil)
		if got.Verdict != c.want || got.Address != (c.want == controller.FormatError) {
			t.Errorf("insert %s over %s: %+v, want %v", c.image, c.protocol, got, c.want)
		}
	}
	image := []controller.Property{prop("/Image", `"https://images.example/x.iso"`)}
	if got := s.Action(insertAt, image, nil); got.Verdict != controller.Malformed {
		t.Errorf("an insert of no protocol where one is required: %+v", got)
	}
	caps.VirtualMedia.ProtocolOptional = true
	o := built(t, over(src), caps)
	if got := o.Action(insertAt, image, nil); got.Verdict != controller.Passed ||
		string(got.Keep[1].Value) != `"HTTPS"` {
		t.Errorf("an insert of no protocol where it is optional: %+v, want HTTPS taken from the scheme", got)
	}
	if got := o.Action(insertAt, []controller.Property{prop("/Image", `"gopher://x/y"`)}, nil); got.Verdict !=
		controller.FormatError || !got.Address {
		t.Errorf("an insert whose scheme names no protocol taken: %+v", got)
	}
}

// A mirrored boot order may name no mode and no device rule, and may show its entries at another pointer than the
// one written.
func TestMirroredParameters(t *testing.T) {
	src := capture()
	src[orderAt] = `{"Order":["Net:Card","Disk:Two"],"Shown":["Net:Card","Disk:Two"],"Mode":"UEFI"}`
	caps := full()
	caps.MirroredBootOrder = &platform.MirroredBootOrder{Resource: "{system}/Oem/Example/Order", Pointer: "/Order",
		ShowPointer: "/Shown", Modes: []string{"UEFI"}}
	s := built(t, over(src), caps)
	if _, bound := s.Properties()[controller.Place{Path: orderAt, Pointer: "/Mode"}]; bound {
		t.Error("a mode bound with no mode pointer named")
	}
	act, _ := s.Act(orderAt, []controller.Property{prop("/Order", `["Disk:Two"]`)}, snapOf(nil)).(machine.Stage)
	if _, reordered := act.Settings[statekey.BootEntries]; reordered || act.Settings["Order/Order"] != `["Disk:Two","Net:Card"]` {
		t.Errorf("acts %+v, want the entries staged and no option reordered with no device rule", act.Settings)
	}
	got := shownAt(s, orderAt, snapOf(map[statekey.Key]string{statekey.Setting("host",
		"Order/Order"): `["Disk:Two","Net:Card"]`}))
	if got["/Shown"] != `["Disk:Two","Net:Card"]` || got["/Order"] != "" {
		t.Errorf("shown %v, want the entries at the show pointer alone", got)
	}
}

// Set.Writes is the base write path with the set's classes under the base's, its settings and resets, and its code
// where it acts; a set that only stores gives no behaviour.
func TestWrites(t *testing.T) {
	keep := controller.Place{Path: logAt, Pointer: "/Server"}
	base := controller.Writes{Properties: map[controller.Place]controller.WriteRule{keep: {}},
		Forms: forms, Manager: "/redfish/v1/Managers/ctl"}
	w := built(t, over(capture()), full()).Writes(base)
	if w.Manager != base.Manager || w.Properties[keep].Class != controller.WriteEffect ||
		w.Behaviour == nil || w.Resets == nil || w.Settings[biosAt] != pendingAt {
		t.Errorf("writes %+v, want the base's with the set's over them, the base's classes first", w)
	}
	storing := built(t, over(capture()), platform.Capabilities{StoredSettings: &platform.StoredSettings{
		Pointers: []platform.StoredPointer{{Pointer: policyAt, Kind: "boolean"}}}}).Writes(base)
	if storing.Behaviour != nil || storing.Resets != nil || len(storing.Properties) != 2 {
		t.Errorf("a storing set's writes %+v, want its classes and no code", storing)
	}
}

// A set that only resets carries out the resets of the systems it was built over, and is no family code: it leaves
// every other write and action as the base answers it.
func TestWritesResetAlone(t *testing.T) {
	base := controller.Writes{Systems: map[string]string{sysAt: "other", "/redfish/v1/Systems/2": "host2"}}
	w := built(t, over(capture()), platform.Capabilities{Reset: &platform.Reset{}}).Writes(base)
	if w.Resets == nil || w.Behaviour != nil {
		t.Errorf("a resetting set's writes: resets %v, behaviour %v; want the resets alone", w.Resets, w.Behaviour)
	}
	if !maps.Equal(w.Systems, over(capture()).Systems) {
		t.Errorf("systems %v, want those the resets act on, %v", w.Systems, over(capture()).Systems)
	}
	if w := built(t, over(capture()), platform.Capabilities{BootOrder: &platform.BootOrder{}}).Writes(base); w.Resets != nil ||
		!maps.Equal(w.Systems, base.Systems) {
		t.Errorf("a set with no reset gives resets %v and systems %v, want none and the base's", w.Resets, w.Systems)
	}
}
