// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/quantity"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

const (
	inventory = "/redfish/v1/UpdateService/FirmwareInventory"
	cpus      = "/redfish/v1/Systems/S/Processors/"
)

// entryBody is a firmware entry relating to each of related, with version when it is not empty.
func entryBody(id, version string, related ...string) string {
	refs := []string{}
	for _, r := range related {
		refs = append(refs, fmt.Sprintf(`{"@odata.id":%q}`, r))
	}
	v := ""
	if version != "" {
		v = fmt.Sprintf(`"Version":%q,`, version)
	}
	return fmt.Sprintf(`{"@odata.type":"#SoftwareInventory.v1_14_0.SoftwareInventory","Id":%q,%s"RelatedItem":[%s]}`, id, v,
		strings.Join(refs, ","))
}

// inventoryParts is two GPUs, the second with two firmware kinds, and a BIOS: the relayed controller flashes the GPUs, the BMC
// the BIOS.
func inventoryParts() *platform.Hardware {
	return &platform.Hardware{
		Components: map[string]platform.Component{"gpu1": {Kind: "gpu", Firmware: []string{"fw"}},
			"gpu2": {Kind: "gpu", Firmware: []string{"fw", "oprom"}}, "bios": {Kind: "bios", Firmware: []string{"fw"}}},
		Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"bios"}}, relayID: {Flash: []string{"gpu*"}}},
	}
}

// inventoryResources are the entries and the processors they relate to; owner answers GPU1's entry.
func inventoryResources(owner string) []quantity.Resource {
	proc := func(n int) string { return fmt.Sprintf(`{"Id":"GPU_%d","Status":{"State":"Enabled"}}`, n) }
	at := func(id string) string { return inventory + "/" + id }
	rs := []quantity.Resource{
		{Path: cpus + "GPU_1", Body: []byte(proc(1)), Controller: relayID},
		{Path: cpus + "GPU_2", Body: []byte(proc(2)), Controller: relayID},
		{Path: at("GPU1"), Body: []byte(entryBody("GPU1", "9.1", cpus+"GPU_1")), Controller: owner},
		{Path: at("GPU2"), Body: []byte(entryBody("GPU2", "9.2", cpus+"GPU_2")), Controller: relayID},
		{Path: at("BMC"), Body: []byte(entryBody("BMC", "1.0", "/redfish/v1/Managers/1")), Controller: "bmc"},
		{Path: at("TWO"), Body: []byte(entryBody("TWO", "9.3", cpus+"GPU_1", cpus+"GPU_2")), Controller: relayID},
		{Path: at("NONE"), Body: []byte(entryBody("NONE", "9.4")), Controller: relayID},
		{Path: at("BARE"), Body: []byte(entryBody("BARE", "", cpus+"GPU_1")), Controller: relayID},
		{Path: at("BIOS"), Body: []byte(entryBody("BIOS", "2.0", "/redfish/v1/Managers/1")), Controller: "bmc"},
		{Path: at("NUM"), Body: []byte(strings.Replace(entryBody("NUM", "9.5", cpus+"GPU_1"), `"9.5"`, "9.5", 1)),
			Controller: relayID},
		{Path: at("TWICE"), Body: []byte(strings.Replace(entryBody("TWICE", "9.6", cpus+"GPU_1"), `"Version"`,
			`"Version":"9.7","Version"`, 1)), Controller: relayID},
		{Path: "/redfish/v1/Chassis/GPU1", Body: []byte(strings.Replace(entryBody("GPU1", "9.9", cpus+"GPU_1"),
			"#SoftwareInventory.", "#Chassis.", 1)), Controller: relayID},
		{Path: at("EMPTY"), Body: []byte(strings.Replace(entryBody("EMPTY", "x", cpus+"GPU_1"), `"x"`, `""`, 1)),
			Controller: relayID},
		{Path: at("DUPID"), Body: []byte(strings.Replace(entryBody("DUPID", "9.1", cpus+"GPU_1"), `{"@odata.id"`,
			`{"@odata.id":"`+cpus+`GPU_1","@odata.id"`, 1)), Controller: relayID},
		{Path: at("OBJ"), Body: []byte(fmt.Sprintf(`{"@odata.type":"#SoftwareInventory.v1_14_0.SoftwareInventory",`+
			`"Version":"9.1","RelatedItem":{"@odata.id":%q}}`, cpus+"GPU_1")), Controller: relayID},
		{Path: at("NONTEXT"), Body: []byte(`{"@odata.type":"#SoftwareInventory.v1_14_0.SoftwareInventory",` +
			`"Version":"9.1","RelatedItem":[{"@odata.id":1}]}`), Controller: relayID},
	}
	return rs
}

