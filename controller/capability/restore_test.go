// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
)

// restores fails unless b, and another controller of its kind, take what b saves, and then hold the same.
func restores(t *testing.T, what string, b, other *bmc) {
	t.Helper()
	for name, d := range map[string]controller.Durable{"state": b.sim.Save(), "snapshot": b.sim.Snapshot()} {
		for _, to := range []*bmc{other, b} {
			if err := to.sim.Restore(d); err != nil {
				t.Errorf("%s: the controller's own %s is refused: %v", what, name, err)
			} else if got := to.sim.Save().Store; !reflect.DeepEqual(got, d.Store) {
				t.Errorf("%s: a restore of the %s holds %v, want %v", what, name, got, d.Store)
			}
		}
	}
}

// ejected inserts an image into the machine's first slot and takes it out again.
func (b *bmc) ejected(slot string) {
	b.t.Helper()
	protocol := b.caps.VirtualMedia.Protocols[0]
	b.wantDone("an insert", b.write("POST", slot+"/Actions/VirtualMedia.InsertMedia", insert(imageOf(protocol), protocol)))
	b.wantDone("an eject", b.write("POST", slot+"/Actions/VirtualMedia.EjectMedia", `{}`))
}

func TestSavedIsRestored(t *testing.T) {
	t.Run("on every machine, once each stored property and each slot was used", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			unattested := func(c *platform.Capabilities) { c.Attestation = nil } // the rig has no keys to attest with
			b, other := bmcOf(t, m, unattested), bmcOf(t, m, unattested)
			used := b.caps.VirtualMedia != nil
			rules := b.set.Properties()
			for _, pl := range slices.SortedFunc(maps.Keys(rules), func(a, b controller.Place) int {
				return slices.Compare([]string{a.Path, a.Pointer}, []string{b.Path, b.Pointer})
			}) {
				if rules[pl].Class != controller.WriteStored {
					continue
				}
				if value, held := b.at(pl.Path, pl.Pointer); held { // one that is read-only or takes no PATCH stores nothing
					used = b.write("PATCH", pl.Path, nestedPatch(pl.Pointer, value)).Status == b.errs.Done.V.Status || used
				}
			}
			if b.caps.VirtualMedia != nil {
				one, _ := slotsOf(m)
				b.ejected(one)
			}
			if used && len(b.sim.Save().Store) == 0 {
				t.Error("nothing that was set is saved")
			}
			restores(t, m.Machine.Family, b, other)
		})
	})
	t.Run("after an eject, whatever the slot was captured with", func(t *testing.T) {
		machines.Each(t, []string{"virtual-media"}, func(t *testing.T, m *machines.M) {
			one, _ := slotsOf(m)
			empties := func(c *platform.Capabilities) {
				v := *c.VirtualMedia
				v.EjectKeepsImage, c.VirtualMedia = false, &v
			}
			for member, value := range map[string]string{"Image": `""`, "TransferProtocolType": `"HTTPS"`,
				"TransferProtocolType@Redfish.AllowableValues": `["HTTP","HTTPS","NFS","CIFS"]`} {
				b, other := bmcOf(t, m, empties), bmcOf(t, m, empties)
				var slot map[string]json.RawMessage
				if err := json.Unmarshal(b.tree.Files[one], &slot); err != nil {
					t.Fatal(err)
				}
				slot[member] = json.RawMessage(value)
				body, err := json.Marshal(slot)
				if err != nil {
					t.Fatal(err)
				}
				b.tree.Files[one], other.tree.Files[one] = body, body
				b.ejected(one)
				restores(t, member+" captured as "+value, b, other)
				b.wantAt("after the restore", one, "/Image", "null", "/TransferProtocolType", "null")
			}
		})
	})
}

// Only an action's own property takes a null where the capture shows a value.
func TestRestoreRefusesANullOfAStoredProperty(t *testing.T) {
	b := bmcOf(t, machines.Named(t, "relay"), func(c *platform.Capabilities) {
		c.StoredSettings = &platform.StoredSettings{Pointers: []platform.StoredPointer{{Pointer: "/AssetTag", Kind: "string"}}}
	})
	b.refusesStored(controller.Place{Path: b.system, Pointer: "/AssetTag"}, "null")
}

func TestRestoreRefusesAReadOnlyValue(t *testing.T) {
	b := bmcOf(t, machines.Named(t, "counted"), func(c *platform.Capabilities) {
		c.StoredSettings = &platform.StoredSettings{Resources: []string{"{manager}"}}
	})
	b.refusesStored(controller.Place{Path: capability.ManagerOf(served{b.tree}, b.system), Pointer: "/FirmwareVersion"},
		`"another-9"`)
}

// refusesStored fails unless b refuses a state with value stored at pl, and goes on showing the text that it shows there.
func (b *bmc) refusesStored(pl controller.Place, value string) {
	b.t.Helper()
	was, held := b.at(pl.Path, pl.Pointer)
	if !held || was[0] != '"' {
		b.t.Fatalf("%s shows %s, want a text", pl.Pointer, was)
	}
	d := b.sim.Save()
	d.Store = []controller.StoredValue{{Place: pl, Value: []byte(value)}}
	if err := b.sim.Restore(d); !errors.Is(err, controller.ErrDurable) {
		b.t.Errorf("a restore of %s for %s = %v, want %v", value, pl.Pointer, err, controller.ErrDurable)
	}
	b.wantAt("after the refused restore", pl.Path, pl.Pointer, was)
}

// nestedPatch is the PATCH body that sets the property at pointer to value.
func nestedPatch(pointer, value string) string {
	for tokens := strings.Split(pointer, "/")[1:]; len(tokens) > 0; tokens = tokens[:len(tokens)-1] {
		name, _ := json.Marshal(strings.NewReplacer("~1", "/", "~0", "~").Replace(tokens[len(tokens)-1]))
		value = "{" + string(name) + ":" + value + "}"
	}
	return value
}

func TestSalvage(t *testing.T) {
	b := bmcOf(t, machines.Named(t, "relay"), func(c *platform.Capabilities) {
		c.StoredSettings = &platform.StoredSettings{Pointers: []platform.StoredPointer{{Pointer: "/AssetTag", Kind: "string"}}}
	})
	b.wantDone("a PATCH", b.write("PATCH", b.system, `{"AssetTag":"rack-7"}`))
	b.sim.Lockdown(true)
	d := b.sim.Save()
	bad := controller.Place{Path: b.system, Pointer: "/PowerState"}
	d.Store = append(d.Store, controller.StoredValue{Place: bad, Value: []byte(`"Off"`)})
	b.sim.FactoryDefault()
	left, err := b.sim.Salvage(d)
	if err != nil || !slices.Equal(left, []controller.Place{bad}) {
		t.Errorf("a salvage leaves %v out and gives %v, want %v alone and no error", left, err, bad)
	}
	b.wantAt("after the salvage", b.system, "/AssetTag", `"rack-7"`)
	if !b.sim.Save().Lockdown {
		t.Error("the lockdown is lost with the value left out")
	}
	d.NextAccount = -1
	if _, err := b.sim.Salvage(d); !errors.Is(err, controller.ErrDurable) {
		t.Errorf("a salvage of a state with no such count of accounts = %v, want %v", err, controller.ErrDurable)
	}
}
