// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/testing/guest/agent"
)

const (
	bootPad = 8 << 20
	// extraDisk is the size the settings give each disk that the guest's image is not put in, in MiB.
	extraDisk = 32
)

// hostDisks are the changes that give the counted machine an identity, a chassis its system links, and the drives of one
// storage resource: two present, one absent.
func hostDisks() []machines.Change {
	return append(machines.Storage(countedFile, countedSystem,
		[]machines.Drive{{Serial: "SYN-DRV-0001"}, {Serial: "SYN-DRV-ABSENT", Absent: true}, {Serial: "SYN-DRV-0002"}}),
		machines.Replace(countedFile, "      Name: System\n      Links: {ManagedBy: [{\"@odata.id\": /redfish/v1/Managers/1}]}\n",
			"      Name: System\n      Manufacturer: Synthetic Maker\n      Model: Synthetic Model 1\n"+
				"      SerialNumber: SYN-SYS-0001\n"+
				"      UUID: 6f1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f\n      SKU: SKU-100\n"+
				"      Links: {ManagedBy: [{\"@odata.id\": /redfish/v1/Managers/1}],\n"+
				"        Chassis: [{\"@odata.id\": "+countedChassis+"}]}\n"),
		machines.Replace(countedFile, "      Name: Chassis\n      SerialNumber: SYN-CHS-0001\n",
			"      Name: Chassis\n      Manufacturer: Synthetic Frames\n      SerialNumber: SYN-CHS-0001\n"))
}

// hostCards are the changes that give the counted machine's system two network interfaces.
func hostCards() []machines.Change {
	const nics = countedSystem + "/EthernetInterfaces"
	return []machines.Change{
		machines.Replace(countedFile, "      Name: System\n",
			"      Name: System\n      EthernetInterfaces: {\"@odata.id\": "+nics+"}\n"),
		machines.Replace(countedFile, "  - path: /redfish/v1/Managers\n", "  - path: "+nics+"\n    style: bmc\n    allow: GET\n"+
			"    collection: {type: EthernetInterfaceCollection, name: Interfaces, members: ["+nics+"/1, "+nics+"/2]}\n"+
			"  - path: "+nics+"/1\n    style: bmc\n    allow: GET\n    build: EthernetInterface\n    version: v1_12_4\n"+
			"    body: {Name: Interface, Id: \"1\", MACAddress: \"02:00:5E:00:10:01\", LinkStatus: LinkUp}\n"+
			"  - path: "+nics+"/2\n    style: bmc\n    allow: GET\n    build: EthernetInterface\n    version: v1_12_4\n"+
			"    body: {Name: Interface, Id: \"2\", MACAddress: \"02:00:5E:00:10:02\", LinkStatus: LinkUp}\n"+
			"  - path: /redfish/v1/Managers\n"),
	}
}

// levelsDisks are the changes that give the levels machine one drive, which the level journey's guest boots from.
func levelsDisks() []machines.Change {
	return machines.Storage("machines/levels.yaml", levelsHost, []machines.Drive{{Serial: "SYN-LVL-0001"}})
}

// shown is the string at key of the body the node serves at path.
func (h *hosted) shown(path string, keys ...string) []string {
	h.t.Helper()
	got := h.Fetch(h.t, "GET", path)
	if got.Status != 200 {
		h.t.Fatalf("GET %s = %d", path, got.Status)
	}
	var body map[string]any
	testkit.Must(h.t, json.Unmarshal(got.Body, &body))
	var out []string
	for _, k := range keys {
		s, _ := body[k].(string)
		out = append(out, s)
	}
	return out
}

// diskOf is what the guest reports of a disk.
type diskOf struct {
	name, serial string
	size         int64
}

// disks is the guest's disks, by the serial each shows.
func (h *hosted) disks() map[string]diskOf {
	h.t.Helper()
	testkit.Must(h.t, h.n.Host().Type("disks\n"))
	args := h.console.wait("disks")
	out := map[string]diskOf{}
	for i := 0; i+2 < len(args); i += 3 {
		size, err := strconv.ParseInt(args[i+2], 10, 64)
		testkit.Must(h.t, err)
		out[args[i+1]] = diskOf{args[i], args[i+1], size}
	}
	if len(args) != 3*len(out) {
		h.t.Fatalf("the guest reports its disks as %q", args)
	}
	return out
}

// smbios is what the guest reads of the machine's identity, which is what the model shows.
func (h *hosted) smbios(t *testing.T) {
	h.use(t)
	sys := h.shown(h.system, "Manufacturer", "Model", "SerialNumber", "UUID", "SKU")
	chassis := h.shown(countedChassis, "Manufacturer", "SerialNumber", "AssetTag")
	testkit.Must(t, h.n.Host().Type("smbios\n"))
	got := h.console.wait("smbios")
	if len(got) != len(agent.DMIFields) {
		t.Fatalf("the guest reports %d fields: %q", len(got), got)
	}
	want := append(slices.Clone(sys), chassis...)
	// The guest's fields are the system's five, then the chassis' vendor, serial and asset tag, as DMIFields orders them.
	for i, w := range want {
		if w == "" {
			t.Fatalf("the model shows nothing at %s: %q", agent.DMIFields[i], want)
		}
		if !strings.EqualFold(got[i], w) {
			t.Errorf("%s is %q in the guest, and %q in Redfish", agent.DMIFields[i], got[i], w)
		}
	}
}

