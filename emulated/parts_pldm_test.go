// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/qemu/devices/pldm"
	"github.com/sineferro/roost/platform"
)

func pldmBoard() *platform.Recipe {
	r := board()
	r.I2C = []platform.RecipeI2C{{Bus: "aspeed.i2c.bus.1", Address: 0x1d, Kind: platform.PartPLDM, Controller: 0x10,
		Of: "gpu1", Firmware: "fw", IANA: 32473, UUID: "6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43", Component: 1}}
	return r
}

func TestFirmwareDevicePart(t *testing.T) {
	t.Run("T-EMUC-132", func(t *testing.T) {
		t.Run("a target at the address and a controller on the bus, each with its socket", func(t *testing.T) {
			r := pldmBoard()
			args, err := commandLine(r, played(t, r), "/run/node/bmc", macs, "127.0.0.1:8443", "", true, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			pair(t, args, "-chardev", "socket,id=i2c0,path=/run/node/bmc/i2c0.sock,server=on,wait=off")
			pair(t, args, "-device", "i2c-extern,chardev=i2c0,bus=aspeed.i2c.bus.1,address=0x1d")
			pair(t, args, "-chardev", "socket,id=i2c0c,path=/run/node/bmc/i2c0c.sock,server=on,wait=off")
			pair(t, args, "-device", "i2c-extern-controller,chardev=i2c0c,bus=aspeed.i2c.bus.1")
		})
		t.Run("the controller's socket is measured too", func(t *testing.T) {
			// the target's path fits to the byte, the controller's is one longer
			dir := "/" + strings.Repeat("d", maxSocket-len("//i2c0.sock"))
			_, err := commandLine(pldmBoard(), played(t, pldmBoard()), dir, macs, "127.0.0.1:8443", "", true, nil, nil)
			if !errors.Is(err, ErrSocketPath) {
				t.Errorf("commandLine = %v", err)
			}
		})
		t.Run("the part is the firmware device", func(t *testing.T) {
			parts, err := newParts(pldmBoard(), nil, nil, nil, nil, nil)
			if err != nil || len(parts) != 1 {
				t.Fatalf("newParts = %v, %v", parts, err)
			}
			if _, ok := parts[0].Device.(*pldm.Device); !ok {
				t.Errorf("part 0 is %T", parts[0].Device)
			}
		})
	})
}
