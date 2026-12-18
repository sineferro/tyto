// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/ipmi/records"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/ipmiclient"
	"github.com/sineferro/tyto/testing/machines"
)

// The commands of the FRU inventory devices, and what the counted machine serves by them.
const (
	getInventory  = 0x10
	readInventory = 0x11

	mostRead = 24   // the bytes that a read gives at most, as the counted family has it
	notThere = 0xd3 // the family's code of a device that is not there

	countedChassis = "/redfish/v1/Chassis/1"
	countedCard    = "/redfish/v1/Chassis/1/PCIeDevices/Card1"
)

// countedDevices are the contents of the counted machine's devices, worked out by hand from the tables of the FRU information
// storage definition: the common header, and then each area with its checksum.
var countedDevices = []string{
	"010001050d0000ec" +
		"010417" + "c7" + "4348532d313030" + "cc" + "53594e2d4348532d30303031" + "c5" + "726f772041" + "c1" + "83" +
		"010800" + "18cdf0" + "c9" + "53796e746865746963" + "ca" + "4d61696e20426f617264" + "c8" + "4252442d30303031" + "c7" +
		"4252442d323030" + "c3" + "662e31" + "c5" + "6669727374" + "c0" + "c1" + "00000000000000" + "65" +
		"010919" + "c9" + "53796e746865746963" + "cc" + "436f756e746564204e6f6465" + "c6" + "4e4f44452d31" + "c5" + "76312d3030" +
		"cc" + "53594e2d4348532d30303031" + "c6" + "7261636b2037" + "c3" + "662e32" + "c2" + "4f6e" + "c1" +
		"00000000" + "8c",
	"01000001000800f6" +
		"010700" + "00d2f0" + "c9" + "53796e746865746963" + "cc" + "436f756e7465642043617264" + "cc" +
		"53594e2d4352442d30303031" + "c7" + "4352442d333030" + "c0" + "c1" + "000000" + "df" +
		"c0" + "02" + "03" + "fa" + "41" + "010203" + "d1" + "82" + "00" + "00" + "ad",
	"01000000000100fe" + "c0" + "82" + "01" + "ff" + "be" + "01",
}

// device is the contents of a device as they are read by so many bytes at once.
func (l *lan) device(s *ipmiclient.Session, id uint8, by int) []byte {
	l.t.Helper()
	info := l.answers("the size of a device", s, 0, storageFn, getInventory, id)
	if len(info) != 3 || info[2] != 0 {
		l.t.Fatalf("the size of device %d is % x, want one that is read by bytes", id, info)
	}
	var out []byte
	for size := int(info[0]) | int(info[1])<<8; len(out) < size; {
		got := l.part(s, id, len(out), by)
		if len(got) == 0 {
			l.t.Fatalf("a read at %d of %d gives nothing", len(out), size)
		}
		out = append(out, got...)
	}
	return out
}

// part is one read of a device.
func (l *lan) part(s *ipmiclient.Session, id uint8, offset, count int) []byte {
	l.t.Helper()
	got := l.answers("a part of a device", s, 0, storageFn, readInventory, id, byte(offset), byte(offset>>8), byte(count))
	if len(got) == 0 || int(got[0]) != len(got)-1 {
		l.t.Fatalf("a part of a device is % x, want it after its size", got)
	}
	return got[1:]
}

// areas are the areas of a device.
func (l *lan) areas(s *ipmiclient.Session, id uint8) records.FRU {
	l.t.Helper()
	f, err := records.DecodeFRU(l.device(s, id, 255))
	if err != nil {
		l.t.Fatalf("device %d: %v", id, err)
	}
	return f
}

// absent checks that both commands say a device is not there.
func (l *lan) absent(what string, s *ipmiclient.Session, id, code uint8) {
	l.t.Helper()
	l.answers(what+": its size", s, code, storageFn, getInventory, id)
	l.answers(what+": its first bytes", s, code, storageFn, readInventory, id, 0, 0, 8)
}

// replaces puts another part in the place of one.
func replaces(t *testing.T, r *replay, part, serial string) {
	t.Helper()
	operated(t, r.n, "replace", `{"component":"`+part+`","serial":"`+serial+`"}`)
}