// taggable are the changes that have clients write the asset tag of the counted machine's chassis.
func taggable() []machines.Change {
	const at = "  - path: " + countedChassis + "\n    style: bmc\n    allow: GET"
	return []machines.Change{machines.Replace(countedFile, at+"\n", at+", PATCH\n"),
		machines.Replace(countedSet, "stored-settings: {resources: [/redfish/v1/Managers/1]}", "stored-settings: {resources: "+
			"[/redfish/v1/Managers/1], pointers: [{pointer: /AssetTag, kind: string}]}")}
}

// taggedAnew is a tag that a client writes: the guest has the old one while it runs and after a reboot of its own, and the new
// one after a reset that the client asks for, which runs it in a new process. It leaves another written, which the guest lacks.
func (h *hosted) taggedAnew(t *testing.T) {
	h.use(t)
	write := func(tag string) {
		t.Helper()
		if got := h.Fetch(t, "PATCH", countedChassis, `{"AssetTag":"`+tag+`"}`); got.Status/100 != 2 {
			t.Fatalf("the asset tag = %d %s", got.Status, got.Body)
		}
	}
	reads := func(when, want string) {
		t.Helper()
		testkit.Must(t, h.n.Host().Type("smbios\n"))
		got := h.console.wait("smbios")
		tag := got[slices.Index(agent.DMIFields, "chassis_asset_tag")]
		t.Logf("%s the guest reads the tag %q", when, tag)
		if tag != want {
			t.Errorf("%s the guest reads the tag %q, want %q", when, tag, want)
		}
	}
	was, pid := h.shown(countedChassis, "AssetTag")[0], h.pid()
	write("row 3, rack 9")
	reads("as it runs on", was)
	testkit.Must(t, h.n.Host().Type("reboot\n"))
	h.console.wait("reboot")
	h.booted()
	reads("after its own reboot", was)
	h.reset("ForceRestart")
	h.booted()
	exited(t, pid)
	reads("after a reset", "row 3, rack 9")
	write("row 4")
}

// macs is the guest's network interfaces, with the addresses the model shows.
func (h *hosted) macs(t *testing.T) {
	h.use(t)
	var want []string
	for _, id := range []string{"1", "2"} {
		want = append(want, h.shown(h.system+"/EthernetInterfaces/"+id, "MACAddress")...)
	}
	testkit.Must(t, h.n.Host().Type("macs\n"))
	got := h.console.wait("macs")
	if len(got) != 2*len(want) {
		t.Fatalf("the guest reports its interfaces as %q, want %d", got, len(want))
	}
	for i, w := range want {
		if !strings.EqualFold(got[2*i+1], w) {
			t.Errorf("interface %d of the guest, %s, has the address %s, and Redfish shows %s", i, got[2*i], got[2*i+1], w)
		}
	}
}

// diskFiles is the guest's disks, which are the model's drives, each the size of the file that backs it in dir.
func (h *hosted) diskFiles(t *testing.T, dir string) {
	h.use(t)
	serials := h.shown("/redfish/v1/Systems/1/Storage/1/Drives/1", "SerialNumber")
	serials = append(serials, h.shown("/redfish/v1/Systems/1/Storage/1/Drives/3", "SerialNumber")...)
	got := h.disks()
	if len(got) != len(serials) {
		t.Fatalf("the guest has disks %v, the model's drives are %q", got, serials)
	}
	for i, s := range serials {
		fi, err := os.Stat(filepath.Join(dir, "node-1", "disk"+strconv.Itoa(i)+".raw"))
		testkit.Must(t, err)
		if d, ok := got[s]; !ok || d.size != fi.Size() {
			t.Errorf("drive %s: the guest has %+v, its file holds %d bytes", s, d, fi.Size())
		}
	}
}

// markOffset is where a mark is put on a disk: past the volume that holds the guest, on the first disk.
func markOffset(d diskOf) int64 { return d.size - 4096 }

// writeMarks has the guest write each mark to the disk with its serial.
func (h *hosted) writeMarks(t *testing.T, marks map[string]string) {
	h.use(t)
	for _, s := range slices.Sorted(maps.Keys(marks)) {
		d, m := h.disks()[s], marks[s]
		testkit.Must(t, h.n.Host().Type("diskwrite "+d.name+" "+strconv.FormatInt(markOffset(d), 10)+" "+m+"\n"))
		if got := h.console.wait("diskwrote"); len(got) != 2 || got[0] != d.name {
			t.Fatalf("the guest reported the write as %q", got)
		}
	}
}

// readMarks has the guest read back each mark that it wrote, in a boot after the one that wrote it.
func (h *hosted) readMarks(t *testing.T, marks map[string]string) {
	h.use(t)
	for _, s := range slices.Sorted(maps.Keys(marks)) {
		d, m := h.disks()[s], marks[s]
		at := strconv.FormatInt(markOffset(d), 10)
		testkit.Must(t, h.n.Host().Type("diskread "+d.name+" "+at+" "+strconv.Itoa(len(m))+"\n"))
		if got := h.console.wait("diskread"); len(got) != 3 || got[2] != m {
			t.Errorf("after the host was off disk %s holds %q at %s, want %q", s, got, at, m)
		}
	}
}
