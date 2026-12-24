// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
)

// What a device names must be of the machine or the capture, or the start is refused.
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

// refusedDevice checks that a start of the counted machine with a change is refused for a device.
func refusedDevice(t *testing.T, what, want string, change machines.Change) {
	t.Helper()
	want = "controllers/bmc/L1.yaml: " + want
	var d *DeviceError
	if err := refusal(t, "counted", change); !errors.As(err, &d) || d.Error() != want {
		t.Errorf("%s: %v, want %q", what, err, want)
	}
}