// shownText is the text that Redfish shows at a property.
func shownText(t *testing.T, r *replay, path, pointer string) string {
	t.Helper()
	text, err := strconv.Unquote(servedLiteral(t, r, path, pointer))
	if err != nil {
		t.Fatalf("%s#%s: %v", path, pointer, err)
	}
	return text
}

func TestIPMIDevices(t *testing.T) {
	t.Parallel()
	t.Run("T-IPMI-050", func(t *testing.T) {
		t.Parallel()
		t.Run("every device", everyDevice)
		t.Run("a family that states no form", func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "counted",
				machines.Replace(countedFamily, "      noDevice: {value: 0xd3, from: manual}\n", "")))
			l := lanOf(t, r)
			s := l.in(replayAccount)
			operated(t, r.n, "remove", `{"component":"card1"}`)
			l.absent("a device without its part", s, 1, 0xcb)
		})
	})
	t.Run("T-IPMI-051", sameIdentity)
	t.Run("T-IPMI-052", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "counted"))
		l := lanOf(t, r)
		s := l.in(replayAccount)
		for _, c := range []struct {
			part, serial, path string
			over               func() string
		}{
			{"card1", "SYN-CRD-0002", countedCard, func() string { return l.areas(s, 1).Board.SerialNumber }},
			{"chassis", "SYN-CHS-0002", countedChassis, func() string { return l.areas(s, 0).Chassis.SerialNumber }},
		} {
			was := c.over()
			replaces(t, r, c.part, c.serial)
			if shown, over := shownText(t, r, c.path, "/SerialNumber"), c.over(); was == c.serial || shown != c.serial ||
				over != c.serial {
				t.Errorf("%s replaced: Redfish shows %s and the device %s, which was %s; want %s on both", c.part, shown,
					over, was, c.serial)
			}
		}
	})
}

func everyDevice(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	reads := func(id int) {
		t.Helper()
		want, err := hex.DecodeString(countedDevices[id])
		if err != nil {
			t.Fatal(err)
		}
		for _, by := range []int{7, mostRead, 255} {
			if got := l.device(s, uint8(id), by); !bytes.Equal(got, want) { //nolint:gosec // there are three
				t.Errorf("device %d by %d bytes is\n% x, want\n% x", id, by, got, want)
			}
		}
	}
	for id := range countedDevices {
		reads(id)
	}
	if got := l.part(s, 0, 0, 255); len(got) != mostRead {
		t.Errorf("a read of 255 bytes gives %d, want the %d that the family has", len(got), mostRead)
	}
	l.absent("an id that has none", s, 3, notThere)
	l.answers("past the end", s, 0xc9, storageFn, readInventory, 2, 14, 0, 1)
	operated(t, r.n, "remove", `{"component":"card1"}`)
	l.absent("the device of a card that is gone", s, 1, notThere)
	reads(0)
	replaces(t, r, "card1", "SYN-CRD-0001")
	reads(1)
}

