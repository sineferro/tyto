// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/i2c"
)

func TestCPLDConfigPart(t *testing.T) {
	t.Run("T-EMUC-163", func(t *testing.T) {
		r := fitted()
		config := platform.RecipeI2C{Bus: "aspeed.i2c.bus.14", Address: 0x40, Kind: platform.PartCPLDConfig,
			Chip: "lcmxo3lf-4300c", Of: "gpu1", Firmware: "fw"}
		// A second port, behind a multiplexer: its reset address is on the same channel, and the resets follow their ports.
		channel := 2
		muxed := config
		muxed.Address, muxed.Mux = 0x48, &platform.RecipeMux{Address: 0x70, Channel: &channel}
		r.I2C = append([]platform.RecipeI2C{config, muxed}, r.I2C...)
		args, err := commandLine(r, played(t, r), "/run/node/bmc", macs, "127.0.0.1:8443", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, args, "-device", "i2c-extern,chardev=i2c0,bus=aspeed.i2c.bus.14,address=0x40")
		pair(t, args, "-chardev", "socket,id=i2c7,path=/run/node/bmc/i2c7.sock,server=on,wait=off")
		pair(t, args, "-device", "i2c-extern,chardev=i2c7,bus=aspeed.i2c.bus.14,address=0x43")
		pair(t, args, "-device", "i2c-extern,chardev=i2c8,bus=aspeed.i2c.bus.14/pca954x[70]/i2c.2,address=0x4b")
		parts, err := newParts(r, time.Now, func(time.Time) {}, func(string) {}, func() {})
		if err != nil || len(parts) != 9 {
			t.Fatalf("newParts = %d parts, %v", len(parts), err)
		}
		c, ok := parts[0].Device.(*i2c.CPLDConfig)
		if !ok {
			t.Fatalf("part 0 is %T", parts[0].Device)
		}
		// The eighth is the reset of the first: a write to it ends the mode the first was left in.
		enabled := func() byte {
			c.Start(false)
			for _, b := range []byte{0x3c, 0, 0, 0} {
				c.Write(b)
			}
			c.Start(true)
			defer c.Stop()
			c.Read()
			c.Read()
			return c.Read()
		}
		c.Start(false)
		for _, b := range []byte{0x74, 8, 0, 0} {
			c.Write(b)
		}
		c.Stop()
		if got := enabled(); got != 2 {
			t.Fatalf("status byte 2 = %#x, want enabled", got)
		}
		parts[7].Device.Start(false)
		parts[7].Device.Write(0)
		if got := enabled(); got != 0 {
			t.Errorf("status byte 2 = %#x after the reset address was written", got)
		}
		r.I2C[0].Chip = "none"
		if _, err := newParts(r, time.Now, func(time.Time) {}, func(string) {}, func() {}); err == nil {
			t.Error("a chip that is not played was accepted")
		}
	})
}