var gpuParts = []platform.StatedRow{stated(cpus+"GPU_{n}#/Status/State", "c:gpu{n}")}

// firmwareRows are b's rows that bind a firmware slot, as place and source.
func firmwareRows(b generate.Binding) map[string]string {
	out := map[string]string{}
	for _, r := range b.Rows {
		if strings.HasSuffix(string(r.Source), "."+statekey.Active) {
			out[r.Place()] = string(r.Source)
		}
	}
	return out
}

func bound(t *testing.T, rs []quantity.Resource, stated []platform.StatedRow, hw *platform.Hardware) (generate.Binding, error) {
	t.Helper()
	b, err := generate.Generate(rs, stated, nums)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err = b.Initial(hw, nil)
	return b, err
}

func TestFirmwareRows(t *testing.T) {
	t.Run("an entry relating to one part with one firmware kind shows its active image", func(t *testing.T) {
		b, err := bound(t, inventoryResources(relayID), gpuParts, inventoryParts())
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{inventory + "/GPU1#/Version": "gpu1.fw.active"}
		if got := firmwareRows(b); !maps.Equal(got, want) {
			t.Errorf("firmware rows %v, want %v: none for a part with two kinds, two parts, no part, no version, an "+
				"empty or non-string version, a member or id given twice, a related object or number, or a resource "+
				"that is not an entry", got, want)
		}
		if !slices.IsSortedFunc(b.Rows, func(x, y quantity.Row) int { return strings.Compare(x.Place(), y.Place()) }) {
			t.Error("rows out of place order")
		}
		i := slices.IndexFunc(b.Rows, func(r quantity.Row) bool { return r.Source == "gpu1.fw.active" })
		if i < 0 {
			t.FailNow()
		}
		if r := b.Rows[i]; r.Rule != quantity.FirmwareRule || r.Controller != relayID || r.Kind != quantity.Enum {
			t.Errorf("row %+v, want the firmware rule, the relayed controller's, a string", r)
		}
		if b.State["gpu1.fw.active"] != "9.1" {
			t.Errorf("initial state %v, want the captured version for gpu1", b.State)
		}
		x := b.Bounds(tierOne(0))[inventory+"/GPU1"]
		if len(x) != 1 || x[0].Pointer != "/Version" || x[0].Key != "gpu1.fw.active" || x[0].Kind != controller.Text {
			t.Errorf("bounds %+v, want the version written as text from the slot", x)
		}
	})
	t.Run("an entry relating to a collection, or to a resource tied to two parts, binds nothing", func(t *testing.T) {
		coll := strings.TrimSuffix(cpus, "/")
		rs := []quantity.Resource{inventoryResources(relayID)[0], inventoryResources(relayID)[1],
			{Path: coll, Body: []byte(`{"Members":[{"@odata.id":"` + cpus + `GPU_1"}],"Members@odata.count":1}`),
				Controller: relayID},
			{Path: inventory + "/C", Body: []byte(entryBody("C", "9.1", coll)), Controller: relayID}}
		if b, err := bound(t, rs, gpuParts, inventoryParts()); err != nil || len(firmwareRows(b)) != 0 {
			t.Errorf("collection: rows %v, %v; want none", firmwareRows(b), err)
		}
		hw := inventoryParts()
		hw.Components["gpu3"] = platform.Component{Kind: "gpu", Firmware: []string{"fw"}}
		rows := append(slices.Clone(gpuParts), stated(cpus+"GPU_1#/Id", "c:gpu3"))
		if b, err := bound(t, inventoryResources(relayID), rows, hw); err != nil || len(firmwareRows(b)) != 0 {
			t.Errorf("two parts: rows %v, %v; want none", firmwareRows(b), err)
		}
	})
	t.Run("an entry that relates to a resource with a closing slash its path lacks binds it", func(t *testing.T) {
		rs := slices.Clone(inventoryResources(relayID)[:2])
		rs = append(rs, quantity.Resource{Path: inventory + "/GPU1",
			Body: []byte(entryBody("GPU1", "9.1", cpus+"GPU_1/")), Controller: relayID})
		b, err := bound(t, rs, gpuParts, inventoryParts())
		if err != nil || firmwareRows(b)[inventory+"/GPU1#/Version"] != "gpu1.fw.active" {
			t.Errorf("rows %v, %v; want gpu1's", firmwareRows(b), err)
		}
	})
	t.Run("entries that relate to one part bind none of them", func(t *testing.T) {
		rs := append(inventoryResources(relayID), quantity.Resource{Path: inventory + "/DUP",
			Body: []byte(entryBody("DUP", "9.1", cpus+"GPU_1")), Controller: relayID})
		b, err := bound(t, rs, gpuParts, inventoryParts())
		if err != nil || len(firmwareRows(b)) != 0 {
			t.Errorf("rows %v, %v; want none: the part's entry is not told apart", firmwareRows(b), err)
		}
	})
	t.Run("no entry is bound when no stated row ties its related resource to a part", func(t *testing.T) {
		b, err := bound(t, inventoryResources(relayID), nil, inventoryParts())
		if err != nil || len(firmwareRows(b)) != 0 {
			t.Errorf("rows %v, %v; want none", firmwareRows(b), err)
		}
	})
	t.Run("a stated row binds an entry no part is related to, and stands over a generated one", func(t *testing.T) {
		rows := append(slices.Clone(gpuParts), stated(inventory+"/BIOS#/Version", "bios.fw.active"),
			stated(inventory+"/GPU1#/Version", "gpu1.fw.active"), stated(inventory+"/A0#/Version", "gpu0.fw.active"))
		hw := inventoryParts()
		hw.Components["gpu0"] = platform.Component{Kind: "gpu", Firmware: []string{"fw"}}
		hw.Wiring[relayID] = platform.Wiring{Flash: []string{"gpu*"}}
		rs := append(inventoryResources(relayID), quantity.Resource{Path: cpus + "GPU_0",
			Body: []byte(`{"Status":{"State":"Enabled"}}`), Controller: relayID}, quantity.Resource{Path: inventory + "/A0",
			Body: []byte(entryBody("A0", "9.0", cpus+"GPU_0")), Controller: relayID})
		b, err := bound(t, rs, rows, hw)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{inventory + "/GPU1#/Version": "gpu1.fw.active", inventory + "/BIOS#/Version": "bios.fw.active",
			inventory + "/A0#/Version": "gpu0.fw.active"}
		if got := firmwareRows(b); !maps.Equal(got, want) {
			t.Errorf("firmware rows %v, want %v", got, want)
		}
		for _, r := range b.Rows {
			if r.Path == inventory+"/GPU1" && r.Rule != quantity.StatedRule {
				t.Errorf("a generated row %+v stands beside the stated one", r)
			}
		}
		var over []string
		for _, r := range b.Overridden {
			if r.Rule == quantity.FirmwareRule {
				over = append(over, r.Place())
			}
		}
		if want := []string{inventory + "/A0#/Version", inventory + "/GPU1#/Version"}; !slices.Equal(over, want) {
			t.Errorf("overridden %v, want the firmware rows the stated ones replaced, in place order %v", over, want)
		}
		if b.State["bios.fw.active"] != "2.0" {
			t.Errorf("initial state %v, want BIOS at its captured version", b.State)
		}
	})
	t.Run("a slot a stated row gives another captured value is refused", func(t *testing.T) {
		rows := append(slices.Clone(gpuParts), stated(inventory+"/BARE#/Id", "gpu1.fw.active"))
		if _, err := bound(t, inventoryResources(relayID), rows, inventoryParts()); !errors.Is(err, quantity.ErrQuantity) {
			t.Errorf("Firmware = %v, want ErrQuantity", err)
		}
		rows = append(slices.Clone(gpuParts), stated(inventory+"/NONE#/Version", "gpu1.fw.active"))
		rs := inventoryResources(relayID)
		rs[6].Body = []byte(entryBody("NONE", "9.1"))
		if _, err := bound(t, rs, rows, inventoryParts()); err != nil {
			t.Errorf("Firmware = %v with the values agreeing", err)
		}
	})
	t.Run("a computer's setting is no slot, whatever it is named", func(t *testing.T) {
		hw := inventoryParts()
		hw.Computers = map[string]platform.Computer{"host": {}}
		rows := []platform.StatedRow{stated(inventory+"/TWO#/Version", "host.setting.active")}
		if _, err := bound(t, inventoryResources(relayID), rows, hw); err != nil {
			t.Errorf("Initial = %v", err)
		}
	})
	t.Run("a slot bound at a place another controller answers is refused, quoting nothing", func(t *testing.T) {
		twoVersion := func(source string) []platform.StatedRow {
			return []platform.StatedRow{stated(inventory+"/TWO#/Version", source)}
		}
		for name, c := range map[string]struct {
			rs   []quantity.Resource
			rows []platform.StatedRow
		}{
			"generated": {inventoryResources("bmc"), gpuParts},
			"stated":    {inventoryResources(relayID), twoVersion("bios.fw.active")},
			"pending":   {inventoryResources(relayID), twoVersion("bios.fw.pending")},
			"unflashed": {inventoryResources(relayID), twoVersion("nic1.fw.active")},
			"no part":   {inventoryResources(relayID), twoVersion("ghost.fw.active")},
			"no controller": {append(inventoryResources(relayID)[:2], quantity.Resource{Path: inventory + "/GPU1",
				Body: []byte(entryBody("GPU1", "9.1", cpus+"GPU_1"))}), gpuParts},
		} {
			hw := inventoryParts()
			hw.Components["nic1"] = platform.Component{Kind: "nic", Firmware: []string{"fw"}}
			_, err := bound(t, c.rs, c.rows, hw)
			if !errors.Is(err, quantity.ErrReported) {
				t.Errorf("%s: Firmware = %v, want ErrReported", name, err)
				continue
			}
			if msg := err.Error(); strings.ContainsAny(msg, "0123456789") || strings.Contains(msg, "TWO") ||
				strings.Contains(msg, "gpu") || strings.Contains(msg, "bios") || strings.Contains(msg, "nic") ||
				strings.Contains(msg, "ghost") {
				t.Errorf("%s: %q quotes the capture or the platform", name, msg)
			}
		}
	})
}

