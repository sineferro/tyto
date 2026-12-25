// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/testing/guest"
)

const (
	mediaCollection = "/redfish/v1/Managers/1/VirtualMedia"
	cdSlot          = mediaCollection + "/Slot1"
	stickSlot       = mediaCollection + "/Slot2"
	counted         = "platforms/counted/controllers/bmc/L1.yaml"
)

// hostAttached are the changes that give the counted machine two virtual media slots and, on its interfaces, a link that a cable
// can pull.
func hostAttached() []machines.Change {
	slot := func(path, name string) string {
		return "  - path: " + path + "\n    style: bmc\n    allow: GET, PATCH\n    build: VirtualMedia\n    version: v1_7_0\n" +
			"    body:\n      Name: " + name + "\n      MediaTypes: [CD, USBStick]\n      Inserted: false\n" +
			"      ConnectedVia: NotConnected\n      Image: null\n      Actions:\n" +
			"        \"#VirtualMedia.InsertMedia\": {target: " + path + "/Actions/VirtualMedia.InsertMedia}\n" +
			"        \"#VirtualMedia.EjectMedia\": {target: " + path + "/Actions/VirtualMedia.EjectMedia}\n"
	}
	return []machines.Change{
		machines.Replace(counted, "capabilities:\n", "capabilities:\n  virtual-media: {collection: "+mediaCollection+
			", protocols: [HTTP, HTTPS], protocolOptional: true, ejectKeepsImage: false}\n  network-links: {}\n"),
		machines.Replace(countedFile, "      EthernetInterfaces: {\"@odata.id\": /redfish/v1/Managers/1/EthernetInterfaces},\n",
			"      EthernetInterfaces: {\"@odata.id\": /redfish/v1/Managers/1/EthernetInterfaces},\n"+
				"      VirtualMedia: {\"@odata.id\": "+mediaCollection+"},\n"),
		machines.Replace(countedFile, "  - path: /redfish/v1/Managers/1/LogServices\n",
			"  - path: "+mediaCollection+"\n    style: bmc\n    allow: GET\n    collection:\n"+
				"      type: VirtualMediaCollection\n"+
				"      name: Virtual Media\n      members: ["+cdSlot+", "+stickSlot+"]\n"+
				slot(cdSlot, "Slot 1")+slot(stickSlot, "Slot 2")+"  - path: /redfish/v1/Managers/1/LogServices\n"),
	}
}

// isoOf is an ISO 9660 volume whose boot catalogue names image, a FAT volume, as the image that a UEFI firmware boots from
// the disc. The image's load size is stated as 0, which a firmware takes to be all that is left of the disc.
func isoOf(image []byte) []byte {
	const (
		block     = 2048
		root      = 20 // the root directory
		pathTable = 21
		catalogue = 19
		bootAt    = 22
	)
	pad := func(n int) int { return (n + block - 1) / block }
	total := bootAt + pad(len(image))
	iso := make([]byte, total*block)
	both32 := func(b []byte, v uint32) {
		binary.LittleEndian.PutUint32(b, v)
		binary.BigEndian.PutUint32(b[4:], v)
	}
	both16 := func(b []byte, v uint16) {
		binary.LittleEndian.PutUint16(b, v)
		binary.BigEndian.PutUint16(b[2:], v)
	}
	record := func(b []byte, name byte) {
		b[0] = 34
		both32(b[2:], root)
		both32(b[10:], block)
		b[25] = 2
		both16(b[28:], 1)
		b[32], b[33] = 1, name
	}
	pvd := iso[16*block:]
	pvd[0] = 1
	copy(pvd[1:], "CD001")
	pvd[6] = 1
	copy(pvd[8:], bytes.Repeat([]byte(" "), 64))
	copy(pvd[40:], "TYTO")
	both32(pvd[80:], uint32(total))
	both16(pvd[120:], 1)
	both16(pvd[124:], 1)
	both16(pvd[128:], block)
	both32(pvd[132:], 10)
	binary.LittleEndian.PutUint32(pvd[140:], pathTable)
	binary.BigEndian.PutUint32(pvd[148:], pathTable)
	record(pvd[156:], 0)
	for _, at := range []int{813, 830, 847, 864} { // the dates, which a volume need not state
		copy(pvd[at:], "0000000000000000")
	}
	pvd[881] = 1
	boot := iso[17*block:]
	boot[0] = 0
	copy(boot[1:], "CD001")
	boot[6] = 1
	copy(boot[7:], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(boot[71:], catalogue)
	end := iso[18*block:]
	end[0] = 255
	copy(end[1:], "CD001")
	end[6] = 1
	cat := iso[catalogue*block:]
	cat[0], cat[1] = 1, 0xEF
	cat[30], cat[31] = 0x55, 0xAA
	var sum uint16
	for i := 0; i < 32; i += 2 {
		sum += binary.LittleEndian.Uint16(cat[i:])
	}
	binary.LittleEndian.PutUint16(cat[28:], -sum)
	cat[32] = 0x88
	binary.LittleEndian.PutUint32(cat[40:], bootAt)
	dir := iso[root*block:]
	record(dir, 0)
	record(dir[34:], 1)
	table := iso[pathTable*block:]
	table[0] = 1
	binary.LittleEndian.PutUint32(table[2:], root)
	binary.LittleEndian.PutUint16(table[6:], 1)
	copy(iso[bootAt*block:], image)
	return iso
}

// imageAt is a server of the image under the name path, for the host's fetch, and its address.
func imageAt(t *testing.T, path string, data []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + path
}

// insert has the slot hold the image at address, over Redfish.
func (h *hosted) insert(slot, address string) {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"Image": address, "TransferProtocolType": "HTTP"})
	if got := h.Fetch(h.t, "POST", slot+"/Actions/VirtualMedia.InsertMedia", string(body)); got.Status/100 != 2 {
		h.t.Fatalf("InsertMedia %s = %d %s", slot, got.Status, got.Body)
	}
}

