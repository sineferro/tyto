// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
)

const countedEmulation = "platforms/counted/emulation/bmc.yaml"

// partsRig is the counted machine with an emulation file for its BMC that puts a sensor of a card's temperature, an EEPROM of
// the BMC's FRU device and a register file of a card's presence and the host's power on its buses; of the test roost with
// changes made, where any are given.
func partsRig(t *testing.T, size string, changes ...machines.Change) (*emuNode, *emulated.Controller) {
	t.Helper()
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) +
		"    i2c:\n" +
		"      - {bus: aspeed.i2c.bus.4, address: 0x4a, kind: sensor, signal: card1.temp0}\n" +
		"      - {bus: aspeed.i2c.bus.4, address: 0x50, kind: eeprom, size: " + size + ", fru: 0}\n" +
		"      - bus: aspeed.i2c.bus.5\n        address: 0x20\n        kind: cpld\n        registers:\n" +
		"          - {at: 0, reads: presence, of: card1}\n          - {at: 1, reads: power, of: host}\n"
	cfg := levelRig(t, "counted", append(changes, machines.Write(countedEmulation, file))...)
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	return e, e.n.bmc.(*emulatedBMC).c
}

// settles waits until what part answers is what want says of it, looking again each time the parts are set.
func settles(t *testing.T, what string, want func() bool) {
	t.Helper()
	failed := time.After(failsafe)
	for {
		_, again := partsFedNow()
		if want() {
			return
		}
		select {
		case <-again:
		case <-failed:
			t.Fatalf("%s never came", what)
		}
	}
}

// fedAfter has the machine of e carry out act and waits until the parts are set to the machine as it was after it.
func fedAfter(t *testing.T, e *emuNode, act machine.Act) {
	t.Helper()
	_, again := partsFedNow()
	m := e.n.Machine()
	m.Do(machine.Command{From: byOperator(), Act: act})
	after := m.View().Seq()
	failed := time.After(failsafe)
	for {
		select {
		case <-again:
		case <-failed:
			t.Fatal("the parts were never set to the machine after the act")
		}
		var seq uint64
		if seq, again = partsFedNow(); seq >= after {
			return
		}
	}
}

// warmth is a batch of the machine that leaves the FRU device as it was: the card's temperature, at c.
func warmth(c string) machine.Act { return machine.SetSignal{Quantity: "card1.temp0", Text: c} }

// readOf reads n bytes of d from the pointer, as the guest does, and nil where d refuses the transfer.
func readOf(d i2c.Device, pointer []byte, n int) []byte {
	if !d.Start(false) {
		return nil
	}
	for _, b := range pointer {
		d.Write(b)
	}
	d.Start(true)
	out := make([]byte, n)
	for i := range out {
		out[i] = d.Read()
	}
	return out
}

func byOperator() machine.Source { return machine.Source{Kind: machine.Operator} }

// hostOff turns the host off and lets the machine take as long as that does.
func hostOff(t *testing.T, e *emuNode) {
	t.Helper()
	off := machine.Command{From: byOperator(), Act: machine.Power{Computer: "host", Op: machine.Off}}
	if got := e.n.Machine().Do(off); got.Outcome != machine.Applied {
		t.Fatalf("the host was not turned off: %+v", got)
	}
	e.clk.Advance(time.Minute)
}

