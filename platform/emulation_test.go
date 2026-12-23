// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sineferro/tyto/platform"
)

const (
	emuBMC    = "emulation/bmc.yaml"
	opensHost = "opens a file, socket or program of the host"
	emuStray  = "a controller the topology does not list"
)

// emuRich is a file that states every field once, and is valid for the fixture tree; the tables below break one field of it.
const emuRich = `apiVersion: tyto/v1
kind: Emulation
recipes:
  - levels: ["STD-1.0.1"]
    images:
      - sha256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    machine:
      type: ast2600-evb
      options: {fmc-model: mx66l51235f}
      memory: 512MiB
    globals: {"some-device.some-property": true}
    devices:
      - {driver: tmp105, bus: aspeed.i2c.bus.3, address: 0x4c, options: {}}
    storage:
      - {as: flash, size: 64MiB, pieces: [{at: 1MiB, length: 1MiB}, {at: 0, length: 64KiB}]}
      - {as: flash, index: 2, size: 1MiB}
      - {as: emmc, size: 16MiB, pieces: [{at: 0, from: 64KiB}]}
    environment:
      at: 0x140000
      size: 128KiB
      replace: true
      defaults: {at: 0x100000, size: 8KiB}
      set:
        bootcmd: run boot
        ethaddr: {mac: eth0}
    network:
      - {port: eth0, serves: true}
      - {port: eth1}
    links:
      - {to: hmc, as: usb-net, bus: usb-bus.0, options: {usb_version: 2}, net: 172.31.13.0/24, peer: 172.31.13.251}
    lines:
      power-out: {pin: gpioG0, active: low, name: SOME_NOTE}
      reset-out: {pin: gpioG1, active: high}
      power-good: {pin: gpioG4, active: high, delay: {assert: 20ms, deassert: 1s}}
    kcs: 3
    console: ttyS2
    i2c:
      - {bus: aspeed.i2c.bus.4, address: 0x48, kind: sensor, signal: gpu1.temp}
      - {bus: aspeed.i2c.bus.4, address: 0x50, kind: eeprom, size: 256, fru: 0}
      - bus: aspeed.i2c.bus.5
        address: 0x20
        kind: cpld
        registers:
          - {at: 0, reads: presence, of: gpu1}
          - {at: 1, reads: power, of: host}
          - {at: 2, reads: version, of: gpu1, firmware: fw, field: 1}
    clock: {rtc: two-counter, at: 0x1e781000}
    ready: {within: 3m}
`

// emuRegisters is the registers of the rich file's register file.
const emuRegisters = `        registers:
          - {at: 0, reads: presence, of: gpu1}
          - {at: 1, reads: power, of: host}
          - {at: 2, reads: version, of: gpu1, firmware: fw, field: 1}
`

// emuSecond is a recipe that the rich file's can be followed by.
const emuSecond = `  - levels: ["STD-1.0.1"]
    machine: {type: ast2600-evb}
    storage: [{as: flash, size: 1MiB}]
    network: [{port: eth0, serves: true}]
`

// emuTree is the base tree with its relayed controller renamed hmc, so that it holds the controllers bmc and hmc of the
// files under test, and the given emulation files.
func emuTree(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range base {
		name = strings.ReplaceAll(name, "rly", "hmc")
		fsys[name] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(body, "rly", "hmc")), Mode: 0o644}
	}
	fsys[bmcSet] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(base[bmcSet]+emuIPMI, "rly", "hmc")), Mode: 0o644}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	return fsys
}

// emuIPMI is what the BMC's set serves of IPMI: one FRU device, which an EEPROM of the file may hold.
const emuIPMI = "ipmi:\n  fru: [{id: 0, board: {}}]\n"

// emuFile reads a public recipe from testdata, its firmware level replaced by one the fixture topology lists.
func emuFile(t testing.TB, name, level, as string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/emulation/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), level) {
		t.Fatalf("%s holds no level %s", name, level)
	}
	return strings.Replace(string(data), level, as, 1)
}

// emuSub is a mutation of a file that replaces old with new, which must change it.
func emuSub(old, new string) func(string) string {
	return func(s string) string {
		if !strings.Contains(s, old) {
			panic("emuSub: no " + old)
		}
		return strings.Replace(s, old, new, 1)
	}
}

type emuRow struct {
	name   string
	mutate func(string) string
	is     error
	at     string // the pointer the refusal names
	leak   string // what of the file must not come back in the error
}

// delayedButton is the rich file with the button key on a free pin, stating a delay.
func delayedButton(key string) emuRow {
	line := "      " + key + ": {pin: gpioH1, active: low, delay: {deassert: 1ms}}\n"
	return emuRow{"a delay on the " + key, emuSub("    kcs: 3\n", line+"    kcs: 3\n"), platform.ErrMalformed,
		"/recipes/0/lines/" + key + "/delay", ""}
}