func (h *hosted) eject(slot string) {
	h.t.Helper()
	if got := h.Fetch(h.t, "POST", slot+"/Actions/VirtualMedia.EjectMedia", `{}`); got.Status/100 != 2 {
		h.t.Fatalf("EjectMedia %s = %d %s", slot, got.Status, got.Body)
	}
}

// usb waits for the guest to report a block device on USB that action says, and gives its name and kind.
func (h *hosted) usb(action string) (name, kind string) {
	h.t.Helper()
	for {
		got := h.console.wait("usb")
		if len(got) == 3 && got[0] == action {
			return got[1], got[2]
		}
	}
}

// Images that the operator inserts are plugged into the guest as it runs, and taken out as they are ejected.
func (h *hosted) sticksAndDiscs(img guest.Image) func(*testing.T) {
	return func(t *testing.T) {
		h.use(t)
		stick := imageAt(t, "/stick.img", bytes.Repeat([]byte("stick"), 2048))
		h.insert(stickSlot, stick)
		if name, kind := h.usb("add"); kind != "disk" {
			t.Errorf("the guest saw %s of kind %s come, want a disk", name, kind)
		}
		h.eject(stickSlot)
		if _, kind := h.usb("remove"); kind != "disk" {
			t.Errorf("the guest saw a %s go, want a disk", kind)
		}
		data, err := os.ReadFile(img.Path)
		testkit.Must(t, err)
		h.insert(cdSlot, imageAt(t, "/disc.iso", isoOf(data)))
		if name, kind := h.usb("add"); kind != "cd" {
			t.Errorf("the guest saw %s of kind %s come, want a CD", name, kind)
		}
		h.eject(cdSlot)
		if _, kind := h.usb("remove"); kind != "cd" {
			t.Errorf("the guest saw a %s go, want a CD", kind)
		}
	}
}

// An image that is a CD, and is asked to be booted from once, is what the guest boots.
func (h *hosted) discBoot(img guest.Image) func(*testing.T) {
	return func(t *testing.T) {
		h.use(t)
		data, err := os.ReadFile(img.Path)
		testkit.Must(t, err)
		h.insert(cdSlot, imageAt(t, "/disc.iso", isoOf(data)))
		h.override("Once", "Cd")
		h.reset("ForceRestart")
		h.bootedFrom("with the disc", "usb")
		if b := h.bootShown(); b.BootSourceOverrideEnabled != "Disabled" {
			t.Errorf("Redfish shows the request after its boot: %+v", b)
		}
		h.reset("ForceRestart")
		h.bootedFrom("the boot after", "disk0")
	}
}

// linkOf is the link status that Redfish shows for the system's interface with the id.
func (h *hosted) linkOf(id string) string {
	h.t.Helper()
	return h.shown(h.system+"/EthernetInterfaces/"+id, "LinkStatus")[0]
}

// linked waits for the guest to report that the interface name has its carrier as state says, "up" or "down".
func (h *hosted) linked(name, state string) {
	h.t.Helper()
	for {
		if got := h.console.wait("link"); len(got) == 2 && got[0] == name && got[1] == state {
			return
		}
	}
}

// A cable that the operator pulls is a carrier that the guest loses on that card alone, and a link that Redfish shows down;
// put back, both are up again. So it is with a link whose other end is down, and one that is both has neither until both end.
func (h *hosted) cable(t *testing.T) {
	h.use(t)
	testkit.Must(t, h.n.Host().Type("macs\n"))
	cards := h.console.wait("macs")
	if len(cards) != 4 {
		t.Fatalf("the guest reports its interfaces as %q", cards)
	}
	first, second := cards[0], cards[2]
	h.linked(first, "up")
	h.linked(second, "up")
	h.console.drop("link")
	h.act("cable", `{"computer":"host","port":"1","out":true}`)
	h.linked(first, "down")
	if got, other := h.linkOf("1"), h.linkOf("2"); got != "LinkDown" || other != "LinkUp" {
		t.Errorf("Redfish shows the links %s and %s with the first cable out", got, other)
	}
	h.act("cable", `{"computer":"host","port":"1","out":false}`)
	h.linked(first, "up")
	if got := h.linkOf("1"); got != "LinkUp" {
		t.Errorf("Redfish shows the link %s with the cable back", got)
	}
	h.act("link", `{"computer":"host","port":"1","up":false}`)
	h.linked(first, "down")
	h.act("cable", `{"computer":"host","port":"1","out":true}`)
	h.act("link", `{"computer":"host","port":"1","up":true}`)
	if got := h.linkOf("1"); got != "LinkDown" {
		t.Errorf("Redfish shows the link %s with its other end up and the cable out", got)
	}
	h.act("cable", `{"computer":"host","port":"1","out":false}`)
	h.linked(first, "up")
	// A cable that is out while the host is off is out in the guest that comes after it.
	h.act("cable", `{"computer":"host","port":"2","out":true}`)
	h.linked(second, "down")
	h.off("ForceOff")
	h.reset("On")
	h.booted()
	h.linked(second, "down")
	h.act("cable", `{"computer":"host","port":"2","out":false}`)
	h.linked(second, "up")
}