func TestEmulatedParts(t *testing.T) {
	t.Run("a sensor follows its signal in the part's scale, and not answering where the card has no power", func(t *testing.T) {
		e, c := partsRig(t, "4KiB")
		sensor := c.Parts()[0]
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.SetSignal{Quantity: "card1.temp0", Text: "55.5"}})
		settles(t, "55.5 C", func() bool { return string(readOf(sensor, []byte{0}, 2)) == "\x37\x80" })
		hostOff(t, e)
		settles(t, "a sensor that does not answer", func() bool { return readOf(sensor, []byte{0}, 2) == nil })
	})
	t.Run("the EEPROM holds the FRU device, as the controller's IPMI serves it, and follows it", func(t *testing.T) {
		e, c := partsRig(t, "4KiB")
		eeprom := c.Parts()[1]
		fruNow := func() []byte { return e.n.current().IPMITable(t.Context(), nil).Device(0) }
		holds := func() bool {
			want := fruNow()
			return want != nil && string(readOf(eeprom, []byte{0, 0}, len(want))) == string(want)
		}
		settles(t, "the FRU device", holds)
		before := fruNow()
		hostOff(t, e)
		settles(t, "the FRU device of a host that is off", func() bool { return string(fruNow()) != string(before) && holds() })
	})
	t.Run("a register file reads a card's presence and the host's power", func(t *testing.T) {
		e, c := partsRig(t, "4KiB")
		cpld := c.Parts()[2]
		reads := func() string { return string(readOf(cpld, []byte{0}, 2)) }
		settles(t, "a card that is there, and a host that is on", func() bool { return reads() == "\x01\x01" })
		hostOff(t, e)
		settles(t, "a host that is off", func() bool { return reads() == "\x01\x00" })
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: machine.FaultAbsent}})
		settles(t, "a card that is gone", func() bool { return reads() == "\x00\x00" })
	})
	t.Run("the EEPROM keeps what the firmware wrote across a batch that leaves the FRU device as it was", func(t *testing.T) {
		e, c := partsRig(t, "4KiB")
		eeprom := c.Parts()[1]
		settles(t, "the FRU device", func() bool { return readOf(eeprom, []byte{0, 0}, 1) != nil })
		if !eeprom.Start(false) || !eeprom.Write(0x0f) || !eeprom.Write(0xf0) || !eeprom.Write(0x5a) {
			t.Fatal("the EEPROM refused the firmware's write")
		}
		fedAfter(t, e, warmth("44"))
		if got := readOf(eeprom, []byte{0x0f, 0xf0}, 1); string(got) != "\x5a" {
			t.Errorf("after a batch that left the FRU device as it was, the byte the firmware wrote reads %x", got)
		}
	})
	t.Run("an EEPROM too small for its FRU device is never set, and said so once", func(t *testing.T) {
		e, c := partsRig(t, "128")
		log := e.n.cfg.Log.(*guardedBuffer)
		awaitLog(t, log, "cannot hold")
		fedAfter(t, e, warmth("44"))
		fedAfter(t, e, warmth("45"))
		if got := readOf(c.Parts()[1], []byte{0}, 1); got != nil {
			t.Errorf("the EEPROM answers with %x though it was given nothing", got)
		}
		if n := strings.Count(log.String(), "cannot hold"); n != 1 {
			t.Errorf("the log says %d times that the EEPROM cannot hold the device, want once", n)
		}
	})
	t.Run("an EEPROM whose FRU device outgrows it is left out, not left holding the old device", func(t *testing.T) {
		const l1 = "platforms/counted/controllers/bmc/L1.yaml"
		// The device is 256 bytes with the host on, and the one more byte of "off" takes its area past that.
		filled := []machines.Change{
			machines.Replace(l1, "custom: [{value: row A}]", "custom: [{value: "+strings.Repeat("r", 60)+"}]"),
			machines.Replace(l1, "custom: [{source: host.power}]",
				"custom: [{value: "+strings.Repeat("p", 27)+"}, {source: host.power}]"),
		}
		e, c := partsRig(t, "256", filled...)
		eeprom := c.Parts()[1]
		log := e.n.cfg.Log.(*guardedBuffer)
		settles(t, "the FRU device", func() bool { return readOf(eeprom, []byte{0}, 1) != nil })
		hostOff(t, e)
		awaitLog(t, log, "cannot hold")
		settles(t, "the EEPROM left out", func() bool { return readOf(eeprom, []byte{0}, 1) == nil })
	})
	t.Run("across a level move the parts follow the machine the node runs at the new level", func(t *testing.T) {
		e, c := partsRig(t, "4KiB", countedApart()...)
		sensor := c.Parts()[0]
		testkit.Must(t, e.n.level("b2"))
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: warmth("66")})
		settles(t, "66 C at the new level", func() bool { return string(readOf(sensor, []byte{0}, 2)) == "\x42\x00" })
	})
	t.Run("an EEPROM at a level whose set serves none of its FRU device is not there, said once, and back where it is",
		func(t *testing.T) {
			unserved := machines.Replace("platforms/counted/controllers/bmc/L2.yaml", "    - id: 0\n      chassis:",
				"    - id: 9\n      chassis:")
			e, c := partsRig(t, "4KiB", append(countedApart(), unserved)...)
			eeprom := c.Parts()[1]
			log := e.n.cfg.Log.(*guardedBuffer)
			settles(t, "the FRU device", func() bool { return readOf(eeprom, []byte{0, 0}, 1) != nil })
			testkit.Must(t, e.n.level("b2"))
			awaitLog(t, log, "not served at this level")
			fedAfter(t, e, warmth("44"))
			fedAfter(t, e, warmth("45"))
			if got := readOf(eeprom, []byte{0, 0}, 1); got != nil {
				t.Errorf("the EEPROM answers with %x at a level that serves no device of its id", got)
			}
			if n := strings.Count(log.String(), "not served at this level"); n != 1 {
				t.Errorf("the log says %d times that the device is not served, want once", n)
			}
			testkit.Must(t, e.n.level("b1"))
			settles(t, "the FRU device back at the first level", func() bool { return readOf(eeprom, []byte{0, 0}, 1) != nil })
		})
}

