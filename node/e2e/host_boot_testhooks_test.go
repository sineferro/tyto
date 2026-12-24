// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks && linux

package e2e_test

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/testing/guest"
)

// The boot options that the counted machine shows as a host in the program, and the device that each stands for.
const (
	netOption    = "Boot0010"
	diskOption   = "Boot0011"
	secondOption = "Boot0012"
	otherOption  = "Boot0013" // for no device
)

// hostBoot are the changes that give the counted machine a boot override, boot options with an order, and a no-boot state.
func hostBoot() []machines.Change {
	const options = countedSystem + "/BootOptions"
	resources := "  - path: " + options + "\n    style: bmc\n    allow: GET\n" +
		"    collection:\n      type: BootOptionCollection\n      name: Boot Options\n      members: ["
	var members, bodies []string
	for _, o := range [][2]string{
		{netOption, `UefiDevicePath: "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(02005E000009,0x1)/IPv4(0.0.0.0)"`},
		{diskOption, `UefiDevicePath: "PciRoot(0x1)/Pci(0x2,0x0)/NVMe(0x1,00-00-00-00-00-00-00-01)"`},
		{secondOption, "Alias: Hdd"}, {otherOption, "DisplayName: UEFI PXEv4"}} {
		members = append(members, options+"/"+o[0])
		bodies = append(bodies, "  - path: "+options+"/"+o[0]+"\n    style: bmc\n    allow: GET\n    build: BootOption\n"+
			"    version: v1_0_5\n    body: {Name: Boot Option, BootOptionReference: "+o[0]+", "+o[1]+"}\n")
	}
	members = append(members[1:], members[0]) // the collection is in another order than the one that the system boots by
	resources += strings.Join(members, ", ") + "]\n" + strings.Join(bodies, "")
	return []machines.Change{
		machines.Replace(countedFile, "    allow: GET\n    build: ComputerSystem\n",
			"    allow: GET, PATCH\n    build: ComputerSystem\n"),
		machines.Replace(countedFile, "      Actions:\n        \"#ComputerSystem.Reset\":\n",
			"      Boot:\n        BootSourceOverrideEnabled: Disabled\n        BootSourceOverrideMode: UEFI\n"+
				"        BootSourceOverrideTarget: None\n"+
				"        BootSourceOverrideTarget@Redfish.AllowableValues: [None, Pxe, UefiHttp, Hdd, BiosSetup, Cd, Usb]\n"+
				"        BootOptions: {\"@odata.id\": "+options+"}\n"+
				"        BootOrder: ["+strings.Join([]string{netOption, diskOption, secondOption, otherOption}, ", ")+"]\n"+
				"      Actions:\n        \"#ComputerSystem.Reset\":\n"),
		machines.Replace(countedFile, "  - path: /redfish/v1/Managers\n", resources+"  - path: /redfish/v1/Managers\n"),
		machines.Replace("platforms/counted/controllers/bmc/L1.yaml",
			"  stored-settings: {resources: [/redfish/v1/Managers/1]}\n",
			"  stored-settings: {resources: [/redfish/v1/Managers/1]}\n"+
				"  boot-override: {modes: [UEFI], enablements: [Disabled, Once, Continuous]}\n  boot-order: {}\n"),
		machines.Replace("platforms/counted/hardware.yaml", "  host: {complete: OSRunning}\n",
			"  host: {complete: OSRunning, noBoot: "+noBootState+"}\n"),
	}
}