// memberIDs are a collection's members' paths.
func memberIDs(t *testing.T, body []byte) []string {
	t.Helper()
	var c struct {
		Count   int `json:"Members@odata.count"`
		Members []struct {
			ID string `json:"@odata.id"`
		}
	}
	if err := json.Unmarshal(body, &c); err != nil || c.Count != len(c.Members) {
		t.Fatalf("a collection %v, count %d of %d", err, c.Count, len(c.Members))
	}
	var out []string
	for _, m := range c.Members {
		out = append(out, m.ID)
	}
	return out
}

// version is the Version a firmware entry shows, unquoted.
func version(t *testing.T, r *rig, path string) string {
	t.Helper()
	var e struct{ Version string }
	if a := r.get(t, path); a.Status != 200 || json.Unmarshal(a.Body, &e) != nil {
		t.Fatalf("%s: %d %.200s", path, a.Status, a.Body)
	}
	return e.Version
}

// entriesOf are the firmware entries m's file declares with a version, by path, and the collection that lists them,
// whether the file builds the collection or writes its body out.
func entriesOf(t *testing.T, m *machines.M) (list string, entries map[string]string) {
	t.Helper()
	entries = map[string]string{}
	list = path.Dir(m.Inventory())
	for _, p := range m.Members(t, list) {
		entries[p] = m.DeclaredMember(t, p, "Version")
	}
	if list == "." || len(entries) == 0 {
		t.Fatalf("machine %s declares no firmware inventory", m.Name)
	}
	return list, entries
}