// Each text that has a source is what Redfish shows of it, as the machine starts and once every one that can has changed.
func sameIdentity(t *testing.T) {
	t.Parallel()
	const read = "    allow: GET\n    build: Chassis\n    version: v1_29_0\n    body:\n      Name: Chassis\n"
	r := modelServed(t, levelRig(t, "counted",
		machines.Replace(countedMachine, read, strings.Replace(read, "GET", "GET, PATCH", 1)),
		machines.Replace(countedSet, "stored-settings: {resources: [/redfish/v1/Managers/1]}", "stored-settings: {resources: "+
			"[/redfish/v1/Managers/1, "+countedChassis+"], pointers: [{pointer: /AssetTag, kind: string}]}")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	alike := func(what string) (shown []string) {
		t.Helper()
		own, card := l.areas(s, 0), l.areas(s, 1)
		for _, c := range []struct{ name, over, path, pointer string }{
			{"the chassis' part number", own.Chassis.PartNumber, countedChassis, "/PartNumber"},
			{"the chassis' serial number", own.Chassis.SerialNumber, countedChassis, "/SerialNumber"},
			{"the product's version", own.Product.Version, "/redfish/v1/Managers/1", "/FirmwareVersion"},
			{"the product's serial number", own.Product.SerialNumber, countedChassis, "/SerialNumber"},
			{"the product's asset tag", own.Product.AssetTag, countedChassis, "/AssetTag"},
			{"the card's serial number", card.Board.SerialNumber, countedCard, "/SerialNumber"},
			{"the card's part number", card.Board.PartNumber, countedCard, "/PartNumber"},
		} {
			text := shownText(t, r, c.path, c.pointer)
			if text == "" || c.over != text {
				t.Errorf("%s, %s is %q over IPMI and %q over Redfish", what, c.name, c.over, text)
			}
			shown = append(shown, text)
		}
		if power := powerState(t, r); len(own.Product.Custom) != 1 || own.Product.Custom[0] != power {
			t.Errorf("%s, the power is %q over IPMI and %s over Redfish", what, own.Product.Custom, power)
		}
		return shown
	}
	before := alike("at the start")
	replaces(t, r, "card1", "SYN-CRD-0003")
	replaces(t, r, "chassis", "SYN-CHS-0003")
	if got := r.fetch(t, "PATCH", countedChassis, `{"AssetTag":"rack 9"}`); got.Status/100 != 2 {
		t.Fatalf("the asset tag = %d %s", got.Status, got.Body)
	}
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	after := alike("after it")
	for n, changed := range []bool{false, true, false, true, true, true, false} {
		if before[n] != after[n] != changed {
			t.Errorf("text %d was %q and is %q", n, before[n], after[n])
		}
	}
}

// Without devices the commands are served and find none.
func TestIPMINoDevices(t *testing.T) {
	t.Parallel()
	l := lanOf(t, modelServed(t, levelRig(t, "surface")))
	l.absent("the controller's own device", l.in(replayAccount), 0, 0xcb)
}

// Each read is of the device as it is then, so a replaced part may come between the two halves of a serial number.
func TestIPMIDeviceReplacedBetweenReads(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	was := l.device(s, 1, 255)
	half := bytes.Index(was, []byte("SYN-CRD-0001")) + 10
	first := l.part(s, 1, half-10, 10)
	replaces(t, r, "card1", "SYN-CRD-4567")
	rest := l.part(s, 1, half, len(was))
	if joined := slices.Concat(was[:half-10], first, rest); string(joined[half-10:half+2]) != "SYN-CRD-0067" {
		t.Errorf("the halves are %q, want the first of the card that was and the second of the one that is",
			joined[half-10:half+2])
	} else if _, err := records.DecodeFRU(slices.Concat(joined, l.device(s, 1, 255)[len(joined):])); err == nil {
		t.Error("what was read across the replacement passes for one device")
	}
	if got := l.areas(s, 1).Board.SerialNumber; got != "SYN-CRD-4567" {
		t.Errorf("read again the serial number is %q", got)
	}
}

// A text that no area can hold is an empty field from the moment it comes, and stops neither a restore nor a move.
func TestIPMIDeviceUnfitText(t *testing.T) {
	t.Parallel()
	for name, serial := range map[string]string{"of one character": "7", "too long": "SYN-" + strings.Repeat("7", 60)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "counted", countedApart()...))
			replaces(t, r, "card1", serial)
			shows := func(what string) {
				t.Helper()
				l := lanOf(t, r)
				card := l.areas(l.in(replayAccount), 1).Board
				if card.SerialNumber != "" || card.ProductName != "Counted Card" || card.PartNumber != "CRD-300" {
					t.Errorf("%s the card is %+v, want it whole but for an empty serial number", what, card)
				}
				if got := shownText(t, r, countedCard, "/SerialNumber"); got != serial {
					t.Errorf("%s Redfish shows the serial number %q", what, got)
				}
			}
			shows("replaced,")
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			shows("after a move,")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
			shows("after a restore,")
		})
	}
}

