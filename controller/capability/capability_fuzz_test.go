// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
)

// places are the properties the fuzzer writes, by path and pointer: the neutral capture's boot properties, its staged
// settings, the resource mirroring its boot order, and the settings that take its boot.
var places = [][2]string{
	{sysAt, "/Boot/BootSourceOverrideEnabled"}, {sysAt, "/Boot/BootSourceOverrideMode"},
	{sysAt, "/Boot/BootNext"}, {sysAt, "/Boot/BootOrder"},
	{pendingAt, "/Attributes/Flag"}, {pendingAt, "/Attributes/Count"},
	{pendingAt, "/Attributes/Opt"}, {pendingAt, "/Attributes/Mode"},
	{pendingAt, "/Attributes/Label"}, {orderAt, "/Mode"},
	{orderAt, "/Order"},
	{settingsAt, bootAt}, {settingsAt, targetAt}, {settingsAt, nextAt},
}

// neutralSet is the neutral capture's capabilities over it.
func neutralSet(t testing.TB) *capability.Set {
	src, caps := capture(), full()
	src[settingsAt], caps.BootOverride.Settings, caps.BootOrder.Settings = `{}`, settingsAt, settingsAt
	s, err := capability.New(over(src), caps)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// FuzzCheck judges any JSON value at each place: a value passed stages JSON the bodies can show, or a boot mode.
func FuzzCheck(f *testing.F) {
	for _, v := range []string{`"Once"`, `"12"`, `"abc"`, `true`, `"false"`, `null`, `["Boot0001"]`, `["UEFI","Legacy"]`,
		`{"a":1}`, `-1.5e3`, `"\u0000"`, `[]`} {
		for i := range places {
			f.Add(i, v)
		}
	}
	m := neutralSet(f)
	f.Fuzz(func(t *testing.T, i int, value string) {
		if i < 0 || i >= len(places) || !json.Valid([]byte(value)) || value == "" {
			return
		}
		at := places[i]
		p := controller.Property{Pointer: at[1], Value: json.RawMessage(value)}
		if m.Check(at[0], p, nil) != controller.Passed || at[0] == sysAt {
			return
		}
		act := m.Act(at[0], []controller.Property{p}, emptySnap{})
		if boot, ok := act.(machine.Boot); ok && at[0] == settingsAt && boot.Order == nil {
			return
		}
		stage, ok := act.(machine.Stage)
		if !ok {
			t.Fatalf("a passed write to %s staged nothing", at[0])
		}
		for name, v := range stage.Settings {
			if name == statekey.BootMode {
				if v == "" {
					t.Fatalf("%s %s = %s staged an empty boot mode", at[0], at[1], value)
				}
				continue
			}
			if !json.Valid([]byte(v)) {
				t.Fatalf("%s %s = %s staged %s as %q, no JSON", at[0], at[1], value, name, v)
			}
		}
	})
}

// FuzzChoice writes any JSON value to a choice, at a resource and at an action: one that passes stages a value the choice has,
// and shows as it was written once it is active.
func FuzzChoice(f *testing.F) {
	at := []string{"/Mode", "/Link", "/LinkText"}
	for _, v := range []string{`"Plain"`, `"Pl\u0061in"`, `"true"`, `true`, `null`, `"\u0000"`, `{}`} {
		for i := range at {
			f.Add(i, v)
		}
	}
	s := cardSet(f)
	values := map[string][]string{"mode": {"Smart", "Plain"}, "link": {"false", "true"}}
	f.Fuzz(func(t *testing.T, i int, value string) {
		if i < 0 || i >= len(at) || value == "" || !json.Valid([]byte(value)) {
			return
		}
		p := []controller.Property{{Pointer: at[i], Value: json.RawMessage(value)}}
		if got := s.Action(setAt, p, nil); got.Verdict == controller.Passed && got.Act != s.Act(cardAt, p, nil) {
			t.Fatalf("a POST of %s = %+v, not what a PATCH does", value, got)
		}
		if s.Check(cardAt, p[0], nil) != controller.Passed {
			return
		}
		c, ok := s.Act(cardAt, p, nil).(machine.Choose)
		if !ok || c.Slot != statekey.Pending || !slices.Contains(values[c.Choice], c.Value) {
			t.Fatalf("%s = %s passed and does %+v", at[i], value, c)
		}
		shown := shownAt(s, cardAt, snapOf(map[statekey.Key]string{statekey.Slot("card", c.Choice, statekey.Active): c.Value}))
		var wrote, reads any
		if json.Unmarshal([]byte(value), &wrote) != nil || json.Unmarshal([]byte(shown[at[i]]), &reads) != nil || wrote != reads {
			t.Fatalf("%s = %s shows %s", at[i], value, shown[at[i]])
		}
	})
}

// FuzzAction inserts with any parameters: an insert passed attaches an image the controller can read, and keeps
// no credential.
func FuzzAction(f *testing.F) {
	f.Add(`"//share.example/a.iso"`, `"CIFS"`, `"user"`)
	f.Add(`"http://x/%zz"`, `"HTTP"`, `7`)
	f.Add(`"http:///x"`, `"NFS"`, `null`)
	f.Add(`7`, `["HTTP"]`, `"p"`)
	m := neutralSet(f)
	insert := insertAt
	f.Fuzz(func(t *testing.T, image, protocol, user string) {
		var props []controller.Property
		for ptr, v := range map[string]string{"/Image": image, "/TransferProtocolType": protocol, "/UserName": user} {
			if !json.Valid([]byte(v)) || v == "" {
				return
			}
			props = append(props, controller.Property{Pointer: ptr, Value: json.RawMessage(v)})
		}
		got := m.Action(insert, props, nil)
		if got.Verdict != controller.Passed {
			return
		}
		media, ok := got.Act.(machine.Media)
		if !ok || media.Image == "" {
			t.Fatalf("an insert passed with %+v", got.Act)
		}
		for _, k := range got.Keep {
			if !json.Valid(k.Value) || k.Pointer != "/Image" && k.Pointer != "/TransferProtocolType" {
				t.Fatalf("an insert kept %+v", k)
			}
		}
	})
}

// emptySnap is a machine holding nothing.
type emptySnap struct{ machine.Instant }

func (emptySnap) Value(statekey.Key) (machine.Value, bool) { return machine.Value{}, false }