// The firmware inventory lists each captured entry once, by its captured ID; each entry the model has a slot for shows
// that slot's active image, bound at the controller that flashes it.
func TestInventory(t *testing.T) {
	t.Run("T-MODEL-030", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			sp := machineRecipe(t, m)
			r := compose(t, sp, false, 0)
			list, entries := entriesOf(t, m)
			listed := memberIDs(t, r.get(t, list).Body)
			if !slices.Equal(slices.Sorted(slices.Values(listed)), slices.Sorted(maps.Keys(entries))) ||
				len(slices.Compact(slices.Sorted(slices.Values(listed)))) != len(listed) {
				t.Errorf("members %v, the machine lists %v, each once", listed, slices.Sorted(maps.Keys(entries)))
			}
			bound, byOwner := firmwareRows(r.b), map[answerer.ID]int{}
			for path, declared := range entries {
				key, ok := bound[path+"#/Version"]
				if !ok {
					t.Errorf("%s is bound to no slot", path)
					continue
				}
				part, kind, _ := strings.Cut(strings.TrimSuffix(key, "."+statekey.Active), ".")
				slotOf := fw.Slot{Component: part, Firmware: kind}
				ctl := sp.owner(path)
				if !slices.Contains(fw.Reported(&sp.pl.Hardware, string(ctl)), slotOf) {
					t.Errorf("%s is answered by %s, which does not flash %s", path, ctl, part)
				}
				byOwner[ctl]++
				slotKey, _ := statekey.Parse(key)
				v, _ := r.m.View().Value(slotKey)
				if got := version(t, r, path); got != v.Text || v.Text == "" {
					t.Errorf("%s Version %q, want the active image %q", path, got, v.Text)
				}
				if v.Text != declared {
					t.Errorf("%s at rest %q, the machine declares %q: the bundle disagrees with its capture", path, v.Text,
						declared)
				}
			}
			if len(bound) != len(entries) {
				t.Errorf("%d slots bound, want one per entry of the %d", len(bound), len(entries))
			}
			if byOwner[answerer.BMC] == 0 || byOwner[answerer.ID(m.RelayID(t))] == 0 {
				t.Errorf("entries bound by owner %v, want some the relayed controller flashes and some the BMC does", byOwner)
			}
		})
	})
}