// A stale surface answers with the devices it went stale with, whether their parts are there still or not.
func TestIPMIDevicesStale(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "\nipmi:\n",
		"\n  surface-life: {ipmi: {restart: 30s}}\nipmi:\n")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	ipmiSet(t, r.n, "stale", 204)
	replaces(t, r, "chassis", "SYN-CHS-0002")
	operated(t, r.n, "remove", `{"component":"card1"}`)
	for id, want := range countedDevices {
		if got := hex.EncodeToString(l.device(s, uint8(id), 255)); got != want { //nolint:gosec // there are three
			t.Errorf("stale, device %d is\n%s, want\n%s", id, got, want)
		}
	}
	l.absent("stale, an id that has none", s, 3, notThere)
	ipmiSet(t, r.n, "up", 204)
	l.absent("up again, the device of the card", s, 1, notThere)
	if got := l.areas(s, 0).Chassis.SerialNumber; got != "SYN-CHS-0002" {
		t.Errorf("up again, the serial number is %q", got)
	}
}

// The devices tell what the controller believes, as Redfish does.
func TestIPMIDevicesBelieve(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "desync", machines.Replace("platforms/desync/controllers/bmc/L1.yaml", "ipmi: {}",
		"ipmi: {fru: [{id: 0, product: {custom: [{source: host.power}, {source: host.boot-enabled}]}}]}")))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	both := func(what, power string) {
		t.Helper()
		got, shown := powerState(t, r), l.areas(s, 0).Product.Custom
		if got != power || !slices.Equal(shown, []string{power, ""}) {
			t.Errorf("%s: Redfish shows %s and the device %q, want %s on both, and nothing beside it", what, got, shown, power)
		}
	}
	powered(t, r, "ForceOff")
	advanced(t, r.n, "2s")
	both("off", "Off")
	adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-on"}`)
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	both("a power-on lost", "Off")
	powered(t, r, "On")
	advanced(t, r.n, "2s")
	both("on", "On")
}

// A text whose source has no valid value is an empty field.
func TestIPMIDeviceInvalidText(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "custom: [{source: host.power}]",
		`custom: [{source: "q:card1.temp0"}, {source: host.power}]`)))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	holds(t, r, "card1.temp0", "41.5")
	for _, want := range [][]string{{"41.5", "On"}, {"", "Off"}} {
		if got := l.areas(s, 0).Product.Custom; !slices.Equal(got, want) {
			t.Errorf("the temperature of the card and the power are %q, want %q", got, want)
		}
		powered(t, r, "ForceOff")
		advanced(t, r.n, "2s")
	}
}

// A pin is of what Redfish shows alone, whichever way a text is bound.
func TestIPMIDevicesPinned(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted"))
	l := lanOf(t, r)
	s := l.in(replayAccount)
	before, revision := l.device(s, 0, 255), l.revision(s)
	for _, at := range [][2]string{{countedChassis, "/SerialNumber"}, {countedChassis, "/AssetTag"},
		{"/redfish/v1/Managers/1", "/FirmwareVersion"}} {
		adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
			`{"controller":"bmc","path":"`+at[0]+`","pointer":"`+at[1]+`","value":"v9-99"}`)
		if got := shownText(t, r, at[0], at[1]); got != "v9-99" {
			t.Fatalf("Redfish shows %s at %s, want the pin", got, at)
		}
	}
	if got := l.device(s, 0, 255); !bytes.Equal(got, before) {
		t.Errorf("pinned over Redfish the device is\n% x, want\n% x", got, before)
	}
	if got := l.revision(s); got != revision {
		t.Errorf("pinned over Redfish the firmware revision is % x, want % x", got, revision)
	}
}

// A text of a resource is gone while Redfish does not find the resource, whose own reading the controller cannot read, and a pin
// that has Redfish find it is no reading. One that Redfish only lists nowhere keeps its texts.
func TestIPMIDeviceDropped(t *testing.T) {
	t.Parallel()
	const sensor = "/redfish/v1/Chassis/1/Sensors/CardTemp"
	for form, status := range map[string]int{"dropped": 404, "unlisted": 200} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			r := modelServed(t, levelRig(t, "counted", machines.Replace(countedFamily, "resource: dropped", "resource: "+form),
				machines.Replace(countedSet, "custom: [{source: host.power}]",
					`custom: [{source: "`+sensor+`#/Name"}, {source: host.power}]`)))
			l := lanOf(t, r)
			s := l.in(replayAccount)
			name := shownText(t, r, sensor, "/Name")
			shows := func(what string, status int, text string) {
				t.Helper()
				if got := r.fetch(t, "GET", sensor).Status; got != status {
					t.Errorf("%s the sensor answers %d, want %d", what, got, status)
				}
				if got := l.areas(s, 0).Product.Custom; !slices.Equal(got, []string{text, "On"}) {
					t.Errorf("%s the texts are %q, want %q and the power", what, got, text)
				}
			}
			shows("with the card", 200, name)
			operated(t, r.n, "remove", `{"component":"card1"}`)
			left := map[int]string{404: "", 200: name}[status]
			shows("without it", status, left)
			adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
				`{"controller":"bmc","path":"`+sensor+`","pointer":"/Reading","value":1}`)
			shows("with a pinned reading", 200, left)
		})
	}
}