// netBooted is a network that serves the guest's boot file by TFTP and, where over names a file of it, by HTTP from a server
// of the test's, on the address that the guest reaches the machine by.
func netBooted(t *testing.T, img guest.Image, over string) *vm.Network {
	t.Helper()
	n := &vm.Network{TFTP: filepath.Dir(img.Boot), Bootfile: filepath.Base(img.Boot)}
	if over == "" {
		return n
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // the address that the program maps the guest's gateway to
	testkit.Must(t, err)
	srv := &http.Server{Handler: http.FileServer(http.Dir(filepath.Dir(img.Boot))), ReadHeaderTimeout: failsafe}
	go srv.Serve(ln) //nolint:errcheck // ends with the test
	t.Cleanup(func() { srv.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	n.HTTP = "http://" + slirpHost + ":" + port + "/" + over
	return n
}

// slirpHost is the address by which the guest reaches the machine that runs it, on the program's own network.
const slirpHost = "10.0.2.2"

// patchBoot writes the system's Boot over Redfish.
func (h *hosted) patchBoot(members string) {
	h.t.Helper()
	if got := h.Fetch(h.t, "PATCH", h.system, `{"Boot":{`+members+`}}`); got.Status/100 != 2 {
		h.t.Fatalf("PATCH the boot with %s = %d %s", members, got.Status, got.Body)
	}
}

func (h *hosted) override(enabled, target string) {
	h.t.Helper()
	h.patchBoot(`"BootSourceOverrideEnabled":"` + enabled + `","BootSourceOverrideTarget":"` + target + `"`)
}

// bootShown is the system's Boot over Redfish.
func (h *hosted) bootShown() (b struct {
	BootSourceOverrideEnabled, BootSourceOverrideTarget string
	BootOrder                                           []string
}) {
	h.t.Helper()
	var sys struct{ Boot any }
	sys.Boot = &b
	testkit.Must(h.t, json.Unmarshal(h.Fetch(h.t, "GET", h.system).Body, &sys))
	return b
}

// ipmiRequest is whether the boot flags over IPMI ask for a device.
func (h *hosted) ipmiRequest() bool {
	h.t.Helper()
	b := h.chassis(0x09, 5, 0, 0)
	if len(b) < 4 {
		h.t.Fatalf("the boot flags: % x", b)
	}
	return b[2]&0x80 != 0 && b[3]&0x3c != 0
}

// bootEntry is an entry of the firmware's boot order as the guest reads it.
type bootEntry struct {
	number string
	device string // what its device path leads to: net, disk0, disk1, or "" for anything else
}

func efiEntry(t *testing.T, s string) bootEntry {
	t.Helper()
	number, path, _ := strings.Cut(s, "=")
	b, err := hex.DecodeString(path)
	if err != nil {
		t.Fatalf("the guest reports an entry as %q", s)
	}
	const root, nvme, ipv4 = "02010c00d041030a00000000", "03171000", "030c1b00"
	e := bootEntry{number: number}
	switch text := hex.EncodeToString(b); {
	case strings.HasPrefix(text, root+"010106000010") && strings.Contains(text, ipv4) && !strings.Contains(text, "0318"):
		e.device = "net"
	case strings.HasPrefix(text, root+"010106000010") && strings.Contains(text, ipv4):
		e.device = "http"
	case strings.HasPrefix(text, root+"010106000011"+nvme):
		e.device = "disk0"
	case strings.HasPrefix(text, root+"010106000111"+nvme):
		e.device = "disk1"
	case strings.HasPrefix(text, root+"01010600001d"):
		e.device = "usb"
	}
	return e
}

// boots is the entry that the guest booted from and the firmware's order.
func (h *hosted) boots() (bootEntry, []bootEntry) {
	h.t.Helper()
	testkit.Must(h.t, h.n.Host().Type("boots\n"))
	got := h.console.wait("boots")
	if len(got) < 2 {
		h.t.Fatalf("the guest reports its boot order as %q", got)
	}
	var order []bootEntry
	for _, s := range got[1:] {
		order = append(order, efiEntry(h.t, s))
	}
	return efiEntry(h.t, got[0]), order
}

// bootedFrom waits for the guest's next boot, and requires it to be from device.
func (h *hosted) bootedFrom(what, device string) {
	h.t.Helper()
	h.booted()
	if at, order := h.boots(); at.device != device {
		h.t.Errorf("%s: the guest booted from %+v of %+v, want %s", what, at, order, device)
	}
}

// devicesIn are the devices of entries in order, each once.
func devicesIn(entries []bootEntry) []string {
	var out []string
	for _, e := range entries {
		if e.device != "" && !slices.Contains(out, e.device) {
			out = append(out, e.device)
		}
	}
	return out
}

// requestNetwork asks for one boot by network over Redfish, which IPMI then shows as a request.
func (h *hosted) requestNetwork(t *testing.T) {
	h.use(t)
	h.override("Once", "Pxe")
	if !h.ipmiRequest() {
		t.Error("IPMI shows no request")
	}
}

// bootedFromNetwork requires the boot that the guest has made to have been by network, and the request to be spent: of
// neither Redfish nor IPMI is it a request any more.
func (h *hosted) bootedFromNetwork(t *testing.T) {
	h.use(t)
	if at, order := h.boots(); at.device != "net" {
		t.Errorf("with the request the guest booted from %+v of %+v, want net", at, order)
	}
	if b := h.bootShown(); b.BootSourceOverrideEnabled != "Disabled" || b.BootSourceOverrideTarget != "None" {
		t.Errorf("Redfish shows the request after its boot: %+v", b)
	}
	if h.ipmiRequest() {
		t.Error("IPMI shows the request after its boot")
	}
}

// An HTTP boot is asked for and taken once, from the address that the network states, and the boot after it is the disk's.
func (h *hosted) httpBoot(t *testing.T) {
	h.use(t)
	h.override("Once", "UefiHttp")
	h.reset("ForceRestart")
	h.bootedFrom("with the request for an HTTP boot", "http")
	h.reset("ForceRestart")
	h.bootedFrom("the boot after", "disk0")
}

// A continuous override is of every boot until it is withdrawn. Its recording is of processes 1 to 3: before it, and two
// boots of it, the second of which goes on to the one after it.
func (h *hosted) continuousBoot(t *testing.T) {
	h.use(t)
	_, was := h.boots()
	h.override("Continuous", "Pxe")
	for range 2 {
		h.reset("ForceRestart")
		h.booted()
		at, order := h.boots()
		if at.device != "net" {
			t.Errorf("with the override the guest booted from %+v", at)
		}
		if !slices.Equal(order, was) {
			t.Errorf("the guest reads the order %+v, want its own %+v", order, was)
		}
	}
	h.override("Disabled", "None")
	h.reset("ForceRestart")
	h.bootedFrom("with none", "disk0")
}

// A request that the host is armed to ignore is spent on a default boot, and the one after it is taken. Its recording goes on
// in process 3, and the request that works is of process 4.
func (h *hosted) ignoredBoot(t *testing.T) {
	h.use(t)
	armHost(t, h.replay, statekey.FaultIgnoreOverride, "")
	h.override("Once", "Pxe")
	h.reset("ForceRestart")
	h.bootedFrom("with the request ignored", "disk0")
	if got := h.valueOf(statekey.Region(hostComputer, statekey.BootIgnored)); got != "Pxe" {
		t.Errorf("the machine says it ignored %q", got)
	}
	h.override("Once", "Pxe")
	h.reset("ForceRestart")
	h.bootedFrom("with the request after it", "net")
}

// The firmware's setup, or its menu, opens at a request for it, which is no boot, and the next boot is as any.
func (h *hosted) setupBoot(t *testing.T) {
	h.use(t)
	h.override("Once", "BiosSetup")
	h.reset("ForceRestart")
	h.await("the request taken", func(v machine.Instant) bool {
		got, _ := v.Value(statekey.Region(hostComputer, statekey.BootConsumed))
		return got.Text == "BiosSetup"
	})
	h.pid()
	if got := h.console.firmware(); !strings.Contains(got, "FvFile(") {
		t.Errorf("the firmware last started %q", got)
	}
	if got := h.valueOf(statekey.Region(hostComputer, statekey.BootProgress)); got == complete {
		t.Error("the boot is complete in the setup")
	}
	h.reset("ForceRestart")
	h.bootedFrom("the boot after the setup", "disk0")
}

// An order written over Redfish is the one that the guest reads.
func (h *hosted) orderWritten(t *testing.T) {
	h.use(t)
	h.off("ForceOff")
	h.patchBoot(`"BootOrder":["` + strings.Join([]string{diskOption, netOption, otherOption, secondOption}, `","`) + `"]`)
	h.reset("On")
	h.bootedFrom("with an order written", "disk0")
	if _, order := h.boots(); !slices.Equal(devicesIn(order), []string{"disk0", "net", "disk1", "http"}) {
		t.Errorf("the guest reads the order %+v", order)
	}
}

// An order that the guest writes is the one that Redfish shows once the guest reboots. The option that stands for no device
// keeps its place.
func (h *hosted) orderByGuest(t *testing.T) {
	h.use(t)
	_, order := h.boots()
	rank := map[string]int{"disk0": 0, "disk1": 1, "net": 3}
	by := func(e bootEntry) int {
		if r, ok := rank[e.device]; ok {
			return r
		}
		return 2
	}
	slices.SortStableFunc(order, func(a, b bootEntry) int { return cmp.Compare(by(a), by(b)) })
	var numbers []string
	for _, e := range order {
		numbers = append(numbers, e.number)
	}
	testkit.Must(t, h.n.Host().Type("setboots "+strings.Join(numbers, " ")+"\n"))
	if got := h.console.wait("setboots"); !slices.Equal(got, numbers) {
		t.Fatalf("the guest reported its write as %q", got)
	}
	resets := h.resets()
	testkit.Must(t, h.n.Host().Type("reboot\n"))
	h.await("the reset counted", func(machine.Instant) bool { return h.resets() == resets+1 })
	h.bootedFrom("with the guest's order", "disk0")
	want := []string{diskOption, secondOption, otherOption, netOption}
	if got := h.bootShown().BootOrder; !slices.Equal(got, want) {
		t.Errorf("Redfish shows the order %v, want %v", got, want)
	}
	if _, now := h.boots(); !slices.Equal(now, order) {
		t.Errorf("the guest reads the order %+v after its reboot, want its own %+v", now, order)
	}
}

// A host armed to find nothing to boot shows the platform's no-boot state, and boots once the fault is cleared.
func (h *hosted) nothingToBoot(t *testing.T) {
	h.use(t)
	armHost(t, h.replay, statekey.FaultNoBoot, "")
	h.reset("ForceRestart")
	h.await("the no-boot state", reads(statekey.BootProgress, noBootState))
	h.pid()
	clearHost(t, h.replay, statekey.FaultNoBoot)
	h.reset("ForceRestart")
	h.bootedFrom("once it is cleared", "disk0")
}