// A version set by a bundle, or by the operator's write to a slot, shows in its one entry and nowhere else.
func TestInventoryVersions(t *testing.T) {
	// slot is the BMC's own entry and the slot it shows, on the platform's machine.
	slot := func(t *testing.T, m *machines.M) (*rig, string, string, string) {
		t.Helper()
		r := compose(t, machineRecipe(t, m), false, 0)
		path := m.Inventory()
		key := firmwareRows(r.b)[path+"#/Version"]
		part, kind, _ := strings.Cut(strings.TrimSuffix(key, "."+statekey.Active), ".")
		if key == "" {
			t.Fatalf("no slot is bound to %s", path)
		}
		return r, path, part, kind
	}
	t.Run("T-MODEL-031", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			t.Run("a bundle", func(t *testing.T) {
				_, path, part, kind := slot(t, m)
				sp := machineRecipe(t, m)
				sp.pl.Bundle.Components[part+"."+kind] = "SYNTH-9.9" // the bundle names another image than the capture's
				r := compose(t, sp, false, 0)
				if got := version(t, r, path); got != "SYNTH-9.9" {
					t.Errorf("%s at %q, want the bundle's SYNTH-9.9", path, got)
				}
			})
			t.Run("the operator's slot write", func(t *testing.T) {
				r, path, part, kind := slot(t, m)
				was := r.crawl(t)
				r.do(t, machine.WriteSlot{Component: part, Firmware: kind, Slot: statekey.Active, Version: "SYNTH-2.5"})
				is := r.crawl(t)
				want := map[string][]string{path: {"/Version"}}
				if got := changes(was, is); !maps.EqualFunc(got, want, slices.Equal) {
					t.Errorf("moved %v, want only %s's version", got, path)
				}
				if got := version(t, r, path); got != "SYNTH-2.5" {
					t.Errorf("%s at %q after the write", path, got)
				}
				list, _ := entriesOf(t, m)
				if n := strings.Count(string(is[list].Body), `"`+path+`"`); n != 1 {
					t.Errorf("%s listed %d times", path, n)
				}
			})
		})
	})
	t.Run("a pending image shows once its reset realises it", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			hw := m.PlatformAt(t, m.Bundles(t)[0]).Hardware
			rows := firmwareRows(compose(t, machineRecipe(t, m), false, 0).b)
			for _, place := range slices.Sorted(maps.Keys(rows)) {
				entry, found := strings.CutSuffix(place, "#/Version")
				if !found {
					continue
				}
				part, kind, _ := strings.Cut(strings.TrimSuffix(rows[place], "."+statekey.Active), ".")
				r := compose(t, machineRecipe(t, m), false, 0)
				was := version(t, r, entry)
				r.do(t, machine.WriteSlot{Component: part, Firmware: kind, Slot: statekey.Pending, Version: "SYNTH-2.6"})
				if got := version(t, r, entry); got != was {
					t.Errorf("%s at %q while its image is pending, want %q", entry, got, was)
				}
				class, target := machine.ResetClass(fw.Class(&hw, part, kind)), part
				if class == "" {
					t.Fatalf("no firmware rule of the platform names the reset that realises %s's %s", part, kind)
				}
				if class != machine.ControllerReset { // the others reset the computer
					target = slices.Sorted(maps.Keys(hw.Computers))[0]
				} else { // the controller that flashes the component resets
					target = ""
					for _, id := range slices.Sorted(maps.Keys(hw.Wiring)) {
						for _, glob := range hw.Wiring[id].Flash {
							if ok, _ := path.Match(glob, part); ok && target == "" {
								target = id
							}
						}
					}
					if target == "" {
						t.Fatalf("no controller of the platform flashes %s", part)
					}
				}
				r.do(t, machine.Reset{Target: target, Class: class})
				r.clk.Advance(time.Minute)
				if got := version(t, r, entry); got != "SYNTH-2.6" {
					t.Errorf("%s at %q after the reset, want the pending image", entry, got)
				}
			}
		})
	})
	t.Run("a version is written as a JSON string whatever it holds", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r, path, part, kind := slot(t, m)
			const odd = "1.0 \"rc\\2\"\té"
			r.do(t, machine.WriteSlot{Component: part, Firmware: kind, Slot: statekey.Active, Version: odd})
			if got := version(t, r, path); got != odd {
				t.Errorf("%s at %q, want %q", path, got, odd)
			}
		})
	})
}