// What a device names must be of the machine or the capture, at the check of a roost and at a start alike.
func TestIPMIDevicesRefused(t *testing.T) {
	t.Parallel()
	const serial, tag = `serialNumber: {source: "q:card1.serial"}`, `assetTag: {source: "/redfish/v1/Chassis/1#/AssetTag"}`
	of := func(key, source string) string { return key + `: {source: "` + source + `"}` }
	for _, c := range []struct {
		was, stated string
		at          string
		want        error
	}{
		{"part: card1", "part: card9", "1/part", errNoPart},
		{serial, of("serialNumber", "q:card9.serial"), "1/board/serialNumber", errNoSource},
		{serial, of("serialNumber", "nothing"), "1/board/serialNumber", errNoSource},
		{"custom: [{source: host.power}]", "custom: [{source: host.power}, {source: host.link-set}]", "0/product/custom/1",
			errNoSource},
		{tag, of("assetTag", "/redfish/v1/Chassis/9#/AssetTag"), "0/product/assetTag", errNoTextAt},
		{tag, of("assetTag", "/redfish/v1/Chassis/1#/Asset"), "0/product/assetTag", errNoTextAt},
		{tag, of("assetTag", "/redfish/v1/Chassis/1#/Sensors"), "0/product/assetTag", errNoTextAt},
		{tag, of("assetTag", "/redfish/v1/Systems/1#/Name/0"), "0/product/assetTag", errNoTextAt},
	} {
		refusedDevice(t, c.stated, "/ipmi/fru/"+c.at+": "+c.want.Error(), machines.Replace(countedSet, c.was, c.stated))
	}
	// A text that no area can hold is refused where the machine starts with it.
	refusedDevice(t, "a place with a text of one character", "/ipmi/fru/0/product/assetTag: "+platform.ErrUnfit.Error(),
		machines.Replace(countedMachine, "AssetTag: rack 7", "AssetTag: r"))
	refusedDevice(t, "a place with no text", "/ipmi/fru/0/product/assetTag: "+errNoTextAt.Error(),
		machines.Replace(countedMachine, "AssetTag: rack 7", "AssetTag: ~"))
	refusedDevice(t, "a serial number too long", "/ipmi/fru/1/board/serialNumber: "+platform.ErrUnfit.Error(),
		machines.Replace(countedMachine, "SYN-CRD-0001", "SYN-"+strings.Repeat("7", 60)))
}

// A move to a level that starts with a text that no area can hold is refused, as a start there is, and the node goes on at its
// own.
func TestIPMIDeviceMoveRefused(t *testing.T) {
	t.Parallel()
	const card = "  - path: " + countedCard + "\n    style: bmc\n    allow: GET\n    build: PCIeDevice\n    version: v1_14_0\n" +
		"    body: {Name: Card 1, SerialNumber: SYN-CRD-0001, PartNumber: CRD-300, Status: {State: Enabled, Health: OK}}\n"
	at := func(on, serial string) string {
		return strings.NewReplacer("    style:", "    when: "+on+"\n    style:", "SYN-CRD-0001", serial).Replace(card)
	}
	r := modelServed(t, levelRig(t, "counted", append(countedApart(),
		machines.Replace(countedMachine, card, at(`["!l2"]`, "SYN-CRD-0001")+at("[l2]", "SYN-"+strings.Repeat("7", 60))))...))
	var bad *DeviceError
	err := r.n.level("b2")
	want := "controllers/bmc/L2.yaml: /ipmi/fru/1/board/serialNumber: " + platform.ErrUnfit.Error()
	if !errors.As(err, &bad) || bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l := lanOf(t, r)
	if got := l.areas(l.in(replayAccount), 1).Board.SerialNumber; got != "SYN-CRD-0001" {
		t.Errorf("after the refusal the serial number is %q", got)
	}
}

