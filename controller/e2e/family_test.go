// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

const (
	slotPath = "/redfish/v1/Managers/1/VirtualMedia/VirtualMedia1"
	insertAt = slotPath + "/Actions/VirtualMedia.InsertMedia"
	ejectAt  = slotPath + "/Actions/VirtualMedia.EjectMedia"
	shownKey = "host.shown"
)

// famDouble is a family's behaviour code reduced to fixed answers: it shows a machine value at two places of the
// first system, judges the override mode by a table, and inserts media by an image parameter.
type famDouble struct {
	mu      sync.Mutex
	checked []string
	acted   []string
}

func (f *famDouble) Shown(path string, _ []byte, snap machine.Instant) []controller.Property {
	v, held := snap.Value(shownKey)
	if path != sys1 || !held {
		return nil
	}
	q, _ := json.Marshal(v.Text)
	return []controller.Property{{Pointer: "/HostName", Value: q}, {Pointer: "/Boot/Shown", Value: q}}
}

var verdicts = map[string]controller.Verdict{`"Legacy"`: controller.Passed, `"Odd"`: controller.NotInList,
	`3`: controller.Passed, `"Bent"`: controller.FormatError}

func (f *famDouble) Check(path string, p controller.Property, _ machine.Instant) controller.Verdict {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, path+"#"+p.Pointer)
	if p.Pointer != mode {
		return controller.Unjudged
	}
	return verdicts[string(p.Value)]
}

func (f *famDouble) Action(path string, props []controller.Property, _ machine.Instant) controller.ActionOutcome {
	f.mu.Lock()
	f.acted = append(f.acted, path)
	f.mu.Unlock()
	var image string
	for _, p := range props {
		if p.Pointer == "/Image" {
			_ = json.Unmarshal(p.Value, &image)
		}
	}
	switch image {
	case "", "unhandled":
		return controller.ActionOutcome{}
	case "bad":
		return controller.ActionOutcome{Verdict: controller.FormatError, Property: "Image"}
	case signedImage:
		return controller.ActionOutcome{Verdict: controller.FormatError, Property: "Image", Address: true}
	case "nothing":
		return controller.ActionOutcome{Verdict: controller.Passed}
	}
	q, _ := json.Marshal(image)
	return controller.ActionOutcome{Verdict: controller.Passed, Act: machine.Media{Computer: "host", Slot: "VirtualMedia1",
		Image: image}, Keep: []controller.StoredValue{{Place: controller.Place{Path: slotPath, Pointer: "/Image"}, Value: q}}}
}

func (*famDouble) Form(string, string, []controller.Property, machine.Instant) controller.ActionOutcome {
	return controller.ActionOutcome{}
}

func (*famDouble) Sole(string, []controller.Property) (sole, other string) { return "", "" }

// signedImage is an address that a family refuses, whose login is longer than what a refusal quotes.
var signedImage = "ftp://u:" + strings.Repeat(leak, 40) + "@files.invalid/a.iso?sig=" + leak

// hostPin pins the first system's host name.
type hostPin struct{}

func (hostPin) Over(path string, body []byte) ([]byte, []string) {
	if path != sys1 {
		return body, nil
	}
	return []byte(strings.Replace(string(body), `"HostName":""`, `"HostName":"pinned"`, 1)), []string{"/HostName"}
}

func (hostPin) Write(string, []controller.Property) bool { return false }

func (f *famDouble) calls() (checked, acted []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.checked), slices.Clone(f.acted)
}

// familyTree is the write tree with a virtual media slot that advertises its insert and not its eject.
func familyTree() captured {
	tree := writeTree()
	tree[slotPath] = allowing("GET, PATCH", `{"@odata.id":"`+slotPath+`","Inserted":false,"Image":null,`+
		`"Actions":{"#VirtualMedia.InsertMedia":{"target":"`+insertAt+`"}}}`)
	return tree
}

var familyProps = func() map[controller.Place]controller.WriteRule {
	out := map[controller.Place]controller.WriteRule{{Path: slotPath, Pointer: "/Image"}: {Class: controller.WriteActed}}
	for k, v := range properties {
		out[k] = v
	}
	return out
}()

// familyRig is a write rig whose controller has fam's behaviour code, on a machine that applies every act.
func familyRig(t *testing.T, f family, fam *famDouble) *wrig {
	t.Helper()
	w := writeRigOn(t, f, familyTree())
	ws := writesWith(f.forms, w.binder)
	ws.Properties, ws.Behaviour = familyProps, &carrying{w.binder, fam}
	binder := w.binder
	w = writeRigOn(t, f, familyTree(), controller.WithWrites(ws))
	w.binder = binder
	return w.takingMedia()
}

