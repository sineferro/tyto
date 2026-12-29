// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"maps"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/recorded"
)

// A number has the key of the part that has it, or of the first place that tells its kind, and all its places without a row show
// it. The machine holds one that no part has by each place that tells its kind. A placeholder and a part number
// have each a key of their own, a dot in the path of one included.
func TestNumbered(t *testing.T) {
	t.Parallel()
	const file, dotted = "machines/integrity.yaml", "/redfish/v1/Chassis/1/PCIeDevices/a.b"
	const uuid = "7c1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f"
	res := startOf(t, "integrity",
		machines.Replace(file, "      Name: Chassis\n", "      Name: Chassis\n      Model: "+uuid+"\n      UUID: "+uuid+
			"\n      SerialNumber: N/A\n      SKU: SYN-NIC-0001\n"),
		machines.Replace(file, "  - path: /redfish/v1/Chassis/1/NetworkAdapters\n", "  - path: "+dotted+
			"\n    style: bmc\n    allow: GET\n    build: PCIeDevice\n    version: v1_14_0\n"+
			"    body: {Name: Card, SerialNumber: N/A, PartNumber: NIC-100, UUID: "+uuid+"}\n"+
			"  - path: /redfish/v1/Chassis/1/NetworkAdapters\n"))
	bp, err := Of(res, recorded.New(res.Store()), nil)
	testkit.Must(t, err)
	const box, card, port = "/redfish/v1/Chassis/1", "/redfish/v1/Chassis/1/NetworkAdapters/Nic1",
		"/redfish/v1/Systems/1/EthernetInterfaces/P1"
	at := func(path, pointer string) statekey.Key { return statekey.Quantity(path + "#" + pointer) }
	of := func(pointer string, k statekey.Key) Number { return Number{pointer, k, k} }
	serial, mac := statekey.Serial("nic1"), statekey.MAC("nic1", "P1")
	for path, want := range map[string]map[string]Number{
		box: {"serial": {Pointer: "/SerialNumber", Key: at(box, "/SerialNumber")},
			"uuid": {Pointer: "/UUID", Key: at(box, "/UUID")}},
		dotted: {"serial": {Pointer: "/SerialNumber", Key: at(dotted, "/SerialNumber")},
			"part-number": {Pointer: "/PartNumber", Key: at(dotted, "/PartNumber")},
			"uuid":        {Pointer: "/UUID", Key: at(box, "/UUID")}},
		card:             {"serial": of("/SerialNumber", serial), "part-number": of("/PartNumber", statekey.PartNumber("nic1"))},
		port:             {"mac": of("/MACAddress", mac)},
		"/redfish/v1":    nil,
		"/redfish/v1/No": nil,
	} {
		if got := bp.Numbered(path); !maps.Equal(got, want) {
			t.Errorf("%s shows %v, want %v", path, got, want)
		}
	}
	places := bp.PlacesOf(at(box, "/UUID"))
	for _, p := range []controller.Place{{Path: box, Pointer: "/Model"}, {Path: box, Pointer: "/UUID"},
		{Path: dotted, Pointer: "/UUID"}} {
		if !slices.Contains(places, p) || len(places) != 3 {
			t.Errorf("the UUID is at %v, want %v among three", places, p)
		}
	}
	held := []statekey.Key{at(box, "/UUID"), at(dotted, "/UUID")}
	if got := bp.KeysOf(at(dotted, "/UUID")); !slices.Equal(got, held) {
		t.Errorf("the UUID is held by %v, want %v", got, held)
	}
	if got, want := bp.PlacesOf(serial), []controller.Place{{Path: box, Pointer: "/SKU"}}; !slices.Equal(got, want) {
		t.Errorf("the card's serial number is at %v too, want %v", got, want)
	}
	if got := bp.PlacesOf(mac); len(got) != 0 {
		t.Errorf("the card's address is at %v too, which its rows give it", got)
	}
}