// failures is a capture of failures alone, whose bodies have a text too.
type failures struct{ controller.Recorded }

func (failures) Captured(string) (controller.Resource, bool) {
	return controller.Resource{Status: 500, Body: []byte(`{"AssetTag":"rack 7"}`)}, true
}

// A failure that was captured holds no text of the resource.
func TestTextOfFailure(t *testing.T) {
	t.Parallel()
	got, err := textAt(failures{}, controller.Place{Path: countedChassis, Pointer: "/AssetTag"})
	if !errors.Is(err, errNoTextAt) {
		t.Errorf("a failure holds %q, %v", got, err)
	}
}

// refusedDevice checks that a check of the counted machine with a change, and a start of it, are refused for a device.
func refusedDevice(t *testing.T, what, want string, change machines.Change) {
	t.Helper()
	cfg := levelRig(t, "counted", change)
	_, started := cfg.New(t, clock.NewDriven(epoch))
	want = "controllers/bmc/L1.yaml: " + want
	for by, err := range map[string]error{"a check": cfg.Check(t), "a start": started} {
		var d *DeviceError
		if !errors.As(err, &d) || d.Error() != want {
			t.Errorf("%s of %s: %v, want %q", by, what, err, want)
		}
	}
}

// The status lists what of the devices no replaced part changes, and where they and the locators do not agree.
func TestIPMIDeviceRows(t *testing.T) {
	t.Parallel()
	const devices = "  fru:\n"
	locator := func(id, device, more string) string {
		return "    - {id: " + id + ", fruLocator: {device: " + device + ", " + more + "}}\n"
	}
	r := modelServed(t, levelRig(t, "counted", machines.Replace(countedSet, "logical: true, deviceType: 0x10",
		"logical: true, device: 1, deviceType: 0x10"), machines.Replace(countedSet, devices,
		locator("0x400", "5", "logical: true, accessAddress: 0x20")+locator("0x401", "3", "logical: true, accessAddress: 0x20")+
			locator("0x402", "6", "logical: true, accessAddress: 0x22")+locator("0x403", "0x50", "accessAddress: 0x20")+
			locator("0x404", "8", "logical: true, accessAddress: 0x20, lun: 1")+
			locator("0x405", "9", "logical: true, accessAddress: 0x20, channel: 1")+
			devices+"    - {id: 4, board: {serialNumber: {value: BRD-0002}}}\n"+
			"    - {id: 5, part: card1, raw: 01000000000000ff}\n"+
			"    - {id: 6, board: {productName: {source: host.power}}}\n")))
	var got []string
	for _, s := range r.n.Validity().Source {
		if strings.HasPrefix(s.Name, "IPMI ") && (s.Name == "IPMI device" || strings.Contains(s.Name, "FRU") &&
			s.Name != "IPMI most bytes per FRU read") {
			got = append(got, s.Name+": "+s.Value.(string)+" from "+s.From)
		}
	}
	slices.Sort(got)
	want := []string{
		"IPMI FRU devices of bytes alone: of devices 5, 2 from manual",
		"IPMI FRU devices without a locator: of devices 4, 6, 2 from manual",
		"IPMI FRU locators of no device: of records 0x0401 from manual",
		"IPMI code of a FRU device that is not there: 0xd3 from manual",
		"IPMI constant FRU devices: of devices 4 from manual",
		"IPMI constant FRU texts: of device 0 chassis/custom/0, board/manufacturer, board/productName, board/serialNumber, " +
			"board/partNumber, board/fileID, board/custom/0, board/custom/1, product/manufacturer, product/name, " +
			"product/partNumber, product/fileID; of device 1 board/manufacturer, board/productName from manual",
		"IPMI device: id 33, revision 3, manufacturer 658188, product 3342, supports sensors sdrs sel fru chassis, " +
			"auxiliary 01 02 03 04 from manual",
	}
	if !slices.Equal(got, want) {
		t.Errorf("listed are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