func TestFamilyShown(t *testing.T) {
	t.Run("what the family shows is written in its place, a place the body lacks added, as of the read", func(t *testing.T) {
		w := familyRig(t, families[0], &famDouble{})
		before := w.read(sys1)
		if _, held := valueAt(t, before, "/Boot/Shown"); held {
			t.Errorf("with nothing in the machine the body holds /Boot/Shown: %s", before.Body)
		}
		for i, text := range []string{"first", "second"} {
			w.m.Publish(ticked, machine.Change{Key: shownKey, Value: ok(text)})
			w.wantAt("shown "+strconv.Itoa(i), sys1, "/HostName", `"`+text+`"`, "/Boot/Shown", `"`+text+`"`)
		}
		w.wantAt("a place the family does not show", sys1, "/AssetTag", `""`)
	})
	t.Run("a pin wins over what the family shows", func(t *testing.T) {
		pins := hostPin{}
		fam := &famDouble{}
		w := writeRigOn(t, families[0], familyTree(), controller.WithPins(pins, false))
		ws := writesWith(families[0].forms, w.binder)
		ws.Properties, ws.Behaviour = familyProps, &carrying{w.binder, fam}
		w = writeRigOn(t, families[0], familyTree(), controller.WithPins(pins, false), controller.WithWrites(ws))
		w.m.Publish(ticked, machine.Change{Key: shownKey, Value: ok("shown")})
		w.wantAt("a pinned place", sys1, "/HostName", `"pinned"`)
		w.wantAt("an unpinned place", sys1, "/Boot/Shown", `"shown"`)
	})
}

func TestFamilyCheck(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			fam := &famDouble{}
			w := familyRig(t, f, fam)
			w.wantDone("a value the family passes though the capture would refuse its type",
				w.write("PATCH", sys1, `{"Boot":{"BootSourceOverrideMode":3}}`))
			w.wantRefusal("a value the family refuses as not in its list", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideMode":"Odd"}}`), f.forms.NotInList, "Odd", "Boot/BootSourceOverrideMode")
			w.wantRefusal("a value the family cannot read", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideMode":"Bent"}}`), f.forms.Format, "Bent", "Boot/BootSourceOverrideMode")
			w.wantRefusal("a value the family leaves to the capture", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideMode":"Other"}}`), f.forms.NotInList, "Other", "Boot/BootSourceOverrideMode")
			w.wantRefusal("a property the family does not judge, the capture refusing it", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideTarget":"Usb"}}`), f.forms.NotInList, "Usb", "Boot/BootSourceOverrideTarget")
			if got := len(w.binder.called()); got != 1 {
				t.Errorf("the binder was called %d times, want once, for the write the family passed", got)
			}
			w.wantDone("a stored property", w.write("PATCH", syslog, `{"EnableSyslog":true}`))
			if checked, _ := fam.calls(); slices.Contains(checked, syslog+"#/EnableSyslog") {
				t.Errorf("the family judged a stored property: %q", checked)
			}
		})
	}
}

func TestFamilyAction(t *testing.T) {
	insert := func(image string) string { return `{"Image":"` + image + `","TransferProtocolType":"CIFS"}` }
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			fam := &famDouble{}
			w := familyRig(t, f, fam)
			w.wantDone("an insert the family carries out", w.write("POST", insertAt, insert("//share/a.iso")))
			w.wantCommands("an insert", machine.Media{Computer: "host", Slot: "VirtualMedia1", Image: "//share/a.iso"})
			w.wantAt("after the insert", slotPath, "/Image", `"//share/a.iso"`)
			w.wantStore("after the insert", kept(slotPath, "/Image", `"//share/a.iso"`))

			w.wantRefusal("an insert the family refuses", w.write("POST", insertAt, insert("bad")), f.forms.Format, "bad",
				"Image")
			w.wantRefusal("an insert of an address with secrets", w.write("POST", insertAt, insert(signedImage)), f.forms.Format,
				"ftp://files.invalid/a.iso", "Image")
			w.wantRefusal("an insert the family does not carry out", w.write("POST", insertAt, insert("unhandled")),
				f.forms.Unsupported)
			w.wantUnmodelled("an insert the family does not carry out", controller.UnmodelledWrite{Method: "POST",
				Path: insertAt, Count: 1})
			w.wantDone("an insert passed with no act and nothing kept", w.write("POST", insertAt, insert("nothing")))
			w.wantCommands("after every insert", machine.Media{Computer: "host", Slot: "VirtualMedia1",
				Image: "//share/a.iso"})
			w.wantStore("after every insert", kept(slotPath, "/Image", `"//share/a.iso"`))

			before := len(w.sim.Unmodelled())
			w.wantRefusal("an eject the slot does not advertise", w.write("POST", ejectAt, `{}`), f.forms.Unsupported)
			if _, acted := fam.calls(); slices.Contains(acted, ejectAt) {
				t.Errorf("an action the slot does not advertise reached the family")
			}
			if got := len(w.sim.Unmodelled()); got != before {
				t.Errorf("an unadvertised action was recorded")
			}
		})
	}
	t.Run("an action body the view could not read, or a parameter with no value, never reaches the family", func(t *testing.T) {
		for _, f := range families {
			fam := &famDouble{}
			w := familyRig(t, f, fam)
			w.wantRefusal("an unread body", w.writeAs("POST", insertAt, []byte(`{"Image":`), nil), f.forms.Malformed)
			w.wantRefusal("an empty value", w.writeAs("POST", insertAt, []byte(`{}`), &controller.Write{
				Props: []controller.Property{{Pointer: "/Image"}}}), f.forms.Malformed)
			if _, acted := fam.calls(); len(acted) != 0 {
				t.Errorf("%s: the family was handed %q", f.name, acted)
			}
			w.wantNoCommand("refused action bodies")
		}
	})
	t.Run("an action the machine does not carry out keeps nothing", func(t *testing.T) {
		for _, f := range families {
			w := familyRig(t, f, &famDouble{})
			w.outcome = machine.Refused
			w.wantRefusal("an insert the machine refuses", w.write("POST", insertAt, insert("//share/b.iso")),
				f.forms.Machine)
			w.wantStore("after a refused insert")
		}
	})
	t.Run("a value only an action sets is refused to a PATCH and recorded, and restores", func(t *testing.T) {
		for _, f := range families {
			w := familyRig(t, f, &famDouble{})
			w.wantRefusal("a PATCH of the image", w.write("PATCH", slotPath, `{"Image":"//share/c.iso"}`),
				f.forms.NotWritable, "Image")
			w.wantUnmodelled("a PATCH of the image", controller.UnmodelledWrite{Method: "PATCH", Path: slotPath,
				Property: "Image", Count: 1})
			w.wantStore("after the PATCH")
			d := controller.Durable{Store: []controller.StoredValue{kept(slotPath, "/Image", `"//share/d.iso"`)}}
			if err := w.sim.Restore(d); err != nil {
				t.Errorf("%s: restoring a value an action keeps: %v", f.name, err)
			}
			w.wantAt("after the restore", slotPath, "/Image", `"//share/d.iso"`)
		}
	})
	t.Run("a controller with no family answers an advertised action as unsupported", func(t *testing.T) {
		w := writeRigOn(t, families[0], familyTree())
		w.wantRefusal("an insert", w.write("POST", insertAt, insert("//share/a.iso")), families[0].forms.Unsupported)
		w.wantNoCommand("an insert with no family")
	})
}

