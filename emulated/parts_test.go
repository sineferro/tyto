// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/roost/platform"
)

func fru(id uint8) *uint8 { return &id }

// fitted is a recipe with one part of each kind.
func fitted() *platform.Recipe {
	r := board()
	r.I2C = []platform.RecipeI2C{
		{Bus: "aspeed.i2c.bus.4", Address: 0x4a, Kind: platform.PartSensor, Signal: "inlet"},
		{Bus: "aspeed.i2c.bus.4", Address: 0x50, Kind: platform.PartEEPROM, Size: 256, FRU: fru(0)},
		{Bus: "aspeed.i2c.bus.5", Address: 0x20, Kind: platform.PartCPLD, Registers: []platform.RecipeRegister{
			{At: 0, Reads: platform.ReadsPresence, Of: "gpu1"}}},
		{Bus: "aspeed.i2c.bus.6", Address: 0x6f, Kind: platform.PartClock, Chip: "nct3018y"},
		{Bus: "aspeed.i2c.bus.1", Address: 0x42, Kind: platform.PartPMBus, Chip: "ltc4287", Shunt: 100,
			Mux: &platform.RecipeMux{Address: 0x70, Channel: new(4)}},
	}
	return r
}

// played are the parts of r.
func played(t *testing.T, r *platform.Recipe) []Part {
	t.Helper()
	parts, err := newParts(r, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return parts
}

func TestPartArguments(t *testing.T) {
	const dir = "/run/node/bmc"
	args, err := commandLine(fitted(), played(t, fitted()), dir, macs, "127.0.0.1:8443", "", true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("each part is a device on its bus and a socket of the emulator's in the directory", func(t *testing.T) {
		pair(t, args, "-chardev", "socket,id=i2c0,path=/run/node/bmc/i2c0.sock,server=on,wait=off")
		pair(t, args, "-device", "i2c-extern,chardev=i2c0,bus=aspeed.i2c.bus.4,address=0x4a")
		pair(t, args, "-chardev", "socket,id=i2c1,path=/run/node/bmc/i2c1.sock,server=on,wait=off")
		pair(t, args, "-device", "i2c-extern,chardev=i2c1,bus=aspeed.i2c.bus.4,address=0x50")
		pair(t, args, "-chardev", "socket,id=i2c2,path=/run/node/bmc/i2c2.sock,server=on,wait=off")
		pair(t, args, "-device", "i2c-extern,chardev=i2c2,bus=aspeed.i2c.bus.5,address=0x20")
	})
	t.Run("a part behind a multiplexer is on the bus the emulator names by the multiplexer and channel", func(t *testing.T) {
		pair(t, args, "-device", "i2c-extern,chardev=i2c4,bus=aspeed.i2c.bus.1/pca954x[70]/i2c.4,address=0x42")
	})
	t.Run("a comma of the directory is doubled", func(t *testing.T) {
		args, err := commandLine(fitted(), played(t, fitted()), "/run/a,b/bmc", macs, "127.0.0.1:8443", "", true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, args, "-chardev", "socket,id=i2c0,path=/run/a,,b/bmc/i2c0.sock,server=on,wait=off")
	})
	t.Run("a directory whose socket would not fit its address is refused", func(t *testing.T) {
		r := fitted()
		_, err := commandLine(r, played(t, r), "/"+strings.Repeat("d", 100), macs, "127.0.0.1:8443", "", true, nil, nil)
		if !errors.Is(err, ErrSocketPath) {
			t.Errorf("commandLine = %v, want ErrSocketPath", err)
		}
		_, err = commandLine(board(), nil, "/"+strings.Repeat("d", 100), macs, "127.0.0.1:8443", "", true, nil, nil)
		if err != nil {
			t.Errorf("a board with no part was refused for its directory: %v", err)
		}
	})
}

func TestNewParts(t *testing.T) {
	t.Run("each kind is its type, in the order of the recipe", func(t *testing.T) {
		parts, err := newParts(fitted(), nil, nil, nil, nil, nil)
		if err != nil || len(parts) != 5 {
			t.Fatalf("newParts = %v, %v", parts, err)
		}
		for i, answers := range []bool{false, false, true, true, false} {
			if parts[i].Device.Start(false) != answers {
				t.Errorf("part %d answers before the board has said what it holds: %t, want %t", i, !answers, answers)
			}
		}
		if _, ok := parts[0].Device.(*i2c.Sensor); !ok {
			t.Errorf("part 0 is %T", parts[0].Device)
		}
		if _, ok := parts[1].Device.(*i2c.EEPROM); !ok {
			t.Errorf("part 1 is %T", parts[1].Device)
		}
		if _, ok := parts[2].Device.(*i2c.Registers); !ok {
			t.Errorf("part 2 is %T", parts[2].Device)
		}
		if _, ok := parts[3].Device.(*i2c.RTC); !ok {
			t.Errorf("part 3 is %T", parts[3].Device)
		}
		p, ok := parts[4].Device.(*i2c.PMBus)
		if !ok {
			t.Fatalf("part 4 is %T", parts[4].Device)
		}
		// The packet error code of a read covers the address, so it tells which the part was made with.
		p.SetSilent(false)
		if !p.Start(false) || !p.Write(0x19) || !p.Start(true) {
			t.Fatal("CAPABILITY was refused")
		}
		if got, code := p.Read(), p.Read(); got != 0xd0 || code != 0x38 {
			t.Errorf("CAPABILITY of the part at 0x42 reads %#02x, %#02x", got, code)
		}
	})
	t.Run("every size the file takes is a part", func(t *testing.T) {
		for _, size := range []platform.Size{128, 256, 4 << 10, 8 << 10, 16 << 10, 32 << 10, 64 << 10} {
			r := fitted()
			r.I2C[1].Size = size
			if _, err := newParts(r, nil, nil, nil, nil, nil); err != nil {
				t.Errorf("a size of %d: %v", size, err)
			}
		}
	})
	t.Run("a kind or a size it has no part for is refused", func(t *testing.T) {
		for name, edit := range map[string]func(*platform.RecipeI2C){
			"no kind":                  func(x *platform.RecipeI2C) { x.Kind = "" },
			"a chip it has no map for": func(x *platform.RecipeI2C) { x.Kind, x.Chip = platform.PartPMBus, "lm25066" },
			"a size of 64":             func(x *platform.RecipeI2C) { x.Kind, x.Size = platform.PartEEPROM, 64 },
		} {
			r := fitted()
			edit(&r.I2C[1])
			if _, err := newParts(r, nil, nil, nil, nil, nil); !errors.Is(err, ErrSettings) {
				t.Errorf("%s: newParts = %v, want ErrSettings", name, err)
			}
		}
	})
}