// FuzzFirmware holds, for any body captured at a firmware entry's path, that Firmware binds at most that entry's
// Version, to the one part its related resource names, with the slot's initial state beside it, and refuses
// nothing the relayed controller that answers it flashes.
func FuzzFirmware(f *testing.F) {
	for _, r := range inventoryResources(relayID) {
		if strings.HasPrefix(r.Path, inventory) {
			f.Add(r.Body)
		}
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		rs := []quantity.Resource{inventoryResources(relayID)[0], {Path: inventory + "/X", Body: body, Controller: relayID}}
		b, err := generate.Generate(rs, gpuParts, nums)
		if err != nil {
			return
		}
		b, _, err = b.Initial(inventoryParts(), nil)
		if err != nil {
			t.Fatalf("Firmware = %v", err)
		}
		rows := firmwareRows(b)
		_, held := b.State["gpu1.fw.active"]
		switch {
		case len(rows) == 0 && !held:
		case len(rows) == 1 && held && rows[inventory+"/X#/Version"] == "gpu1.fw.active":
		default:
			t.Fatalf("rows %v, state %v", rows, b.State)
		}
	})
}

func TestInitial(t *testing.T) {
	gen := func(t *testing.T, rows ...platform.StatedRow) generate.Binding {
		t.Helper()
		b, err := generate.Generate(inventoryResources(relayID), append(slices.Clone(gpuParts), rows...), nums)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("the captured versions, under the bundle's", func(t *testing.T) {
		b := gen(t)
		_, got, err := b.Initial(inventoryParts(), map[string]string{"bios.fw": "3.0"})
		want := map[statekey.Key]string{"bios.fw.active": "3.0", "gpu1.fw.active": "9.1"}
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("Initial = %v, %v; want %v", got, err, want)
		}
	})
	t.Run("a second call adds nothing", func(t *testing.T) {
		b := gen(t, stated(inventory+"/BIOS#/Version", "bios.fw.active"), stated(inventory+"/GPU1#/Version", "gpu1.fw.active"))
		next, once, err := b.Initial(inventoryParts(), nil)
		rows, over := slices.Clone(next.Rows), slices.Clone(next.Overridden)
		again, twice, err2 := next.Initial(inventoryParts(), nil)
		if err != nil || err2 != nil || !maps.Equal(once, twice) || !slices.Equal(rows, again.Rows) ||
			!slices.Equal(over, again.Overridden) ||
			len(slices.DeleteFunc(over, func(r quantity.Row) bool { return r.Rule != quantity.FirmwareRule })) != 1 {
			t.Errorf("a second Initial changed the binding: %v, %v; %d rows then %d", err, err2, len(rows), len(again.Rows))
		}
	})
	t.Run("a refusal leaves the binding as it was", func(t *testing.T) {
		b := gen(t, stated(inventory+"/TWO#/Version", "bios.fw.active"))
		rows, over, state := slices.Clone(b.Rows), slices.Clone(b.Overridden), maps.Clone(b.State)
		if _, _, err := b.Initial(inventoryParts(), nil); !errors.Is(err, quantity.ErrReported) {
			t.Fatalf("Initial = %v, want ErrReported", err)
		}
		if !slices.Equal(rows, b.Rows) || !slices.Equal(over, b.Overridden) || !maps.Equal(state, b.State) {
			t.Error("a refused Initial changed the binding")
		}
	})
	t.Run("a presence row names a component, not a computer", func(t *testing.T) {
		hw := inventoryParts()
		hw.Computers = map[string]platform.Computer{"host": {}}
		b := gen(t)
		if _, _, err := b.Initial(hw, nil); err != nil {
			t.Errorf("Initial = %v, want the rows of components taken", err)
		}
		hw.Computers = map[string]platform.Computer{"gpu1": {}}
		if _, _, err := b.Initial(hw, nil); !errors.Is(err, generate.ErrPart) {
			t.Errorf("Initial = %v, want ErrPart for a presence row naming a computer", err)
		}
	})
	t.Run("no firmware slot starts empty, from any source", func(t *testing.T) {
		b := gen(t, stated(inventory+"/EMPTY#/Version", "gpu1.fw.pending"))
		_, got, err := b.Initial(inventoryParts(), map[string]string{"gpu.oprom": ""})
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range got {
			if v == "" {
				t.Errorf("Initial holds %s empty", k)
			}
		}
		if _, ok := got["gpu1.fw.active"]; !ok {
			t.Error("the captured version was lost beside an empty one")
		}
	})
}

// Initial leaves its receiver as it was when it adds the firmware rows; TestInitial holds the refusal.
func TestInitialIsPure(t *testing.T) {
	b, err := generate.Generate(inventoryResources(relayID), append(slices.Clone(gpuParts),
		stated(inventory+"/BIOS#/Version", "bios.fw.active")), nums)
	if err != nil {
		t.Fatal(err)
	}
	rows, over, state := slices.Clone(b.Rows), slices.Clone(b.Overridden), maps.Clone(b.State)
	next, _, err := b.Initial(inventoryParts(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Rows) <= len(rows) {
		t.Errorf("the binding returned holds %d rows, want the firmware rows added to the %d", len(next.Rows), len(rows))
	}
	if !slices.Equal(rows, b.Rows) || !slices.Equal(over, b.Overridden) || !maps.Equal(state, b.State) {
		t.Errorf("an Initial that added the firmware rows changed the binding it was called on: %d rows, then %d",
			len(rows), len(b.Rows))
	}
}