func TestVersionNumber(t *testing.T) {
	for _, c := range []struct {
		version string
		field   int
		want    byte
	}{{"1.2.3", 0, 1}, {"1.2.3", 2, 3}, {"1.2", 2, 0}, {"v1.2", 0, 0}, {"2.10-rc1", 1, 10}, {"256.1", 0, 0}, {"255.1", 0, 255},
		{"", 0, 0}, {"1..3", 1, 0}, {"0x10", 0, 0}} {
		if got := versionNumber(c.version, c.field); got != c.want {
			t.Errorf("versionNumber(%q, %d) = %d, want %d", c.version, c.field, got, c.want)
		}
	}
}

type fakeView map[machine.Key]machine.Value

func (fakeView) Now() time.Time { return time.Time{} }
func (fakeView) Seq() uint64    { return 0 }
func (v fakeView) Value(k machine.Key) (machine.Value, bool) {
	x, ok := v[k]
	return x, ok
}

func TestRegisterOf(t *testing.T) {
	valid := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	version := platform.RecipeRegister{Reads: platform.ReadsVersion, Of: "bmc", Firmware: "image", Field: 1}
	for _, c := range []struct {
		name string
		reg  platform.RecipeRegister
		view fakeView
		want byte
	}{
		{"a version is the active slot's", version, fakeView{machine.Slot("bmc", "image", machine.Active): valid("1.7.3")}, 7},
		{"a version of another slot is not", version, fakeView{machine.Slot("bmc", "image", machine.Pending): valid("1.7.3")}, 0},
		{"a version that cannot be read is 0", version, fakeView{machine.Slot("bmc", "image", machine.Active): {
			Text: "1.7.3", Validity: machine.Unpowered}}, 0},
		{"presence of a dark part is 0", platform.RecipeRegister{Reads: platform.ReadsPresence, Of: "card1"},
			fakeView{machine.Faulted("card1", machine.FaultDark): valid("")}, 0},
		{"presence of a part nothing is said of is 1", platform.RecipeRegister{Reads: platform.ReadsPresence, Of: "card1"},
			fakeView{}, 1},
		{"power of a part that is turning off is 1", platform.RecipeRegister{Reads: platform.ReadsPower, Of: "host"},
			fakeView{machine.Region("host", machine.PowerRegion): valid(machine.PoweringOff)}, 1},
		{"power of a part that is off is 0", platform.RecipeRegister{Reads: platform.ReadsPower, Of: "host"},
			fakeView{machine.Region("host", machine.PowerRegion): valid("off")}, 0},
	} {
		if got := registerOf(c.reg, c.view); got != c.want {
			t.Errorf("%s: read %d, want %d", c.name, got, c.want)
		}
	}
}

func TestEmulatedClockChip(t *testing.T) {
	t.Run("a node's clock chip", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		img := filepath.Join(t.TempDir(), "image")
		testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
		sum := sha256.Sum256(emutest.Image())
		file := emutest.Recipe(hex.EncodeToString(sum[:])) +
			"    i2c:\n      - {bus: aspeed.i2c.bus.6, address: 0x6f, kind: clock, chip: nct3018y}\n"
		cfg := levelRig(t, "counted", machines.Write(countedEmulation, file))
		cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
		cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
		e, f := emuUp(t, cfg, p)
		chip := e.n.bmc.(*emulatedBMC).c.Parts()[0]
		// shows is the chip's seconds, minutes, hours, day, month and year against what they are to be.
		shows := func(when string, want time.Time) {
			t.Helper()
			got := readOf(chip, []byte{0}, 10)
			want = want.UTC()
			b := func(n int) byte { return byte(n/10<<4 | n%10) }
			time := []byte{b(want.Second()), 0, b(want.Minute()), 0, b(want.Hour()), 0, byte(want.Weekday()), b(want.Day()),
				b(int(want.Month())), b(want.Year() % 100)}
			if string(got) != string(time) {
				t.Errorf("%s the chip reads %x, want %x", when, got, time)
			}
		}
		shows("at the start", e.n.clk.Now())
		set := e.n.clk.Now().Add(40*24*time.Hour + time.Hour).UTC().Truncate(time.Second)
		bcd := func(n int) byte { return byte(n/10<<4 | n%10) }
		for _, w := range [][]byte{{0, bcd(set.Second())}, {2, bcd(set.Minute())}, {4, bcd(set.Hour())},
			{6, byte(set.Weekday()), bcd(set.Day()), bcd(int(set.Month())), bcd(set.Year() % 100)}} {
			chip.Start(false)
			for _, x := range w {
				chip.Write(x)
			}
			chip.(*i2c.Clock).Stop()
		}
		by := set.Sub(e.n.clk.Now()).Round(time.Second)
		if got := e.n.bmc.(*emulatedBMC).date(); !got.Equal(set) {
			t.Fatalf("the controller's time is %v, want %v", got, set)
		}
		e.clk.Advance(time.Minute)
		shows("a minute after the set", e.n.clk.Now().Add(by))
		operated(t, e.n, "ac-loss", feedA)
		gone(t, f)
		e.clk.Advance(time.Minute)
		operated(t, e.n, "ac-restore", feedA)
		e.run(t)
		shows("after an AC loss", e.n.clk.Now().Add(by))
	})
}