// emuBroken is the rich file broken in one field each.
var emuBroken = []emuRow{
	{"a clock of a layout outside the list", emuSub("rtc: two-counter", "rtc: ds1338"), platform.ErrMalformed,
		"/recipes/0/clock/rtc", "ds1338"},
	{"a clock of no layout", emuSub("rtc: two-counter, ", ""), platform.ErrMalformed, "/recipes/0/clock/rtc", ""},
	{"a clock of no address", emuSub(", at: 0x1e781000}", "}"), platform.ErrMalformed, "/recipes/0/clock/at", ""},
	{"a clock at an address of no whole word", emuSub("at: 0x1e781000", "at: 0x1e781002"), platform.ErrMalformed,
		"/recipes/0/clock/at", ""},
	{"a clock whose registers pass the address space", emuSub("at: 0x1e781000", "at: 0xfffffff0"), platform.ErrMalformed,
		"/recipes/0/clock/at", ""},
	{"a clock past 32 bits", emuSub("at: 0x1e781000", "at: 0x100000000"), platform.ErrMalformed, "/recipes/0/clock/at", ""},
	{"a piece from below nothing", emuSub("from: 64KiB", "from: -1"), platform.ErrMalformed,
		"/recipes/0/storage/2/pieces/0/from", ""},
	{"a piece from past any image", emuSub("from: 64KiB", "from: 65GiB"), platform.ErrMalformed,
		"/recipes/0/storage/2/pieces/0/from", ""},
	{"a piece whose offset and length pass any image", emuSub("{at: 1MiB, length: 1MiB}",
		"{at: 1MiB, from: 64GiB, length: 1MiB}"), platform.ErrMalformed, "/recipes/0/storage/0/pieces/0/from", ""},
	{"a piece of no length from where the largest image ends", emuSub("from: 64KiB", "from: 64GiB"), platform.ErrMalformed,
		"/recipes/0/storage/2/pieces/0/from", ""},
	{"a piece that ends a KiB past the largest image", emuSub("{at: 1MiB, length: 1MiB}",
		"{at: 1MiB, from: 67107841KiB, length: 1MiB}"), platform.ErrMalformed, "/recipes/0/storage/0/pieces/0/from", ""},
	{"a replace that is no bool", emuSub("replace: true", "replace: 7"), platform.ErrMalformed,
		"/recipes/0/environment/replace", ""},
	{"defaults of no size", emuSub(", size: 8KiB}", "}"), platform.ErrMalformed, "/recipes/0/environment/defaults/size", ""},
	{"defaults over the bound", emuSub("size: 8KiB}", "size: 1025KiB}"), platform.ErrMalformed,
		"/recipes/0/environment/defaults/size", ""},
	{"defaults below nothing", emuSub("{at: 0x100000,", "{at: -1,"), platform.ErrMalformed,
		"/recipes/0/environment/defaults/at", ""},
	{"defaults past any image", emuSub("{at: 0x100000,", "{at: 64GiB,"), platform.ErrMalformed,
		"/recipes/0/environment/defaults/at", ""},
	{"an unknown key", emuSub("    kcs: 3\n", "    kcs: 3\n    colour: red\n"), platform.ErrMalformed, "/recipes/0", "colour"},
	{"a piece that starts past the end", emuSub("{at: 1MiB, length: 1MiB}", "{at: 64MiB, length: 1MiB}"),
		platform.ErrMalformed, "/recipes/0/storage/0/pieces/0", ""},
	{"a piece that ends past the end", emuSub("{at: 0, length: 64KiB}", "{at: 63MiB, length: 2MiB}"),
		platform.ErrMalformed, "/recipes/0/storage/0/pieces/1", ""},
	{"pieces that overlap", emuSub("{at: 0, length: 64KiB}", "{at: 0, length: 2MiB}"),
		platform.ErrMalformed, "/recipes/0/storage/0/pieces/1", ""},
	{"an eMMC one byte over 64 GiB", emuSub("{as: emmc, size: 16MiB", "{as: emmc, size: 68719476737"),
		platform.ErrMalformed, "/recipes/0/storage/2/size", ""},
	{"an environment past the boot flash", emuSub("at: 0x140000", "at: 0x3FFFF00"), platform.ErrMalformed,
		"/recipes/0/environment", ""},
	{"variables that overflow the environment", emuSub("size: 128KiB", "size: 16"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
	{"a bank the machine has not", emuSub("pin: gpioG0", "pin: gpioAD0"), platform.ErrMalformed,
		"/recipes/0/lines/power-out/pin", "gpioAD0"},
	{"a pin past the bank's eight", emuSub("pin: gpioG0", "pin: gpioG8"), platform.ErrMalformed,
		"/recipes/0/lines/power-out/pin", "gpioG8"},
	{"a pin with no bank", emuSub("pin: gpioG0", "pin: gpio7"), platform.ErrMalformed,
		"/recipes/0/lines/power-out/pin", "gpio7"},
	{"two lines on one pin", emuSub("pin: gpioG1", "pin: gpioG0"), platform.ErrMalformed,
		"/recipes/0/lines/reset-out/pin", ""},
	{"a line with no active level", emuSub("{pin: gpioG1, active: high}", "{pin: gpioG1}"), platform.ErrMalformed,
		"/recipes/0/lines/reset-out/active", ""},
	{"a line that is none of the closed list", emuSub("reset-out:", "reset-oot:"), platform.ErrMalformed,
		"/recipes/0/lines", "reset-oot"},
	{"a delay over a second", emuSub("deassert: 1s", "deassert: 1001ms"), platform.ErrMalformed,
		"/recipes/0/lines/power-good/delay", ""},
	{"a delay below nothing", emuSub("assert: 20ms", "assert: -1ms"), platform.ErrMalformed,
		"/recipes/0/lines/power-good/delay", ""},
	{"a mode that is none", emuSub("name: SOME_NOTE}", "name: SOME_NOTE, mode: pulse}"),
		platform.ErrMalformed, "/recipes/0/lines/power-out/mode", "pulse"},
	{"a mode on a line that is not the power line", emuSub("{pin: gpioG1, active: high}",
		"{pin: gpioG1, active: high, mode: level}"), platform.ErrMalformed, "/recipes/0/lines/reset-out/mode", ""},
	{"a delay on an output", emuSub("{pin: gpioG1, active: high}", "{pin: gpioG1, active: high, delay: {assert: 1ms}}"),
		platform.ErrMalformed, "/recipes/0/lines/reset-out/delay", ""},
	delayedButton("power-button"), delayedButton("reset-button"), delayedButton("nmi-button"), delayedButton("id-button"),
	{"a delay that is a bare number", emuSub("assert: 20ms", "assert: 20"), platform.ErrMalformed,
		"/recipes/0/lines/delay/assert", ""},
	{"an address of a port network does not list", emuSub("{mac: eth0}", "{mac: eth9}"), platform.ErrReference,
		"/recipes/0/environment/set/ethaddr", "eth9"},
	{"a signal the hardware does not have", emuSub("signal: gpu1.temp", "signal: gpu1.nope"), platform.ErrReference,
		"/recipes/0/i2c/0/signal", "gpu1.nope"},

	{"a part of a kind outside the list", emuSub("kind: sensor", "kind: lm75"), platform.ErrMalformed, "/recipes/0/i2c/0/kind",
		"lm75"},
	{"a clock chip outside the list", emuChip(emuSub("chip: nct3018y", "chip: ds1338")), platform.ErrMalformed,
		"/recipes/0/i2c/0/chip", "ds1338"},
	{"a clock chip of no chip", emuChip(emuSub(", chip: nct3018y", "")), platform.ErrMalformed, "/recipes/0/i2c/0/chip", ""},
	{"a clock chip with a signal", emuChip(emuSub("kind: clock,", "kind: clock, signal: gpu1.temp,")), platform.ErrMalformed,
		"/recipes/0/i2c/0/signal", ""},
	{"a sensor with a chip", emuSub("kind: sensor,", "kind: sensor, chip: nct3018y,"), platform.ErrMalformed,
		"/recipes/0/i2c/0/chip", ""},
	{"a clock chip beside the clock of the registers", emuSub("kind: sensor, signal: gpu1.temp}",
		"kind: clock, chip: nct3018y}"), platform.ErrMalformed, "/recipes/0/clock", ""},
	{"a sensor of no signal", emuSub(", signal: gpu1.temp}", "}"), platform.ErrMalformed, "/recipes/0/i2c/0/signal", ""},
	{"a sensor with a size", emuSub("kind: sensor,", "kind: sensor, size: 256,"), platform.ErrMalformed,
		"/recipes/0/i2c/0/size", ""},
	{"a sensor with a FRU", emuSub("kind: sensor,", "kind: sensor, fru: 0,"), platform.ErrMalformed, "/recipes/0/i2c/0/fru", ""},
	{"an EEPROM of a size that no 24C part has", emuSub("size: 256, fru", "size: 300, fru"), platform.ErrMalformed,
		"/recipes/0/i2c/1/size", ""},
	{"an EEPROM of a size that takes several addresses", emuSub("size: 256, fru", "size: 2048, fru"), platform.ErrMalformed,
		"/recipes/0/i2c/1/size", ""},
	{"an EEPROM of no FRU", emuSub(", fru: 0}", "}"), platform.ErrMalformed, "/recipes/0/i2c/1/fru", ""},
	{"an EEPROM with a signal", emuSub("kind: eeprom,", "kind: eeprom, signal: gpu1.temp,"), platform.ErrMalformed,
		"/recipes/0/i2c/1/signal", ""},
	{"an EEPROM of a FRU device the set does not hold", emuSub("fru: 0", "fru: 7"), platform.ErrReference,
		"/recipes/0/i2c/1/fru", ""},
	{"a register file of no register", emuSub(emuRegisters, "        registers: []\n"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers", ""},
	{"a register file with a signal", emuSub("kind: cpld\n", "kind: cpld\n        signal: gpu1.temp\n"), platform.ErrMalformed,
		"/recipes/0/i2c/2/signal", ""},
	{"two registers at one place", emuSub("{at: 1, reads: power", "{at: 0, reads: power"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/1/at", ""},
	{"a register below the first", emuSub("{at: 1, reads: power", "{at: -1, reads: power"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/1/at", ""},
	{"a register past the last", emuSub("{at: 1, reads: power", "{at: 256, reads: power"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/1/at", ""},
	{"a register that reads nothing of the list", emuSub("reads: presence", "reads: colour"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/0/reads", "colour"},
	{"a presence of a part the hardware has not", emuSub("reads: presence, of: gpu1", "reads: presence, of: gpu9"),
		platform.ErrReference, "/recipes/0/i2c/2/registers/0/of", "gpu9"},
	{"a power of a part with no power region", emuSub("reads: power, of: host", "reads: power, of: baseboard"),
		platform.ErrReference, "/recipes/0/i2c/2/registers/1/of", ""},
	{"a version of a part the hardware has not", emuSub("reads: version, of: gpu1", "reads: version, of: gpu9"),
		platform.ErrReference, "/recipes/0/i2c/2/registers/2/of", "gpu9"},
	{"a version of firmware the part has not", emuSub("firmware: fw", "firmware: zz"), platform.ErrReference,
		"/recipes/0/i2c/2/registers/2/firmware", "zz"},
	{"a version of no firmware", emuSub(", firmware: fw", ""), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/2/firmware", ""},
	{"a presence of firmware", emuSub("reads: presence, of: gpu1", "reads: presence, of: gpu1, firmware: fw"),
		platform.ErrMalformed, "/recipes/0/i2c/2/registers/0/firmware", ""},
	{"a power of a field", emuSub("reads: power, of: host", "reads: power, of: host, field: 1"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/1/field", ""},
	{"a version field below the first", emuSub("field: 1", "field: -1"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/2/field", ""},
	{"a version field past the third", emuSub("field: 1", "field: 4"), platform.ErrMalformed,
		"/recipes/0/i2c/2/registers/2/field", ""},
	{"an EEPROM at the address of a sensor", emuSub("address: 0x50, kind: eeprom", "address: 0x48, kind: eeprom"),
		platform.ErrMalformed, "/recipes/0/i2c/1/address", ""},
	{"a level the topology does not list", emuSub(`["STD-1.0.1"]`, `["STD-9.9.9"]`), platform.ErrReference,
		"/recipes/0/levels/0", "STD-9.9.9"},
	{"a link to a controller the topology does not list", emuSub("to: hmc", "to: zzz"), platform.ErrReference,
		"/recipes/0/links/0/to", "zzz"},
	{"two recipes for one level", func(s string) string { return s + emuSecond }, platform.ErrMalformed,
		"/recipes/1/levels/0", ""},
	{"no serving port", emuSub("{port: eth0, serves: true}", "{port: eth0}"), platform.ErrMalformed,
		"/recipes/0/network", ""},
	{"two serving ports", emuSub("{port: eth1}", "{port: eth1, serves: true}"), platform.ErrMalformed,
		"/recipes/0/network", ""},
	{"a digest in capitals", emuSub(`"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`,
		`"0123456789ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef"`), platform.ErrMalformed,
		"/recipes/0/images/0/sha256", "ABCDEF"},
	{"a readiness bound over the most", emuSub("within: 3m", "within: 31m"), platform.ErrMalformed,
		"/recipes/0/ready/within", ""},
	{"a readiness bound of nothing", emuSub("within: 3m", "within: 0s"), platform.ErrMalformed,
		"/recipes/0/ready/within", ""},
	{"a KCS channel past four", emuSub("kcs: 3", "kcs: 5"), platform.ErrMalformed, "/recipes/0/kcs", ""},
	{"a console that is no port", emuSub("console: ttyS2", "console: ttyS16"), platform.ErrMalformed,
		"/recipes/0/console", "ttyS16"},
	{"an SSIF beside the KCS channel", emuSub("    kcs: 3\n", "    kcs: 3\n    ssif: {bus: aspeed.i2c.bus.11, address: 0x10}\n"),
		platform.ErrMalformed, "/recipes/0/ssif", ""},
	{"an SSIF on a bus outside the form", emuSub("    kcs: 3\n", "    ssif: {bus: \"No Bus\", address: 0x10}\n"),
		platform.ErrMalformed, "/recipes/0/ssif/bus", ""},
	{"an SSIF below the addresses", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.11, address: 0x04}\n"),
		platform.ErrMalformed, "/recipes/0/ssif/address", ""},
	{"an SSIF with no address", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.11}\n"), platform.ErrMalformed,
		"/recipes/0/ssif/address", ""},
	{"an SSIF at the address of a part", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.4, address: 0x48}\n"),
		platform.ErrMalformed, "/recipes/0/ssif/address", ""},
	{"an SSIF with a key it has not", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.11, address: 0x10, pec: true}\n"),
		platform.ErrMalformed, "/recipes/0/ssif", "pec"},
}

// emuHostile is what reaches the emulator's own syntax and opens something of the host, one row for each class.
var emuHostile = []emuRow{
	{"an option key that names a character device", emuSub("{fmc-model: mx66l51235f}", "{chardev: x}"),
		platform.ErrMalformed, "/recipes/0/machine/options", ""},
	{"a global whose property names a drive", emuSub(`"some-device.some-property"`, `"foo.drive"`),
		platform.ErrMalformed, "/recipes/0/globals", ""},
	{"a device that loads a file", emuSub("driver: tmp105", "driver: loader"), platform.ErrMalformed,
		"/recipes/0/devices/0/driver", ""},
	{"a device of a refused prefix", emuSub("driver: tmp105", "driver: vhost-user-blk"), platform.ErrMalformed,
		"/recipes/0/devices/0/driver", ""},
	{"a link that takes a character device", emuSub("as: usb-net", "as: isa-serial"), platform.ErrMalformed,
		"/recipes/0/links/0/as", ""},
	{"a value with a comma", emuSub("fmc-model: mx66l51235f", `fmc-model: "a,chardev=x"`), platform.ErrMalformed,
		"/recipes/0/machine/options", "chardev"},
	{"a value with an equals sign", emuSub("fmc-model: mx66l51235f", `fmc-model: "a=b"`), platform.ErrMalformed,
		"/recipes/0/machine/options", "a=b"},
	{"a value with a slash", emuSub("fmc-model: mx66l51235f", `fmc-model: "/etc/hostname"`), platform.ErrMalformed,
		"/recipes/0/machine/options", "hostname"},
}

// emuBlock replaces what lies between the line from and the line to of a file, from itself, with body.
func emuBlock(from, to, body string) func(string) string {
	return func(s string) string {
		i, j := strings.Index(s, from), strings.Index(s, to)
		if i < 0 || j < i {
			panic("emuBlock: no " + from)
		}
		return s[:i] + from + body + s[j:]
	}
}

func emuStorage(entries ...string) func(string) string {
	return emuBlock("    storage:\n", "    environment:\n", "      - "+strings.Join(entries, "\n      - ")+"\n")
}

// emuEnv replaces the environment with the given text, which holds its fields at six spaces.
func emuEnv(body string) func(string) string {
	return emuBlock("    environment:\n", "    network:\n", body)
}

func emuPieces(pieces string) func(string) string {
	return emuSub("pieces: [{at: 1MiB, length: 1MiB}, {at: 0, length: 64KiB}]", "pieces: ["+pieces+"]")
}

const (
	emuDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	emuFirst  = "{as: flash, size: 64MiB}"
	emuOther  = "  - levels: [\"STD-1.0.2\"]\n    machine: {type: ast2600-evb}\n    storage: [{as: flash, size: 1MiB}]\n" +
		"    network: [{port: eth0, serves: true}]\n"
	emuOpen = "  - images:\n"
)

func emuNoLevels(s string) string {
	return emuSub("  - levels: [\"STD-1.0.1\"]\n    images:\n", emuOpen)(s)
}

func emuRepeat(c string, n int) string { return strings.Repeat(c, n) }

// emuMore are the refusals of the bounds and forms, each at the edge: the rows below them accept the edge's other side.
var emuMore = []emuRow{
	{"a recipe for every level beside another", func(s string) string { return emuNoLevels(s) + emuOther }, platform.ErrMalformed,
		"/recipes/0", ""},
	{"a digest of 63 characters", emuSub(emuDigest, emuDigest[1:]), platform.ErrMalformed, "/recipes/0/images/0/sha256", ""},
	{"a digest twice", emuSub("      - sha256: \""+emuDigest+"\"\n",
		"      - sha256: \""+emuDigest+"\"\n      - sha256: \""+emuDigest+"\"\n"),
		platform.ErrMalformed, "/recipes/0/images/1/sha256", ""},
	{"a global with no dot", emuSub(`"some-device.some-property"`, "nodot"), platform.ErrMalformed, "/recipes/0/globals", ""},
	{"a value of 65 bytes", emuSub("fmc-model: mx66l51235f", "fmc-model: "+emuRepeat("a", 65)), platform.ErrMalformed,
		"/recipes/0/machine/options", ""},
	{"a name with a slash", emuSub("{fmc-model: mx66l51235f}", `{"a/b": x}`), platform.ErrMalformed,
		"/recipes/0/machine/options", ""},
	{"a name that starts with a dot", emuSub("{fmc-model: mx66l51235f}", `{".a": x}`), platform.ErrMalformed,
		"/recipes/0/machine/options", ""},
	{"a name of 129 bytes", emuSub("{fmc-model: mx66l51235f}", "{"+emuRepeat("a", 129)+": x}"), platform.ErrMalformed,
		"/recipes/0/machine/options", ""},
	{"a machine type outside the form", emuSub("type: ast2600-evb", `type: "a,b"`), platform.ErrMalformed,
		"/recipes/0/machine/type", ""},
	{"a driver outside the form", emuSub("driver: tmp105", "driver: Tmp105"), platform.ErrMalformed,
		"/recipes/0/devices/0/driver", ""},
	{"a link driver outside the form", emuSub("as: usb-net", "as: USB"), platform.ErrMalformed, "/recipes/0/links/0/as", ""},
	{"a device bus outside the form", emuSub("bus: aspeed.i2c.bus.3", `bus: "a,b"`), platform.ErrMalformed,
		"/recipes/0/devices/0/bus", ""},
	{"a link bus outside the form", emuSub("bus: usb-bus.0", `bus: "a/b"`), platform.ErrMalformed, "/recipes/0/links/0/bus", ""},
	{"an i2c bus outside the form", emuSub("bus: aspeed.i2c.bus.4", `bus: "a,b"`), platform.ErrMalformed,
		"/recipes/0/i2c/0/bus", ""},
	{"device options that open a file", emuSub("options: {}", "options: {chardev: x}"), platform.ErrMalformed,
		"/recipes/0/devices/0/options", ""},
	{"link options with a value outside the form", emuSub("{usb_version: 2}", `{usb_version: "a,b"}`), platform.ErrMalformed,
		"/recipes/0/links/0/options", ""},
	{"a device of an underscored refused prefix", emuSub("driver: tmp105", "driver: usb_host"), platform.ErrMalformed,
		"/recipes/0/devices/0/driver", ""},
	{"an option key of a refused name, underscored", emuSub("{fmc-model: mx66l51235f}", "{mem_path: x}"), platform.ErrMalformed,
		"/recipes/0/machine/options", ""},
	{"a memory below nothing", emuSub("memory: 512MiB", "memory: -1MiB"), platform.ErrMalformed, "/recipes/0/machine/memory", ""},
	{"a memory of no whole MiB", emuSub("memory: 512MiB", "memory: 1536KiB"), platform.ErrMalformed,
		"/recipes/0/machine/memory", ""},
	{"a memory over 8 GiB", emuSub("memory: 512MiB", "memory: 8193MiB"), platform.ErrMalformed, "/recipes/0/machine/memory", ""},
	{"a size that overflows", emuSub("memory: 512MiB", "memory: 17179869185GiB"), platform.ErrMalformed,
		"/recipes/0/machine/memory", ""},
	{"a device address below the bus's first", emuSub("address: 0x4c", "address: 0x07"), platform.ErrMalformed,
		"/recipes/0/devices/0/address", ""},
	{"a device address above the bus's last", emuSub("address: 0x4c", "address: 0x78"), platform.ErrMalformed,
		"/recipes/0/devices/0/address", ""},
	{"an i2c address below the bus's first", emuSub("address: 0x48", "address: 0x07"), platform.ErrMalformed,
		"/recipes/0/i2c/0/address", ""},
	{"an i2c address above the bus's last", emuSub("address: 0x48", "address: 0x78"), platform.ErrMalformed,
		"/recipes/0/i2c/0/address", ""},
	{"an address of a bus that a device has",
		emuSub("{bus: aspeed.i2c.bus.4, address: 0x48,", "{bus: aspeed.i2c.bus.3, address: 0x4c,"),
		platform.ErrMalformed, "/recipes/0/i2c/0/address", ""},
	{"two devices at an address", emuSub("      - {driver: tmp105, bus: aspeed.i2c.bus.3, address: 0x4c, options: {}}\n",
		"      - {driver: tmp105, bus: aspeed.i2c.bus.3, address: 0x4c}\n"+
			"      - {driver: tmp105, bus: aspeed.i2c.bus.3, address: 0x4c}\n"),
		platform.ErrMalformed, "/recipes/0/devices/1/address", ""},
	{"no storage", emuStorage(), platform.ErrMalformed, "/recipes/0/storage", ""},
	{"a first storage that is no flash", emuStorage("{as: emmc, size: 64MiB}", "{as: flash, size: 1MiB}"), platform.ErrMalformed,
		"/recipes/0/storage", ""},
	{"a storage of an unknown kind", emuStorage(emuFirst, "{as: nor, size: 1MiB}"), platform.ErrMalformed,
		"/recipes/0/storage/1/as", ""},
	{"a storage of no size", emuStorage(emuFirst, "{as: flash, size: 0}"), platform.ErrMalformed,
		"/recipes/0/storage/1/size", ""},
	{"a storage of a negative size", emuStorage(emuFirst, "{as: flash, size: -1}"), platform.ErrMalformed,
		"/recipes/0/storage/1/size", ""},
	{"a storage one byte over 4 GiB", emuStorage("{as: flash, size: 4294967297}"), platform.ErrMalformed,
		"/recipes/0/storage/0/size", ""},
	{"flashes of one byte over 16 GiB in all", emuStorage("{as: flash, size: 4GiB}", "{as: flash, size: 4GiB}",
		"{as: flash, size: 4GiB}", "{as: flash, size: 4GiB}", "{as: flash, size: 1}"), platform.ErrMalformed,
		"/recipes/0/storage", ""},
	{"an index of 16", emuStorage(emuFirst, "{as: flash, index: 16, size: 1MiB}"), platform.ErrMalformed,
		"/recipes/0/storage/1/index", ""},
	{"a negative index", emuStorage(emuFirst, "{as: flash, index: -1, size: 1MiB}"), platform.ErrMalformed,
		"/recipes/0/storage/1/index", ""},
	{"an index in use", emuStorage(emuFirst, "{as: flash, index: 0, size: 1MiB}"), platform.ErrMalformed,
		"/recipes/0/storage/1/index", ""},
	{"a piece that starts at the end", emuPieces("{at: 64MiB}"), platform.ErrMalformed, "/recipes/0/storage/0/pieces/0", ""},
	{"an address in octal", emuSub("address: 0x48, kind: sensor", "address: 0110, kind: sensor"), platform.ErrMalformed,
		"/recipes/0/i2c/0/address", ""},
	{"a size in octal", emuSub("kind: eeprom, size: 256", "kind: eeprom, size: 0400"), platform.ErrMalformed,
		"/recipes/0/i2c/1/size", ""},
	{"an index in octal", emuSub("{as: flash, index: 2, size: 1MiB}", "{as: flash, index: 02, size: 1MiB}"),
		platform.ErrMalformed, "/recipes/0/storage/1/index", ""},
	{"a piece that starts before the start", emuPieces("{at: -1}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/0/at", ""},
	{"a piece of negative length", emuPieces("{at: 0, length: -1}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/0/length", ""},
	{"a piece that ends one byte past", emuPieces("{at: 63MiB, length: 1048577}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/0", ""},
	{"pieces that overlap by a byte", emuPieces("{at: 0, length: 1MiB}, {at: 1048575, length: 1}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/1", ""},
	{"pieces that overlap, the later first", emuPieces("{at: 1MiB, length: 2MiB}, {at: 0, length: 1048577}"),
		platform.ErrMalformed, "/recipes/0/storage/0/pieces/1", ""},
	{"a piece of no length in another", emuPieces("{at: 0, length: 2}, {at: 1}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/1", ""},
	{"two pieces of no length at a byte", emuPieces("{at: 5}, {at: 5}"), platform.ErrMalformed,
		"/recipes/0/storage/0/pieces/1", ""},
	{"a port name outside the form", emuSub("{port: eth1}", `{port: "a b"}`), platform.ErrMalformed,
		"/recipes/0/network/1/port", ""},
	{"an i2c read of no address", emuSub("address: 0x48", "address: 0"), platform.ErrMalformed, "/recipes/0/i2c/0/address", ""},
	{"a piece that overlaps one after another's end", emuPieces("{at: 0, length: 2}, {at: 2, length: 1}, {at: 2, length: 2}"),
		platform.ErrMalformed, "/recipes/0/storage/0/pieces/2", ""},
	{"a port twice", emuSub("{port: eth1}", "{port: eth0}"), platform.ErrMalformed, "/recipes/0/network/1/port", ""},
	{"an environment of 7 bytes", emuEnv("      at: 0\n      size: 7\n      set: {a: b}\n"), platform.ErrMalformed,
		"/recipes/0/environment/size", ""},
	{"an environment over 1 MiB", emuEnv("      at: 0\n      size: 1048577\n      set: {a: b}\n"), platform.ErrMalformed,
		"/recipes/0/environment/size", ""},
	{"an environment one byte past the flash", emuEnv("      at: 67108857\n      size: 8\n      set: {a: \"\"}\n"),
		platform.ErrMalformed, "/recipes/0/environment", ""},
	{"an environment at a negative place", emuEnv("      at: -1\n      size: 8\n      set: {a: \"\"}\n"), platform.ErrMalformed,
		"/recipes/0/environment/at", ""},
	{"an environment that sets nothing", emuEnv("      at: 0\n      size: 64\n      set: {}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
	{"a variable of no name", emuEnv("      at: 0\n      size: 64\n      set: {\"\": a}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
	{"a variable name of 65 bytes", emuEnv("      at: 0\n      size: 256\n      set: {" + emuRepeat("a", 65) + ": a}\n"),
		platform.ErrMalformed, "/recipes/0/environment/set", ""},
	{"a variable name that is not printable", emuEnv("      at: 0\n      size: 64\n      set: {\"a\\x01\": a}\n"),
		platform.ErrMalformed, "/recipes/0/environment/set", ""},
	{"a variable name with an equals sign", emuEnv("      at: 0\n      size: 64\n      set: {\"a=b\": a}\n"),
		platform.ErrMalformed, "/recipes/0/environment/set", ""},
	{"a variable name with a space", emuEnv("      at: 0\n      size: 64\n      set: {\"a b\": a}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
	{"a value that is not printable", emuEnv("      at: 0\n      size: 64\n      set: {a: \"\\x01\"}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set/a", ""},
	{"a value of a delete character", emuEnv("      at: 0\n      size: 64\n      set: {a: \"\\x7f\"}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set/a", ""},
	{"an address that counts as 17 bytes, one short", emuEnv("      at: 0\n      size: 24\n      set: {e: {mac: eth0}}\n"),
		platform.ErrMalformed, "/recipes/0/environment/set", ""},
	{"a text that is one byte too many", emuEnv("      at: 0\n      size: 10\n      set: {ab: cd}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
	{"a link network of 7 bits", emuSub("net: 172.31.13.0/24", "net: 172.0.0.0/7"), platform.ErrMalformed,
		"/recipes/0/links/0/net", ""},
	{"a link network of 31 bits", emuSub("net: 172.31.13.0/24, peer: 172.31.13.251", "net: 172.31.13.0/31, peer: 172.31.13.1"),
		platform.ErrMalformed, "/recipes/0/links/0/net", ""},
	{"a link network that is IPv6", emuSub("net: 172.31.13.0/24, peer: 172.31.13.251", "net: fd00::/16, peer: fd00::1"),
		platform.ErrMalformed, "/recipes/0/links/0/net", ""},
	{"a link network that is no network", emuSub("net: 172.31.13.0/24", "net: nowhere"), platform.ErrMalformed,
		"/recipes/0/links/0/net", ""},
	{"a peer outside the network", emuSub("peer: 172.31.13.251", "peer: 172.31.14.1"), platform.ErrMalformed,
		"/recipes/0/links/0/peer", ""},
	{"a peer that is no address", emuSub("peer: 172.31.13.251", "peer: nowhere"), platform.ErrMalformed,
		"/recipes/0/links/0/peer", ""},
	{"a note of 65 bytes", emuSub("name: SOME_NOTE", "name: "+emuRepeat("N", 65)), platform.ErrMalformed,
		"/recipes/0/lines/power-out/name", ""},
	{"a note that is not printable", emuSub("name: SOME_NOTE", `name: "a\x01"`), platform.ErrMalformed,
		"/recipes/0/lines/power-out/name", ""},
	{"a KCS channel below nothing", emuSub("kcs: 3", "kcs: -1"), platform.ErrMalformed, "/recipes/0/kcs", ""},
	{"an address of no port", emuEnv("      at: 0\n      size: 64\n      set: {e: {mac: \"\"}}\n"), platform.ErrMalformed,
		"/recipes/0/environment/set", ""},
}

// emuChip is a file whose clock is a chip on a bus, in the place of its sensor and of the clock of the registers, with mutate
// applied.
func emuChip(mutate func(string) string) func(string) string {
	return func(s string) string {
		s = emuSub("kind: sensor, signal: gpu1.temp}", "kind: clock, chip: nct3018y}")(s)
		return mutate(emuSub("    clock: {rtc: two-counter, at: 0x1e781000}\n", "")(s))
	}
}

// emuEdge are the edges that the rows above step over: each file must be accepted.
var emuEdge = []struct {
	name   string
	mutate func(string) string
}{
	{"a clock chip and no clock of the registers", emuChip(func(s string) string { return s })},
	{"a clock in the last words of the address space", emuSub("at: 0x1e781000", "at: 0xffffffec")},
	{"defaults of 1 MiB", emuSub("size: 8KiB}", "size: 1MiB}")},
	{"a piece whose offset and length end where the largest image does", emuSub("{at: 1MiB, length: 1MiB}",
		"{at: 1MiB, from: 4095MiB, length: 1MiB}")},
	{"a recipe for every level, alone", emuNoLevels},
	{"a value of 64 bytes", emuSub("fmc-model: mx66l51235f", "fmc-model: "+emuRepeat("a", 64))},
	{"a name of 128 bytes", emuSub("{fmc-model: mx66l51235f}", "{"+emuRepeat("a", 128)+": x}")},
	{"a value with a dot, colon and plus", emuSub("fmc-model: mx66l51235f", "fmc-model: A.b:c+d_e-f")},
	{"a memory of 8 GiB", emuSub("memory: 512MiB", "memory: 8GiB")},
	{"no memory", emuSub("      memory: 512MiB\n", "")},
	{"a device at the first address", emuSub("address: 0x4c", "address: 0x08")},
	{"a device at the last address", emuSub("address: 0x4c", "address: 0x77")},
	{"an i2c read at the first address", emuSub("address: 0x48", "address: 0x08")},
	{"an i2c read at the last address", emuSub("address: 0x48", "address: 0x77")},
	{"an EEPROM of 128 bytes", emuSub("size: 256", "size: 128")},
	{"an EEPROM of 64 KiB", emuSub("size: 256", "size: 64KiB")},
	{"an EEPROM of 4 KiB", emuSub("size: 256", "size: 4096")},
	{"registers at the first and last place", emuSub("{at: 1, reads: power, of: host}", "{at: 255, reads: power, of: host}")},
	{"a version field of 3", emuSub("field: 1", "field: 3")},
	{"a version field left out", emuSub(", field: 1", "")},
	{"a power of a part with a power region", emuSub("reads: power, of: host", "reads: power, of: gpu1")},
	{"an address of another bus", emuSub("address: 0x48", "address: 0x4c")},
	{"a device at no address", emuSub("address: 0x4c, ", "")},
	{"a storage of 4 GiB", emuStorage("{as: flash, size: 4GiB}")},
	{"storage of 16 GiB in all", emuStorage("{as: flash, size: 4GiB}", "{as: flash, size: 4GiB}", "{as: emmc, size: 4GiB}",
		"{as: emmc, size: 4GiB}")},
	{"an index of 15", emuStorage(emuFirst, "{as: flash, index: 15, size: 1MiB}")},
	{"an index on another interface", emuStorage(emuFirst, "{as: emmc, index: 0, size: 1MiB}",
		"{as: flash, index: 2, size: 1MiB}", "{as: emmc, size: 1MiB}")},
	{"a piece of the last byte", emuPieces("{at: 67108863}")},
	{"a piece that ends at the end", emuPieces("{at: 63MiB, length: 1MiB}")},
	{"pieces that touch", emuPieces("{at: 0, length: 1MiB}, {at: 1MiB, length: 1}")},
	{"pieces of no length that touch", emuPieces("{at: 0}, {at: 1}")},
	{"an environment of 8 bytes", emuEnv("      at: 0\n      size: 8\n      set: {a: \"\"}\n")},
	{"an environment of 1 MiB", emuEnv("      at: 0\n      size: 1MiB\n      set: {a: b}\n")},
	{"an environment that ends at the flash", emuEnv("      at: 67108856\n      size: 8\n      set: {a: \"\"}\n")},
	{"a variable name of 64 bytes", emuEnv("      at: 0\n      size: 256\n      set: {" + emuRepeat("a", 64) + ": a}\n")},
	{"values of the printable edges", emuEnv("      at: 0\n      size: 64\n      set: {a: \" ~\"}\n")},
	{"an address that fits exactly", emuEnv("      at: 0\n      size: 25\n      set: {e: {mac: eth0}}\n")},
	{"a text that fits exactly", emuEnv("      at: 0\n      size: 11\n      set: {ab: cd}\n")},
	{"a link network of 8 bits", emuSub("net: 172.31.13.0/24", "net: 172.0.0.0/8")},
	{"a link network of 30 bits", emuSub("net: 172.31.13.0/24, peer: 172.31.13.251", "net: 172.31.13.0/30, peer: 172.31.13.1")},
	{"a note of 64 bytes", emuSub("name: SOME_NOTE", "name: "+emuRepeat("N", 64))},
	{"a KCS channel of 4", emuSub("kcs: 3", "kcs: 4")},
	{"an SSIF in place of the KCS channel", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.11, address: 0x10}\n")},
	{"an SSIF at the top address", emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.11, address: 0x77}\n")},
	{"a readiness bound of 30 minutes", emuSub("within: 3m", "within: 30m")},
}

// emuDenied is the names that open something of the host, written out once more here, apart from the package's own list:
// keys of options and globals, drivers, and the prefixes of drivers. The keys end with some of each shape that is refused
// whatever its name: a character device's numbered key, a key that ends in "file", and one that starts with "pcap".
var (
	emuDeniedKeys = strings.Fields(`chardev netdev drive file filename path script downscript fd fds vhostfd vhostfds sock socket
		host hostfwd guestfwd smb tftp bootfile dumpdtb dtb kernel initrd append firmware bios memory-backend memdev mem-path
		share logfile romfile pflash0 pflash1 sdrfile frudatafile cdat pcap pcapfile jsonfile vpd-file evdev hidraw shim
		rootdir sysfsdev serial0 audiodev accel spdm-port spdm_port ebpf-rss-fds lsa pmrdev persistent-memdev volatile-memdev
		volatile-dc-memdev chardev3 chardev12 foo-file somefile pcap-out pcapx`)
	emuDeniedDrivers = strings.Fields(`loader guest-loader isa-serial pci-serial pci-serial-2x pci-serial-4x usb-serial
		usb-braille virtserialport virtconsole ipmi-bmc-extern i2c-extern i2c-extern-controller usb-redir-export usb-mtp
		u2f-passthru ipoctal232 tpci200 rocker`)
	emuDeniedPrefixes = strings.Fields(`vfio vhost ivshmem virtio-9p usb-host usb-redir xen tpm- ccid- virtio-input-host
		uefi-vars`)
)

func emuRefused(t *testing.T, r emuRow, why string) {
	t.Helper()
	_, err := platform.Load(emuTree(map[string]string{emuBMC: r.mutate(emuRich)}), b1)
	if !errors.Is(err, r.is) {
		t.Fatalf("Load = %v, want a refusal that is %v", err, r.is)
	}
	msg := err.Error()
	if !strings.Contains(msg, emuBMC) || !strings.Contains(msg, " "+r.at+": ") {
		t.Errorf("Load = %q, want the file and the pointer %s named", msg, r.at)
	}
	if r.leak != "" && strings.Contains(msg, r.leak) {
		t.Errorf("Load = %q, which quotes %q from the file", msg, r.leak)
	}
	if why != "" && !strings.Contains(msg, why) {
		t.Errorf("Load = %q, want it to say %q", msg, why)
	}
}

func TestEmulation(t *testing.T) {
	t.Run("T-EMUC-001", func(t *testing.T) {
		t.Run("the SDK image's file is accepted and holds for its level", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuFile(t, "sdk.yaml", "v11.01", "STD-1.0.1")}), b1)
			r, ok := p.Emulation["bmc"].For("STD-1.0.1")
			if !ok || r.Machine.Type != "ast2600-evb" || len(r.Lines) != 12 || r.Console != "ttyS2" || r.KCS != 3 ||
				r.Clock == nil || r.Clock.At != 0x1e781000 {
				t.Fatalf("For(STD-1.0.1) = %+v, %v, want the SDK recipe", r, ok)
			}
			if _, ok := p.Emulation["bmc"].For("STD-1.0.2"); ok {
				t.Error("For picked a recipe for a level that none lists")
			}
		})
		t.Run("the catalina file is accepted and holds for its level", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuFile(t, "catalina.yaml", "20250619123021", "STD-1.0.2"),
				"hardware.yaml": emuPowered()}), b1)
			r, ok := p.Emulation["bmc"].For("STD-1.0.2")
			chip := func(x platform.RecipeI2C) bool {
				return x.Bus == "aspeed.i2c.bus.6" && x.Address == 0x6f && x.Kind == platform.PartClock && x.Chip == "nct3018y"
			}
			if !ok || r.Machine.Type != "catalina-bmc" || len(r.Links) != 1 || r.Links[0].To != "hmc" ||
				r.Lines["power-out"].Pin != "gpioS2" || r.Clock != nil || !slices.ContainsFunc(r.I2C, chip) || muxed(r) != 3 {
				t.Fatalf("For(STD-1.0.2) = %+v, %v, want the catalina recipe", r, ok)
			}
		})
		t.Run("the romulus file is accepted and holds for its level", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuFile(t, "romulus.yaml", "20250128071340", "STD-1.0.1")}), b1)
			r, ok := p.Emulation["bmc"].For("STD-1.0.1")
			if !ok || r.Machine.Type != "romulus-bmc" || r.Clock != nil || r.Console != "" ||
				r.Lines["power-out"].Pin != "gpioD1" || r.Lines["power-out"].Mode != platform.LineLevel ||
				len(r.Storage) != 2 || r.Storage[1].Holds == nil || *r.Storage[1].Index != 2 {
				t.Fatalf("For(STD-1.0.1) = %+v, %v, want the romulus recipe", r, ok)
			}
		})
		for name, mutate := range map[string]func(string) string{
			"an eMMC of 64 GiB": emuSub("{as: emmc, size: 16MiB", "{as: emmc, size: 64GiB"),
			"a piece from the end of an image of 64 GiB": emuSub("{at: 1MiB, length: 1MiB}",
				"{at: 1MiB, from: 67107840KiB, length: 1MiB}"),
			"defaults past 4 GiB of the image": emuSub("{at: 0x100000,", "{at: 5GiB,"),
			"eMMCs whose sizes and pieces pass 16 GiB, whose zeros are not yet known": emuStorage(emuFirst,
				"{as: emmc, size: 64GiB, pieces: [{at: 0, length: 17GiB}]}", "{as: emmc, size: 64GiB, pieces: [{at: 0}]}"),
			"defaults that end where the largest image ends": emuSub("{at: 0x100000,", "{at: 67108856KiB,"),
			"flashes of 16 GiB in all beside an eMMC": emuStorage("{as: flash, size: 4GiB}", "{as: flash, size: 4GiB}",
				"{as: flash, size: 4GiB}", "{as: flash, size: 4GiB}", "{as: emmc, size: 1MiB, pieces: [{at: 0}]}"),
		} {
			t.Run(name+" is accepted", func(t *testing.T) {
				load(t, emuTree(map[string]string{emuBMC: mutate(emuRich)}), b1)
			})
		}
		t.Run("a file of every field is read into them", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuRich}), b1)
			r, ok := p.Emulation["bmc"].For("STD-1.0.1")
			if !ok {
				t.Fatal("no recipe for the level")
			}
			s := r.Storage
			if len(s) != 3 || s[0].Size != 64<<20 || s[0].Pieces[1].Length != 64<<10 || *s[1].Index != 2 ||
				s[2].As != platform.StorageEMMC {
				t.Errorf("Storage = %+v", s)
			}
			e := r.Environment
			if e == nil || e.At != 0x140000 || e.Size != 128<<10 || len(e.Set) != 2 || e.Set[0].Name != "bootcmd" ||
				e.Set[1].Value.MAC != "eth0" {
				t.Errorf("Environment = %+v", e)
			}
			if c := r.Clock; c == nil || c.RTC != "two-counter" || c.At != 0x1e781000 || s[2].Pieces[0].From != 64<<10 ||
				!e.Replace || e.Defaults == nil || e.Defaults.At != 0x100000 || e.Defaults.Size != 8<<10 {
				t.Errorf("clock %+v, piece %+v, environment %+v", c, s[2].Pieces[0], e)
			}
			if r.Machine.Memory != 512<<20 || r.Machine.Options["fmc-model"] != "mx66l51235f" ||
				r.Globals["some-device.some-property"] != "on" || r.Devices[0].Address != 0x4c ||
				r.Links[0].Options["usb_version"] != "2" || r.I2C[0].Signal != "gpu1.temp" || r.I2C[1].Size != 256 ||
				*r.I2C[1].FRU != 0 ||
				r.I2C[2].Registers[2].Firmware != "fw" || r.I2C[2].Registers[2].Field != 1 || r.Ready.Within != 3*time.Minute {
				t.Errorf("recipe = %+v", r)
			}
			if d := r.Lines["power-good"].Delay; d.Assert != 20*time.Millisecond || d.Deassert != time.Second {
				t.Errorf("the power good delay = %+v", d)
			}
			if got, want := r.LineKeys(), []string{"power-out", "reset-out", "power-good"}; !slices.Equal(got, want) {
				t.Errorf("the lines are in the order %v, want the file's, %v", got, want)
			}
		})
		t.Run("a readiness bound left out is three minutes", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuSub("    ready: {within: 3m}\n", "")(emuRich)}), b1)
			if r, _ := p.Emulation["bmc"].For("STD-1.0.1"); r == nil || r.Ready.Within != 3*time.Minute {
				t.Errorf("Ready = %+v, want 3m", r)
			}
		})
		for _, r := range append(slices.Clone(emuBroken), emuMore...) {
			t.Run(r.name, func(t *testing.T) { emuRefused(t, r, "") })
		}
		for _, e := range emuEdge {
			t.Run("accepted: "+e.name, func(t *testing.T) { load(t, emuTree(map[string]string{emuBMC: e.mutate(emuRich)}), b1) })
		}
		t.Run("a part of no kind, as an entry of a signal alone was, is told its kind is wanted", func(t *testing.T) {
			emuRefused(t, emuRow{"", emuSub("kind: sensor, ", ""), platform.ErrMalformed, "/recipes/0/i2c/0/kind", ""},
				"a part without its kind")
		})
		t.Run("an EEPROM of a FRU device is refused where the BMC's set serves no IPMI", func(t *testing.T) {
			plain := strings.ReplaceAll(base[bmcSet], "rly", "hmc")
			_, err := platform.Load(emuTree(map[string]string{emuBMC: emuRich, bmcSet: plain}), b1)
			if !errors.Is(err, platform.ErrReference) || !strings.Contains(err.Error(), " /recipes/0/i2c/1/fru: ") {
				t.Errorf("Load = %v, want a reference refused at the EEPROM's fru", err)
			}
		})
		t.Run("an EEPROM's FRU is held to the set of every level its recipe holds for", func(t *testing.T) {
			tree := emuTree(map[string]string{emuBMC: emuNoLevels(emuRich), bmc8Set: standIn()})
			_, err := platform.Load(tree, b1)
			if !errors.Is(err, platform.ErrReference) || !strings.Contains(err.Error(), " /recipes/0/i2c/1/fru: ") ||
				!strings.Contains(err.Error(), "STD-1.0.2") {
				t.Errorf("Load = %v, want a reference refused at the EEPROM's fru, of the level whose set lacks it", err)
			}
			tree[bmc8Set].Data = []byte(standIn() + emuIPMI)
			if _, err := platform.Load(tree, b1); err != nil {
				t.Errorf("Load = %v, where the set of each level serves the FRU device", err)
			}
		})
		t.Run("only the recipe that runs at the bundle's level is held to the sets", func(t *testing.T) {
			other := strings.Replace(emuRich, `["STD-1.0.1"]`, `["STD-1.0.2"]`, 1)
			other = strings.Replace(other, "fru: 0", "fru: 7", 1)
			if _, err := platform.Load(emuTree(map[string]string{emuBMC: other}), b1); err != nil {
				t.Errorf("Load = %v, for a bundle that the recipe does not hold for", err)
			}
		})
		t.Run("a recipe for every level holds for any", func(t *testing.T) {
			p := load(t, emuTree(map[string]string{emuBMC: emuNoLevels(emuRich)}), b1)
			if r, ok := p.Emulation["bmc"].For("STD-9.9.9"); !ok || r.Machine.Type != "ast2600-evb" {
				t.Errorf("For = %+v, %v", r, ok)
			}
		})
		t.Run("indexes that were left out are the next free of the interface after those before", func(t *testing.T) {
			file := emuStorage("{as: flash, size: 1MiB}", "{as: flash, index: 5, size: 1MiB}", "{as: flash, size: 1MiB}",
				"{as: emmc, size: 1MiB}", "{as: emmc, index: 7, size: 1MiB}", "{as: emmc, size: 1MiB}")(emuRich)
			p := load(t, emuTree(map[string]string{emuBMC: emuSub("at: 0x140000", "at: 0")(file)}), b1)
			r, _ := p.Emulation["bmc"].For("STD-1.0.1")
			var got []int
			for _, s := range r.Storage {
				got = append(got, *s.Index)
			}
			if want := []int{0, 5, 6, 2, 7, 8}; !slices.Equal(got, want) {
				t.Errorf("indexes = %v, want %v", got, want)
			}
		})
	})
	t.Run("the file's usb ports", func(t *testing.T) {
		with := func(usb string) func(string) string { return emuSub("    kcs: 3\n", "    usb: "+usb+"\n    kcs: 3\n") }
		for _, ports := range []int{1, 7} {
			t.Run(strconv.Itoa(ports)+" ports", func(t *testing.T) {
				doc := with("{hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: " + strconv.Itoa(ports) + "}")(emuRich)
				p := load(t, emuTree(map[string]string{emuBMC: doc}), b1)
				r, _ := p.Emulation["bmc"].For("STD-1.0.1")
				want := platform.RecipeUSB{Hub: "/machine/soc/vhub", Driver: "soc.vhub-hub", Ports: ports}
				if r.USB == nil || *r.USB != want {
					t.Errorf("USB = %+v", r.USB)
				}
			})
		}
		refused := func(name, usb, at, leak string) {
			t.Run(name, func(t *testing.T) {
				r := emuRow{name, with(usb), platform.ErrMalformed, at, leak}
				emuRefused(t, r, "")
				emuRefused(t, r, "")
			})
		}
		refused("no port", "{hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 0}", "/recipes/0/usb/ports", "")
		refused("ports left out", "{hub: /machine/soc/vhub, driver: soc.vhub-hub}", "/recipes/0/usb/ports", "")
		refused("eight ports", "{hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: 8}", "/recipes/0/usb/ports", "")
		refused("ports below none", "{hub: /machine/soc/vhub, driver: soc.vhub-hub, ports: -1}", "/recipes/0/usb/ports", "")
		refused("no hub", "{driver: soc.vhub-hub, ports: 1}", "/recipes/0/usb/hub", "")
		refused("no driver", "{hub: /machine/soc/vhub, ports: 1}", "/recipes/0/usb/driver", "")
		refused("a driver outside a name's form", `{hub: /machine/soc/vhub, driver: "a,b", ports: 1}`,
			"/recipes/0/usb/driver", "")
		refused("a driver that opens the host", "{hub: /machine/soc/vhub, driver: usb-host, ports: 1}",
			"/recipes/0/usb/driver", "")
		for name, hub := range map[string]string{
			"a comma":                  `"/machine/soc/vhub,id=x"`,
			"an equals sign":           `"/machine/soc/a=b"`,
			"a space":                  `"/machine/soc/a b"`,
			"an empty part":            "/machine//vhub",
			"a trailing slash":         "/machine/soc/vhub/",
			"a path outside the board": "/tmp/vhub",
			"no leading slash":         "machine/soc/vhub",
			"a part that steps up":     "/machine/../objects/x",
			"over 128 bytes":           "/machine/" + emuRepeat("a", 120),
		} {
			refused(name, "{hub: "+hub+", driver: soc.vhub-hub, ports: 1}", "/recipes/0/usb/hub", "")
		}
		t.Run("128 bytes is the longest", func(t *testing.T) {
			doc := with("{hub: /machine/" + emuRepeat("a", 119) + ", driver: soc.vhub-hub, ports: 1}")(emuRich)
			load(t, emuTree(map[string]string{emuBMC: doc}), b1)
		})
	})
	t.Run("T-EMUC-002", func(t *testing.T) {
		for _, r := range emuHostile {
			t.Run(r.name, func(t *testing.T) { emuRefused(t, r, opensHost) })
		}
		t.Run("a value with a comma alone", func(t *testing.T) {
			emuRefused(t, emuRow{"", emuSub("fmc-model: mx66l51235f", `fmc-model: "a,b"`), platform.ErrMalformed,
				"/recipes/0/machine/options", ""}, opensHost)
		})
		t.Run("every name of the list is refused", func(t *testing.T) {
			for _, k := range emuDeniedKeys {
				emuRefused(t, emuRow{k, emuSub("{fmc-model: mx66l51235f}", "{"+k+": x}"), platform.ErrMalformed,
					"/recipes/0/machine/options", ""}, opensHost)
				emuRefused(t, emuRow{k, emuSub(`"some-device.some-property"`, `"dev.`+k+`"`), platform.ErrMalformed,
					"/recipes/0/globals", ""}, opensHost)
			}
			for _, d := range emuDeniedDrivers {
				emuRefused(t, emuRow{d, emuSub("driver: tmp105", "driver: "+d), platform.ErrMalformed,
					"/recipes/0/devices/0/driver", ""}, opensHost)
				emuRefused(t, emuRow{d, emuSub("as: usb-net", "as: "+d), platform.ErrMalformed,
					"/recipes/0/links/0/as", ""}, opensHost)
			}
			for _, p := range emuDeniedPrefixes {
				emuRefused(t, emuRow{p, emuSub("driver: tmp105", "driver: "+p+"x"), platform.ErrMalformed,
					"/recipes/0/devices/0/driver", ""}, opensHost)
			}
		})
	})
	t.Run("a file for a controller the topology does not list is refused as stray", func(t *testing.T) {
		_, err := platform.Load(emuTree(map[string]string{"emulation/zzz.yaml": emuRich}), b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), "emulation/zzz.yaml") ||
			!strings.Contains(err.Error(), emuStray) {
			t.Errorf("Load = %v, want the file refused as stray", err)
		}
	})
	t.Run("a controller's directory named as an emulation file is refused as stray", func(t *testing.T) {
		_, err := platform.Load(emuTree(map[string]string{"controllers/bmc.yaml/STD-9.yaml": "x"}), b1)
		if !errors.Is(err, platform.ErrMalformed) || !strings.Contains(err.Error(), emuStray) {
			t.Errorf("Load = %v, want the directory refused as stray", err)
		}
	})
	t.Run("a tree with no emulation directory loads with none", func(t *testing.T) {
		if p := load(t, emuTree(nil), b1); len(p.Emulation) != 0 {
			t.Errorf("Emulation = %v, want none", p.Emulation)
		}
	})
}

// muxed is how many parts of r are PMBus parts behind the multiplexer of bus 1.
func muxed(r *platform.Recipe) (n int) {
	for _, x := range r.I2C {
		if x.Kind == platform.PartPMBus && x.Bus == "aspeed.i2c.bus.1" && x.Mux != nil && x.Mux.Address == 0x70 {
			n++
		}
	}
	return n
}

// emuPowered is the fixture hardware with the power parts of the second board's recipe: each a part of the host with power of
// its own, and a signal for each reading.
func emuPowered() string {
	hw := base["hardware.yaml"]
	var parts, signals, charts strings.Builder
	for _, of := range []string{"efuse0", "hsc2", "hsc3"} {
		parts.WriteString("  " + of + ": {kind: hsc}\n")
		parts.WriteString("  " + of + "-input: {kind: hsc}\n")
		charts.WriteString("  " + of + ": {parent: host, regions: [power], parentEvents: {ac-loss: propagate}}\n")
		for _, r := range []string{"-input.vin", ".vout", ".iout", ".pin", "-input.temp"} {
			signals.WriteString("  " + of + r + ": {from: \"noise(12.0, 0.0)\"}\n")
		}
	}
	hw = strings.Replace(hw, "components:\n", "components:\n"+parts.String(), 1)
	hw = strings.Replace(hw, "signals:\n", "signals:\n"+signals.String(), 1)
	return strings.ReplaceAll(hw+charts.String(), "rly", "hmc")
}

// emuPart is a PMBus part of the rich file's board, behind a multiplexer, its five readings from the card's one signal.
const emuPart = "      - {bus: aspeed.i2c.bus.4, mux: {address: 0x70, channel: 0}, address: 0x22, kind: pmbus, chip: mp5990, " +
	"of: gpu1,\n         signals: {vin: gpu1.temp, vout: gpu1.temp, iout: gpu1.temp, pin: gpu1.temp, temp: gpu1.temp}}\n"

// emuMux is the rich file with PMBus part(s) added.
func emuMux(parts ...string) func(string) string {
	const clock = "    clock: {rtc: two-counter, at: 0x1e781000}\n"
	return emuSub(clock, strings.Join(parts, "")+clock)
}

func TestEmulationPMBus(t *testing.T) {
	edit := func(old, new string) string {
		if !strings.Contains(emuPart, old) {
			t.Fatalf("no %q in the part", old)
		}
		return strings.Replace(emuPart, old, new, 1)
	}
	const at, mux = "/recipes/0/i2c/3", "/recipes/0/i2c/3/mux"
	bad, ref := platform.ErrMalformed, platform.ErrReference
	refused := func(t *testing.T, rows ...emuRow) {
		for _, r := range rows {
			t.Run(r.name, func(t *testing.T) { emuRefused(t, r, "") })
		}
	}
	part := func(name string, p string, is error, at string) emuRow { return emuRow{name, emuMux(p), is, at, ""} }
	t.Run("T-EMUC-115", func(t *testing.T) {
		onParent := func(addr string) string {
			return "      - {bus: aspeed.i2c.bus.4, address: " + addr + ", kind: sensor, signal: gpu1.temp}\n"
		}
		refused(t,
			part("a channel past 7", edit("channel: 0", "channel: 8"), bad, mux+"/channel"),
			part("a channel below 0", edit("channel: 0", "channel: -1"), bad, mux+"/channel"),
			part("no channel", edit(", channel: 0", ""), bad, mux+"/channel"),
			part("a mux below 0x70", edit("address: 0x70", "address: 0x6f"), bad, mux+"/address"),
			part("a mux above 0x77", edit("address: 0x70", "address: 0x78"), bad, mux+"/address"),
			part("no mux address", edit("address: 0x70, ", ""), bad, mux+"/address"),
			part("a part at the mux's own address behind it", edit("address: 0x22", "address: 0x70"), bad, at+"/address"),
			emuRow{"a part on the bus at the mux's address, after it", emuMux(emuPart, onParent("0x70")), bad,
				"/recipes/0/i2c/4/address", ""},
			emuRow{"a part on the bus at the mux's address, before it", emuMux(onParent("0x70"), emuPart), bad,
				"/recipes/0/i2c/3/address", ""},
			emuRow{"a part on the bus at a channel part's address, after it", emuMux(emuPart, onParent("0x22")), bad,
				"/recipes/0/i2c/4/address", ""},
			emuRow{"a part on the bus at a channel part's address, before it", emuMux(onParent("0x22"), emuPart), bad,
				"/recipes/0/i2c/3/address", ""},
			emuRow{"a device at a channel part's address", func(s string) string {
				part := strings.Replace(edit("aspeed.i2c.bus.4", "aspeed.i2c.bus.3"), "address: 0x22", "address: 0x4c", 1)
				return emuMux(part)(s)
			}, bad, "/recipes/0/devices/0/address", ""},
			emuRow{"an SSIF at a channel part's address", func(s string) string {
				return emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.4, address: 0x22}\n")(emuMux(emuPart)(s))
			}, bad, "/recipes/0/ssif/address", ""},
			emuRow{"two parts on one slot", emuMux(emuPart, emuPart), bad, "/recipes/0/i2c/4/address", ""},
			emuRow{"an SSIF at the mux's address", func(s string) string {
				return emuSub("    kcs: 3\n", "    ssif: {bus: aspeed.i2c.bus.4, address: 0x70}\n")(emuMux(emuPart)(s))
			}, bad, "/recipes/0/ssif/address", ""},
		)
		t.Run("one address on two channels and behind a mux of another bus is taken", func(t *testing.T) {
			doc := emuMux(emuPart, edit("channel: 0", "channel: 7"),
				edit("bus: aspeed.i2c.bus.4, mux", "bus: aspeed.i2c.bus.5, mux"))(emuRich)
			r, ok := load(t, emuTree(map[string]string{emuBMC: doc}), b1).Emulation["bmc"].For("STD-1.0.1")
			if !ok || r.I2C[3].Mux == nil || r.I2C[3].Mux.Address != 0x70 || *r.I2C[4].Mux.Channel != 7 ||
				r.I2C[5].Bus != "aspeed.i2c.bus.5" {
				t.Errorf("parts = %+v", r.I2C)
			}
		})
		t.Run("every kind may sit behind a mux", func(t *testing.T) {
			doc := emuMux("      - {bus: aspeed.i2c.bus.4, mux: {address: 0x77, channel: 3}, address: 0x2c, kind: sensor, " +
				"signal: gpu1.temp}\n")(emuRich)
			load(t, emuTree(map[string]string{emuBMC: doc}), b1)
		})
	})
	t.Run("T-EMUC-116", func(t *testing.T) {
		refused(t,
			part("a chip off the list", edit("mp5990", "lm25066"), bad, at+"/chip"),
			part("no chip", edit("chip: mp5990, ", ""), bad, at+"/chip"),
			part("no of", edit("of: gpu1,", ""), bad, at+"/of"),
			part("an unknown of", edit("of: gpu1", "of: gpu9"), ref, at+"/of"),
			part("an of with no power", edit("of: gpu1", "of: psu1"), ref, at+"/of"),
			part("a reading missing", edit("vout: gpu1.temp, ", ""), bad, at+"/signals/vout"),
			part("a reading the chip has not", edit("vin: gpu1.temp", "vin: gpu1.temp, iin: gpu1.temp"), bad, at+"/signals"),
			part("no signals", edit(",\n         signals: {vin: gpu1.temp, vout: gpu1.temp, iout: gpu1.temp, pin: gpu1.temp, "+
				"temp: gpu1.temp}", ""), bad, at+"/signals"),
			part("an unknown signal", edit("vin: gpu1.temp", "vin: gpu1.nope"), ref, at+"/signals/vin"),
			part("a shunt on a chip that has its own", edit("of: gpu1,", "of: gpu1, shunt: 100,"), bad, at+"/shunt"),
			part("a key of another kind", edit("of: gpu1,", "of: gpu1, size: 256,"), bad, at+"/size"),
			part("an ltc4287 with no shunt", edit("chip: mp5990", "chip: ltc4287"), bad, at+"/shunt"),
			part("a shunt of nothing", edit("chip: mp5990", "chip: ltc4287, shunt: 0"), bad, at+"/shunt"),
			part("a shunt below nothing", edit("chip: mp5990", "chip: ltc4287, shunt: -1"), bad, at+"/shunt"),
			part("a shunt past the bound", edit("chip: mp5990", "chip: ltc4287, shunt: 10001"), bad, at+"/shunt"),
			emuRow{"signals on a sensor", emuSub("signal: gpu1.temp}", "signal: gpu1.temp, signals: {vin: gpu1.temp}}"), bad,
				"/recipes/0/i2c/0/signals", ""},
			emuRow{"an of on a sensor", emuSub("signal: gpu1.temp}", "signal: gpu1.temp, of: gpu1}"), bad,
				"/recipes/0/i2c/0/of", ""},
		)
		for name, chip := range map[string]string{"mp5990": "chip: mp5990", "xdp710": "chip: xdp710",
			"ltc4287": "chip: ltc4287, shunt: 100"} {
			t.Run("a full entry of "+name+" is taken", func(t *testing.T) {
				p := load(t, emuTree(map[string]string{emuBMC: emuMux(edit("chip: mp5990", chip))(emuRich)}), b1)
				r, _ := p.Emulation["bmc"].For("STD-1.0.1")
				x := r.I2C[3]
				if x.Kind != platform.PartPMBus || x.Chip != name || x.Of != "gpu1" || x.Signals["pin"] != "gpu1.temp" ||
					name == "ltc4287" && x.Shunt != 100 {
					t.Errorf("part = %+v", x)
				}
			})
		}
	})
}

// emuHeld is the rich file's second flash made a part's own, changed by with.
func emuHeld(with ...func(string) string) func(string) string {
	held := "{as: flash, index: 2, size: 1MiB, holds: {component: bios, firmware: fw, format: ffs}}"
	for _, f := range with {
		held = f(held)
	}
	return emuSub("{as: flash, index: 2, size: 1MiB}", held)
}

func TestEmulationHolds(t *testing.T) {
	t.Run("T-EMUC-106", func(t *testing.T) {
		p := load(t, emuTree(map[string]string{emuBMC: emuHeld()(emuRich)}), b1)
		r, _ := p.Emulation["bmc"].For("STD-1.0.1")
		if h := r.Storage[1].Holds; h == nil || *h != (platform.RecipeHolds{Component: "bios", Firmware: "fw",
			Format: platform.FormatFFS}) {
			t.Fatalf("Holds = %+v", h)
		}
		twice := "{as: flash, index: 3, size: 1MiB, holds: {component: bios, firmware: fw, format: ffs}}\n      - " +
			"{as: emmc, size: 16MiB"
		for _, row := range []emuRow{
			{name: "on the boot flash", mutate: emuSub("size: 64MiB, pieces: [{at: 1MiB, length: 1MiB}, {at: 0, length: 64KiB}]}",
				"size: 64MiB, holds: {component: bios, firmware: fw, format: ffs}}"), is: platform.ErrMalformed,
				at: "/recipes/0/storage/0/holds"},
			{name: "on an eMMC", mutate: emuSub("{as: emmc, size: 16MiB, pieces: [{at: 0, from: 64KiB}]}",
				"{as: emmc, size: 16MiB, holds: {component: bios, firmware: fw, format: ffs}}"), is: platform.ErrMalformed,
				at: "/recipes/0/storage/2/holds"},
			{name: "a part the hardware lacks", mutate: emuHeld(emuSub("component: bios", "component: nic9")),
				is: platform.ErrReference, at: "/recipes/0/storage/1/holds/component"},
			{name: "a part the controller does not flash", mutate: emuHeld(emuSub("component: bios", "component: gpu1")),
				is: platform.ErrReference, at: "/recipes/0/storage/1/holds/component"},
			{name: "firmware the part lacks", mutate: emuHeld(emuSub("firmware: fw", "firmware: secret")),
				is: platform.ErrReference, at: "/recipes/0/storage/1/holds/firmware", leak: "secret"},
			{name: "another format", mutate: emuHeld(emuSub("format: ffs", "format: squash")), is: platform.ErrMalformed,
				at: "/recipes/0/storage/1/holds/format", leak: "squash"},
			{name: "a slot held twice", mutate: func(s string) string {
				return emuSub("{as: emmc, size: 16MiB", twice)(emuHeld()(s))
			}, is: platform.ErrMalformed, at: "/recipes/0/storage/2/holds"},
			{name: "with pieces", mutate: emuHeld(emuSub("size: 1MiB,", "size: 1MiB, pieces: [{at: 0}],")),
				is: platform.ErrMalformed, at: "/recipes/0/storage/1/pieces"},
			{name: "no index", mutate: emuHeld(emuSub("index: 2, ", "")), is: platform.ErrMalformed,
				at: "/recipes/0/storage/1/index"},
			{name: "a size no image fits", mutate: emuHeld(emuSub("size: 1MiB", "size: 8KiB")), is: platform.ErrMalformed,
				at: "/recipes/0/storage/1/size"},
		} {
			t.Run(row.name, func(t *testing.T) { emuRefused(t, row, "") })
		}
	})
}

func TestEmulationFor(t *testing.T) {
	e := &platform.Emulation{Recipes: []platform.Recipe{{Levels: []string{"a", "b"}}, {Levels: []string{"c"}}}}
	for level, want := range map[string]int{"a": 0, "b": 0, "c": 1} {
		if r, ok := e.For(level); !ok || r != &e.Recipes[want] {
			t.Errorf("For(%s) = %p, %v, want recipe %d", level, r, ok, want)
		}
	}
	if r, ok := e.For("d"); ok || r != nil {
		t.Errorf("For(d) = %p, %v, want none", r, ok)
	}
	all := &platform.Emulation{Recipes: []platform.Recipe{{}}}
	if r, ok := all.For("anything"); !ok || r != &all.Recipes[0] {
		t.Errorf("a recipe without levels = %p, %v, want it to hold for every level", r, ok)
	}
}
