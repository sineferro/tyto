// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
)

const emuHMC = "emulation/hmc.yaml"

// emuSideless is the rich file with everything that only the BMC has toward the host taken out.
func emuSideless(t *testing.T) string {
	t.Helper()
	head, _, found := strings.Cut(emuRich, "    lines:\n")
	if !found {
		t.Fatal("the rich file has no lines")
	}
	return strings.Replace(head, "- levels: [\"STD-1.0.1\"]\n    images:", "- images:", 1) +
		"    clock: {rtc: two-counter, at: 0x1e781000}\n    ready: {within: 3m}\n"
}

func TestEmulationLinkPort(t *testing.T) {
	load := func(t *testing.T, file string) (*platform.Platform, error) {
		t.Helper()
		return platform.Load(emuTree(map[string]string{emuBMC: file}), b1)
	}
	const link = "peer: 172.31.13.251}"
	t.Run("a link's port", func(t *testing.T) {
		for name, tc := range map[string]struct {
			file string
			want int
		}{
			"left out is 80": {emuRich, 80},
			"stated":         {emuSub(link, "peer: 172.31.13.251, port: 8000}")(emuRich), 8000},
		} {
			pl, err := load(t, tc.file)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := pl.Emulation["bmc"].Recipes[0].Links[0].Port; got != tc.want {
				t.Errorf("%s: the port = %d, want %d", name, got, tc.want)
			}
		}
		for _, port := range []string{"0", "-1", "65536"} {
			_, err := load(t, emuSub(link, "peer: 172.31.13.251, port: "+port+"}")(emuRich))
			if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), "/recipes/0/links/0/port") {
				t.Errorf("port %s: %v, want a refusal at the port", port, err)
			}
		}
	})
}

func TestEmulationHMCFile(t *testing.T) {
	t.Run("an HMC's file names no wires", func(t *testing.T) {
		if _, err := platform.Load(emuTree(map[string]string{emuHMC: emuSideless(t)}), b1); err != nil {
			t.Fatalf("an HMC file with no host side: %v", err)
		}
		for at, add := range map[string]string{
			"/recipes/0/lines":   "    lines: {power-out: {pin: gpioG0, active: low}}\n",
			"/recipes/0/kcs":     "    kcs: 3\n",
			"/recipes/0/console": "    console: ttyS2\n",
			"/recipes/0/i2c":     "    i2c: [{bus: aspeed.i2c.bus.4, address: 0x48, kind: sensor, signal: gpu1.temp}]\n",
			"/recipes/0/ssif":    "    ssif: {bus: aspeed.i2c.bus.11, address: 0x10}\n",
			"/recipes/0/usb":     "    usb: {hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 1}\n",
		} {
			_, err := platform.Load(emuTree(map[string]string{emuHMC: emuSideless(t) + add}), b1)
			if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), at+":") {
				t.Errorf("an HMC file with %s: %v, want a refusal there", at, err)
			}
		}
	})
}

// TestEmulationStandIn loads the public stand-in recipe as the HMC's file.
func TestEmulationStandIn(t *testing.T) {
	t.Run("the stand-in loads as the HMC's file", func(t *testing.T) {
		data, err := os.ReadFile("testdata/emulation/gb200nvl.yaml")
		if err != nil {
			t.Fatal(err)
		}
		pl, err := platform.Load(emuTree(map[string]string{emuHMC: string(data)}), b1)
		if err != nil {
			t.Fatal(err)
		}
		r := pl.Emulation["hmc"].Recipes[0]
		if r.Machine.Type != "gb200nvl-bmc" || len(r.Storage) != 1 || r.Storage[0].Size != 64<<20 {
			t.Errorf("the stand-in: machine %q, storage %+v", r.Machine.Type, r.Storage)
		}
	})
}