// A write other than a POST to an action path its resource does not advertise is to no resource of the capture.
func TestActionPathWrites(t *testing.T) {
	const oem = sys1 + "/Actions/Oem/OemSystemExtensions.Reset"
	for _, f := range families {
		w := familyRig(t, f, &famDouble{})
		for _, m := range []string{"PATCH", "PUT", "DELETE"} {
			got := w.write(m, oem, `{"ResetType":"ACCycle"}`)
			if got.Status != 404 {
				t.Errorf("%s: %s of an unadvertised action = %d %q, want 404", f.name, m, got.Status, got.Body)
			}
		}
		wantStatus(t, w.write("PATCH", reset1, `{"ResetType":"On"}`), 405, "%s: PATCH of an advertised action", f.name)
		w.wantUnmodelled("writes to action paths")
		w.wantNoCommand("writes to action paths")
	}
}

// A property that the DMTF schema of a resource's type marks read-only is refused as not writable and is not recorded, in any
// version of the schema. Where the family's data says that a client may write it, the write lands.
func TestSchemaFlags(t *testing.T) {
	props := maps.Clone(properties)
	props[controller.Place{Path: sys1, Pointer: "/Boot/BootOptions"}] = controller.WriteRule{Class: controller.WriteBound}
	for _, f := range families {
		for _, version := range []string{"v1_5_0", "v1_25_0"} {
			tree := writeTree()
			tree[sys1] = allowing("GET, PATCH", strings.Replace(systemBody(sys1, advertised1), `{"@odata.id"`,
				`{"@odata.type":"#ComputerSystem.`+version+`.ComputerSystem","@odata.id"`, 1))
			w := writeRigOn(t, f, tree)
			w.wantRefusal("a PATCH of a property the schema marks read-only", w.write("PATCH", sys1,
				`{"Boot":{"BootOptions":"x"}}`), f.forms.NotWritable, "Boot/BootOptions")
			w.wantRefusal("a PATCH of a property within one the schema marks read-only", w.write("PATCH", sys1,
				`{"Boot":{"BootOptions":{"@odata.id":"x","Extra":1}}}`), f.forms.NotWritable, "Boot/BootOptions/Extra")
			w.wantUnmodelled("PATCHes of read-only properties")
			if calls := w.binder.called(); len(calls) != 0 {
				t.Errorf("%s: a read-only property reached the binder: %+v", f.name, calls)
			}
			w.wantDone("a PATCH of a property the schema leaves writable", w.write("PATCH", sys1,
				`{"Boot":{"BootSourceOverrideTarget":"Pxe"}}`))

			ws := writesWith(f.forms, w.binder)
			ws.Properties = props
			says := writeRigOn(t, f, tree, controller.WithWrites(ws))
			says.wantDone("a PATCH of a read-only property the family says a client may write", says.write("PATCH", sys1,
				`{"Boot":{"BootOptions":"x"}}`))
		}
	}
}
