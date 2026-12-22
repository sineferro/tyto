// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"testing"

	"github.com/sineferro/tyto/platform"
)

// emuConfigured is the rich file with the configuration port of the register file's CPLD.
func emuConfigured(s string) string {
	s = emuSub("    clock: ", "      - {bus: aspeed.i2c.bus.6, address: 0x40, kind: cpld-config, chip: lcmxo3lf-4300c,"+
		" of: gpu1, firmware: fw}\n    clock: ")(s)
	return emuSub("kind: cpld\n", "kind: cpld\n        of: gpu1\n")(s)
}

func TestEmulationCPLDConfig(t *testing.T) {
	t.Run("T-EMUC-162", func(t *testing.T) {
		p := load(t, emuTree(map[string]string{emuBMC: emuConfigured(emuRich)}), b1)
		r, ok := p.Emulation["bmc"].For("STD-1.0.1")
		if !ok || len(r.I2C) != 4 {
			t.Fatalf("For = %+v, %v", r, ok)
		}
		if x := r.I2C[3]; x.Kind != platform.PartCPLDConfig || x.Chip != "lcmxo3lf-4300c" || x.Of != "gpu1" ||
			x.Firmware != "fw" || r.I2C[2].Of != "gpu1" {
			t.Errorf("parts = %+v", r.I2C)
		}
		load(t, emuTree(map[string]string{emuBMC: emuSub("address: 0x40,", "address: 0x74,")(emuConfigured(emuRich))}), b1)
		// Behind a multiplexer the reset shares its address with the parts of other channels only.
		const config = "      - {bus: aspeed.i2c.bus.6, address: 0x40, kind: cpld-config,"
		behind := emuSub(config, config+" mux: {address: 0x70, channel: 1},")
		load(t, emuTree(map[string]string{emuBMC: chain(behind, emuSub(config, "      - {bus: aspeed.i2c.bus.6, address: 0x43,"+
			" kind: sensor, signal: gpu1.temp, mux: {address: 0x70, channel: 2}}\n"+config))(emuConfigured(emuRich))}), b1)
		const at = "/recipes/0/i2c/3"
		for _, c := range []emuRow{
			{"a chip off the list", emuSub("lcmxo3lf-4300c", "lcmxo9-1"), platform.ErrMalformed, at + "/chip", "lcmxo9"},
			{"no chip", emuSub(" chip: lcmxo3lf-4300c,", ""), platform.ErrMalformed, at + "/chip", ""},
			{"no part it is of", emuSub(" of: gpu1, firmware: fw}", " firmware: fw}"), platform.ErrMalformed, at + "/of", ""},
			{"a part the hardware has not", emuSub("of: gpu1, firmware: fw}", "of: gpu9, firmware: fw}"), platform.ErrReference,
				at + "/of", "gpu9"},
			{"no firmware", emuSub(", firmware: fw}", "}"), platform.ErrMalformed, at + "/firmware", ""},
			{"firmware the part has not", emuSub("firmware: fw}", "firmware: zz}"), platform.ErrReference,
				at + "/firmware", "zz"},
			{"a key it has not", emuSub("kind: cpld-config,", "kind: cpld-config, signal: gpu1.temp,"), platform.ErrMalformed,
				at + "/signal", ""},
			{"an address whose reset is past the addresses", emuSub("address: 0x40,", "address: 0x75,"), platform.ErrMalformed,
				at + "/address", ""},
			{"a part where its reset is", emuSub("    clock: ",
				"      - {bus: aspeed.i2c.bus.6, address: 0x43, kind: sensor, signal: gpu1.temp}\n    clock: "),
				platform.ErrMalformed, "/recipes/0/i2c/4/address", ""},
			{"a part on the bus where the reset of one behind a multiplexer is", chain(behind, emuSub("    clock: ",
				"      - {bus: aspeed.i2c.bus.6, address: 0x43, kind: sensor, signal: gpu1.temp}\n    clock: ")),
				platform.ErrMalformed, "/recipes/0/i2c/4/address", ""},
			{"two of one part", emuSub("    clock: ", "      - {bus: aspeed.i2c.bus.7, address: 0x40, kind: cpld-config,"+
				" chip: lcmxo3lf-4300c, of: gpu1, firmware: fw}\n    clock: "), platform.ErrMalformed, "/recipes/0/i2c/4/of", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				c.mutate = chain(emuConfigured, c.mutate)
				emuRefused(t, c, "")
			})
		}
		for _, c := range []emuRow{
			{"a register file of a part with no configuration port", emuSub("kind: cpld\n", "kind: cpld\n        of: gpu1\n"),
				platform.ErrReference, "/recipes/0/i2c/2/of", ""},
			{"a part a sensor is of", emuSub("kind: sensor,", "kind: sensor, of: gpu1,"), platform.ErrMalformed,
				"/recipes/0/i2c/0/of", ""},
			{"a firmware a register file names", emuSub("kind: cpld\n", "kind: cpld\n        firmware: fw\n"),
				platform.ErrMalformed, "/recipes/0/i2c/2/firmware", ""},
		} {
			t.Run(c.name, func(t *testing.T) { emuRefused(t, c, "") })
		}
	})
}

func chain(a, b func(string) string) func(string) string {
	return func(s string) string { return b(a(s)) }
}

func TestEmulationCatalinaCPLD(t *testing.T) {
	t.Run("T-EMUC-167", func(t *testing.T) {
		p := load(t, emuTree(map[string]string{emuBMC: emuFile(t, "catalina-cpld.yaml", "20251217025154", "STD-1.0.2")}), b1)
		r, ok := p.Emulation["bmc"].For("STD-1.0.2")
		if !ok || len(r.I2C) != 1 || r.I2C[0].Kind != platform.PartCPLDConfig || r.I2C[0].Bus != "aspeed.i2c.bus.14" ||
			r.I2C[0].Address != 0x40 {
			t.Errorf("For = %+v, %v, want the recipe with the configuration port alone", r, ok)
		}
	})
}
