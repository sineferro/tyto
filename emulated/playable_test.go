// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/sineferro/roost/platform"
)

// playable is a recipe with one of each thing that Playable judges, all of which can be done.
func playable() *platform.Recipe {
	power := func(chip string, shunt int) platform.RecipeI2C {
		return platform.RecipeI2C{Kind: platform.PartPMBus, Chip: chip, Shunt: shunt,
			Signals: map[string]string{"vin": "a", "vout": "a", "iout": "a", "pin": "a", "temp": "a"}}
	}
	return &platform.Recipe{
		Console: "ttyS12",
		Storage: []platform.RecipeStorage{{As: platform.StorageFlash, Size: 1 << 20},
			{As: platform.StorageFlash, Size: 12 << 10, Holds: &platform.RecipeHolds{Format: "ffs"}}},
		ESPI: &platform.RecipeESPI{Flash: &platform.RecipeESPIFlash{Size: 12 << 10,
			Holds: platform.RecipeHolds{Format: "ffs"}}},
		Lines: map[string]platform.Line{"power-out": {Pin: "gpioAC7"}},
		I2C: []platform.RecipeI2C{power("mp5990", 0), power("xdp710", 0), power("ltc4287", 100),
			{Kind: platform.PartCPLDConfig, Chip: "lcmxo2-4000hc"}, {Kind: platform.PartCPLDConfig, Chip: "lcmxo3lf-4300c"},
			{Kind: platform.PartClock, Chip: "nct3018y"}, {Kind: platform.PartSensor}},
		Clock: &platform.RecipeClock{RTC: "two-counter", At: 0xffffffec},
	}
}

// Every reading that a roost names is one that a part shows, and no other is.
func TestReadings(t *testing.T) {
	want := slices.Sorted(maps.Keys(platform.ReadingKinds))
	if got := slices.Sorted(slices.Values(Readings[:])); !slices.Equal(got, want) {
		t.Errorf("the readings are %q, want %q", got, want)
	}
}

func TestPlayable(t *testing.T) {
	if err := Playable("/recipes/0", playable()); err != nil {
		t.Fatalf("Playable = %v, want the recipe taken", err)
	}
	if err := Playable("/recipes/0", &platform.Recipe{}); err != nil {
		t.Errorf("a recipe of nothing to judge: %v", err)
	}
	for _, c := range []struct {
		name string
		edit func(r *platform.Recipe)
		want string
	}{
		{"a power part", func(r *platform.Recipe) { r.I2C[1].Chip = "lm25066" },
			"/i2c/1/chip: a power part that tyto does not play"},
		{"a power part by the name of a CPLD", func(r *platform.Recipe) { r.I2C[1].Chip = "lcmxo2-4000hc" },
			"/i2c/1/chip: a power part that tyto does not play"},
		{"a shunt left out", func(r *platform.Recipe) { r.I2C[2].Shunt = 0 },
			"/i2c/2/shunt: a chip that takes the board's shunt, without it"},
		{"a shunt that the chip has its own of", func(r *platform.Recipe) { r.I2C[0].Shunt = 100 },
			"/i2c/0/shunt: a key that the chip does not take"},
		{"a reading left out", func(r *platform.Recipe) { delete(r.I2C[0].Signals, "temp") },
			"/i2c/0/signals/temp: a reading of the chip without its signal"},
		{"a further reading", func(r *platform.Recipe) { r.I2C[0].Signals["iin"] = "a" },
			"/i2c/0/signals: a reading that the chip does not have"},
		{"a CPLD", func(r *platform.Recipe) { r.I2C[3].Chip = "lcmxo9-1" }, "/i2c/3/chip: a CPLD that tyto does not play"},
		{"a clock chip", func(r *platform.Recipe) { r.I2C[5].Chip = "ds1338" },
			"/i2c/5/chip: a clock chip that tyto does not play"},
		{"a layout of a clock", func(r *platform.Recipe) { r.Clock.RTC = "ds1338" },
			"/clock/rtc: a layout of registers that tyto does not write"},
		{"a clock at the end of the addresses", func(r *platform.Recipe) { r.Clock.At += 4 },
			"/clock/at: an address without room for the layout's registers after it"},
		{"a format", func(r *platform.Recipe) { r.Storage[1].Holds.Format = "squash" },
			"/storage/1/holds/format: a format that tyto does not write"},
		{"a flash below the format's least", func(r *platform.Recipe) { r.Storage[1].Size = 8 << 10 },
			"/storage/1/size: a size that no image of the format fits"},
		{"a format of the chipset's flash", func(r *platform.Recipe) { r.ESPI.Flash.Holds.Format = "squash" },
			"/espi/flash/holds/format: a format that tyto does not write"},
		{"a chipset's flash below the format's least", func(r *platform.Recipe) { r.ESPI.Flash.Size = 8 << 10 },
			"/espi/flash/size: a size that no image of the format fits"},
		{"a pin of a bank past the last", func(r *platform.Recipe) { r.Lines["power-out"] = platform.Line{Pin: "gpioAD0"} },
			"/lines/power-out/pin: a pin that tyto does not drive"},
		{"a pin past the eight of its bank", func(r *platform.Recipe) { r.Lines["power-out"] = platform.Line{Pin: "gpioG8"} },
			"/lines/power-out/pin: a pin that tyto does not drive"},
		{"a console past the last port", func(r *platform.Recipe) { r.Console = "ttyS13" },
			"/console: a port that tyto does not join, or that of the firmware's own console"},
		{"the port of the firmware's own console", func(r *platform.Recipe) { r.Console = "ttyS4" },
			"/console: a port that tyto does not join, or that of the firmware's own console"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := playable()
			c.edit(r)
			want := "/recipes/0" + c.want
			if err := Playable("/recipes/0", r); err == nil || err.Error() != want || !errors.Is(err, ErrSettings) {
				t.Errorf("Playable = %v, want %q", err, want)
			}
		})
	}
}
