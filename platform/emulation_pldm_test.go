// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sineferro/tyto/platform"
)

// emuPLDM is a full entry of the kind, after the rich file's parts.
const emuPLDM = `      - {bus: aspeed.i2c.bus.1, address: 0x1d, kind: pldm, controller: 0x10, of: psu1, firmware: fw, iana: 32473,
         uuid: 6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43, component: 1}
`

func emuWithPLDM(t testing.TB) string {
	t.Helper()
	return emuSub("    clock: {", emuPLDM+"    clock: {")(emuRich)
}

func TestEmulationPLDM(t *testing.T) {
	t.Run("T-EMUC-131", func(t *testing.T) {
		t.Run("a full entry is read into its fields", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuWithPLDM(t)}), b1)
			r, _ := p.Emulation["bmc"].For("STD-1.0.1")
			x := r.I2C[len(r.I2C)-1]
			if x.Kind != platform.PartPLDM || x.Controller != 0x10 || x.Of != "psu1" || x.Firmware != "fw" || x.IANA != 32473 ||
				x.UUID != "6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43" || x.Component != 1 {
				t.Errorf("the entry = %+v", x)
			}
		})
		at := "/recipes/0/i2c/3/"
		// behind has the device write to controller, with a sensor at 0x22 behind a multiplexer at mux.
		behind := func(controller, mux string) func(string) string {
			return func(s string) string {
				s = emuSub("controller: 0x10", "controller: "+controller)(s)
				return emuSub("component: 1}\n", "component: 1}\n      - {bus: aspeed.i2c.bus.1, mux: {address: "+mux+
					", channel: 0}, address: 0x22, kind: sensor, signal: gpu1.temp}\n")(s)
			}
		}
		for _, row := range []emuRow{
			{"no controller", emuSub("controller: 0x10, ", ""), platform.ErrMalformed, at + "controller", ""},
			{"no part", emuSub("of: psu1, ", ""), platform.ErrMalformed, at + "of", ""},
			{"no firmware", emuSub("firmware: fw, iana", "iana"), platform.ErrMalformed, at + "firmware", ""},
			{"no enterprise number", emuSub(" iana: 32473,\n", "\n"), platform.ErrMalformed, at + "iana", ""},
			{"no UUID", emuSub("uuid: 6f9c2b7e-1a4d-4c3b-9f2e-5d8a1b0c7e43, ", ""), platform.ErrMalformed, at + "uuid", ""},
			{"no component", emuSub(", component: 1}", "}"), platform.ErrMalformed, at + "component", ""},
			{"a key of another kind", emuSub("component: 1}", "component: 1, signal: gpu1.temp}"), platform.ErrMalformed,
				at + "signal", ""},
			{"its key on a sensor", emuSub("kind: sensor,", "kind: sensor, iana: 7,"), platform.ErrMalformed,
				"/recipes/0/i2c/0/iana", ""},
			{"a UUID of the wrong shape", emuSub("6f9c2b7e-1a4d", "6f9c2b7e1a4d"), platform.ErrMalformed, at + "uuid",
				"6f9c2b7e"},
			{"a UUID with a letter past f", emuSub("6f9c2b7e-", "6g9c2b7e-"), platform.ErrMalformed, at + "uuid", "6g9c"},
			{"a part the hardware does not have", emuSub("of: psu1", "of: psu9"), platform.ErrReference, at + "of", "psu9"},
			{"firmware the part does not have", emuSub("firmware: fw, iana", "firmware: zz, iana"), platform.ErrReference,
				at + "firmware", "zz"},
			{"a part the controller does not flash", emuSub("of: psu1", "of: gpu1"), platform.ErrReference, at + "of", ""},
			{"the address taken twice", emuSub("address: 0x1d", "address: 0x10"), platform.ErrMalformed, at + "controller", ""},
			{"an address of another part", emuSub("{bus: aspeed.i2c.bus.1, address: 0x1d",
				"{bus: aspeed.i2c.bus.4, address: 0x48"), platform.ErrMalformed, at + "address", ""},
			{"the controller at a part's address", emuSub("bus: aspeed.i2c.bus.1, address: 0x1d, kind: pldm, controller: 0x10",
				"bus: aspeed.i2c.bus.4, address: 0x1d, kind: pldm, controller: 0x48"), platform.ErrMalformed, at + "controller",
				""},
			{"a controller outside the addresses", emuSub("controller: 0x10", "controller: 0x78"), platform.ErrMalformed,
				at + "controller", ""},
			{"a part after at the controller's address", emuSub("component: 1}\n",
				"component: 1}\n      - {bus: aspeed.i2c.bus.1, address: 0x10, kind: sensor, signal: gpu1.temp}\n"),
				platform.ErrMalformed, "/recipes/0/i2c/4/address", ""},
			{"the controller at a multiplexer's address", behind("0x71", "0x71"), platform.ErrMalformed, at + "controller", ""},
			{"the controller at a part's address behind a multiplexer", behind("0x22", "0x70"), platform.ErrMalformed,
				at + "controller", ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				_, err := platform.Load(emuTree(map[string]string{emuBMC: row.mutate(emuWithPLDM(t))}), b1)
				if !errors.Is(err, row.is) || !strings.Contains(err.Error(), row.at) {
					t.Fatalf("Load = %v, want %v at %s", err, row.is, row.at)
				}
				if row.leak != "" && strings.Contains(err.Error(), row.leak) {
					t.Errorf("the refusal quotes the file: %v", err)
				}
			})
		}
	})
}

// The fixture's part is a GPU, which in this tree another controller flashes: the BMC is given it.
func TestEmulationGB200(t *testing.T) {
	fsys := emuTree(map[string]string{emuBMC: emuFile(t, "gb200nvl-pldm.yaml", "20250702", "STD-1.0.1")})
	hw := string(fsys["hardware.yaml"].Data)
	hw = emuSub(`flash: [bios, "psu*"]`, `flash: [bios, "psu*", "gpu*"]`)(hw)
	hw = emuSub(`flash: ["gpu*", "bridge*"]`, `flash: ["bridge*"]`)(hw)
	fsys["hardware.yaml"] = &fstest.MapFile{Data: []byte(hw), Mode: 0o644}
	p := load(t, fsys, b1)
	r, ok := p.Emulation["bmc"].For("STD-1.0.1")
	if !ok || r.Machine.Type != "gb200nvl-bmc" || r.Environment == nil || r.Environment.At != 0xe0000 ||
		r.Environment.Size != 128<<10 || r.Environment.Defaults == nil || r.Environment.Defaults.At != 0x4be24 ||
		r.Environment.Defaults.Size != 380 || len(r.I2C) != 1 || r.I2C[0].Kind != platform.PartPLDM || r.I2C[0].Address != 0x1d ||
		r.I2C[0].Controller != 0x10 || r.I2C[0].Bus != "aspeed.i2c.bus.1" {
		t.Fatalf("For = %+v, %v", r, ok)
	}
	var boot string
	for _, v := range r.Environment.Set {
		if v.Name == "bootcmd" {
			boot = v.Value.Text
		}
	}
	for _, w := range []string{"bootm fdt &&", "multi-master", "mctp-controller", "mknode", "mctp@10", "mctp-i2c-controller",
		`reg "<0x40000010>"`, "bootm prep && bootm go"} {
		if !strings.Contains(boot, w) {
			t.Errorf("bootcmd lacks %q", w)
		}
	}
}