// pmbusRig is the counted machine with an emulation file for its BMC that puts a PMBus part of the card's on a multiplexer
// of bus 1, a signal of the card's for each reading.
func pmbusRig(t *testing.T) (*emuNode, i2c.Device) {
	t.Helper()
	signals := ""
	for _, r := range []string{"vin", "vout", "iout", "pin", "temp"} {
		signals += "  card1." + r + "0: {from: \"noise(12.0, 0.0)\"}\n"
	}
	p := qemutest.NewProgram(t)
	img := filepath.Join(t.TempDir(), "image")
	testkit.Must(t, os.WriteFile(img, emutest.Image(), 0o600))
	sum := sha256.Sum256(emutest.Image())
	file := emutest.Recipe(hex.EncodeToString(sum[:])) + "    i2c:\n" +
		"      - {bus: aspeed.i2c.bus.1, mux: {address: 0x70, channel: 0}, address: 0x22, kind: pmbus,\n" +
		"         chip: mp5990, of: card1,\n" +
		"         signals: {vin: card1.vin0, vout: card1.vout0, iout: card1.iout0, pin: card1.pin0, temp: card1.temp0}}\n"
	cfg := levelRig(t, "counted",
		machines.Replace("platforms/counted/hardware.yaml", "signals:\n", "signals:\n"+strings.Replace(signals,
			"  card1.temp0: {from: \"noise(12.0, 0.0)\"}\n", "", 1)),
		machines.Write(countedEmulation, file))
	cfg.Emulate = &EmulatedBMC{QEMU: p.Path, Directory: filepath.Join(p.Root, "emu"), Image: img}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	e, _ := emuUp(t, cfg, p)
	return e, e.n.bmc.(*emulatedBMC).c.Parts()[0]
}

// word reads a register of two bytes, and false where the part refused its address or the command.
func word(d i2c.Device, cmd byte) (uint16, bool) {
	ok := d.Start(false) && d.Write(cmd) && d.Start(true)
	var v uint16
	if ok {
		v = uint16(d.Read())
		v |= uint16(d.Read()) << 8
	}
	if s, stops := d.(interface{ Stop() }); stops {
		s.Stop()
	}
	return v, ok
}

func TestEmulatedPowerParts(t *testing.T) {
	t.Run("T-EMUC-121", func(t *testing.T) {
		e, part := pmbusRig(t)
		shows := func(what string, cmd byte, want uint16) {
			t.Helper()
			settles(t, what, func() bool { v, ok := word(part, cmd); return ok && v == want })
		}
		set := func(q, v string) {
			e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.SetSignal{Quantity: q, Text: v}})
		}
		// 32 counts a volt, 16 an ampere, 1 a watt and a degree.
		set("card1.vin0", "12.5")
		set("card1.vout0", "11")
		set("card1.iout0", "3")
		set("card1.pin0", "37")
		set("card1.temp0", "55")
		for cmd, want := range map[byte]uint16{0x88: 400, 0x8b: 352, 0x8c: 48, 0x97: 37, 0x8d: 55} {
			shows("the reading of "+strconv.Itoa(int(cmd)), cmd, want)
		}
		shows("a status with power on", 0x79, 0)
		set("card1.temp0", "170")
		settles(t, "a temperature past the default limits", func() bool { v, ok := word(part, 0x79); return ok && v == 4 })
		hostOff(t, e)
		settles(t, "OFF and POWER_GOOD# of a card with no power", func() bool {
			v, ok := word(part, 0x79)
			return ok && v&(1<<11|1<<6) == 1<<11|1<<6
		})
		if _, ok := word(part, 0x88); ok {
			t.Error("a reading of a part with no power was answered")
		}
		e.n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Fault{Target: "card1", Name: machine.FaultAbsent}})
		settles(t, "a part that refuses its address once its card is gone", func() bool { _, ok := word(part, 0x79); return !ok })
		e.n.Machine().Do(machine.Command{From: byOperator(),
			Act: machine.Fault{Target: "card1", Name: machine.FaultAbsent, Clear: true}})
		settles(t, "the part back with its card", func() bool { _, ok := word(part, 0x79); return ok })
		if powerOf(platform.RecipeI2C{Of: "card1"}, fakeView{machine.Faulted("card1", machine.FaultDark): {
			Validity: machine.Valid}}).Present {
			t.Error("the part of a dark card is there")
		}
	})
}
