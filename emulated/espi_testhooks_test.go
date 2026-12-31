// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/devices/espi"
	"github.com/sineferro/libhootl/qemu/devices/espi/espitest"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// How long the chipset holds a reset, and how long what the host asks or writes waits for the wires.
const (
	resetHold   = 10 * time.Millisecond
	settleBound = 2 * time.Second
)

func TestESPI(t *testing.T) {
	wired := func() *platform.Recipe {
		rec := recipe(30 * time.Minute)
		rec.ESPI = &platform.RecipeESPI{}
		return rec
	}
	onBus := func(args []string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "espi") })
	}
	t.Run("T-EMUC-203", func(t *testing.T) {
		const size = 16 * kib
		// flashed is a controller whose firmware reaches the chipset's flash over b, and the place of its file.
		flashed := func(t *testing.T, r *rig) (*Controller, chan struct{}, string) {
			t.Helper()
			rec := wired()
			rec.ESPI.Flash = &platform.RecipeESPIFlash{Size: size,
				Holds: platform.RecipeHolds{Component: "bios", Firmware: "fw", Format: formatFFS}}
			cfg, rebuilt := r.config(rec), make(chan struct{}, 4)
			cfg.onRebuilt = func() { rebuilt <- struct{}{} }
			cfg.Version = func(string, string) string { return "2.4.1" }
			return r.openWith(cfg), rebuilt, filepath.Join(r.dir, "chipset.img")
		}
		read := func(t *testing.T, c *Controller, version string, valid, rewritten bool) {
			t.Helper()
			want := HeldImage{Component: "bios", Firmware: "fw", Version: version, Valid: valid, Rewritten: rewritten}
			if got := c.ReadHeld(every); len(got) != 1 || got[0] != want {
				t.Errorf("ReadHeld = %+v, want %+v", got, want)
			}
		}
		packet := func(cycle byte, length int, at uint16, data ...byte) []byte {
			return append([]byte{cycle, byte(length >> 8), byte(length), 0, 0, byte(at >> 8), byte(at)}, data...)
		}
		t.Run("the firmware reads the version the machine has, and what it writes is what is read of it", func(t *testing.T) {
			r := newRig(t)
			c, _, path := flashed(t, r)
			b := espitest.NewBus(7)
			b.Listen(t, filepath.Join(r.dir, "espi.sock"))
			f := r.running(c)
			if slices.ContainsFunc(f.Args, func(a string) bool { return strings.Contains(a, "chipset") }) {
				t.Errorf("the emulator is given the flash as its own: %q", f.Args)
			}
			b.Await(t, "the flash channel", func() bool { return b.Register(0x40)&1 != 0 })
			read(t, c, "2.4.1", true, false)
			held := readFile(t, path)
			if got := b.Access(t, packet(0, 0, 4096)); len(held) != size || !bytes.Equal(got[3:], held[4096:8192]) {
				t.Errorf("the firmware reads %d bytes that are not those of the flash of %d", len(got)-3, len(held))
			}
			for at := range uint16(size / 4096) {
				b.Access(t, packet(2, 1, at*4096))
			}
			read(t, c, "", false, true)
			next := filepath.Join(t.TempDir(), "next")
			if err := os.WriteFile(next, bytes.Repeat([]byte{0xff}, heldSize), 0o600); err != nil {
				t.Fatal(err)
			}
			writeImage(t, next, "3.0")
			for at, image := 0, readFile(t, next); at < size; at += 256 {
				b.Access(t, packet(1, 256, uint16(at), image[at:at+256]...)) //nolint:gosec // within the flash
			}
			read(t, c, "3.0", true, true)
			if got := b.Access(t, packet(0, 1, size)); got[0] != 0x0c {
				t.Errorf("a read after the end is completed by % x", got)
			}
		})
		t.Run("it is the part's: a reset to factory, another controller and another opening leave it", func(t *testing.T) {
			r := newRig(t)
			c, rebuilt, path := flashed(t, r)
			writeImage(t, path, "3.0")
			before := readFile(t, path)
			for what, order := range map[string]func(){
				"a reset to factory": func() { c.Factory() },
				"another controller": c.Renew,
			} {
				order()
				await.Within(t, rebuilt, "the storage built again")
				if !bytes.Equal(readFile(t, path), before) {
					t.Errorf("%s changed the chipset's flash", what)
				}
			}
			cfg := c.cfg
			c.Close()
			if err := c.rom.Close(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("the chipset's flash was left open: %v", err)
			}
			read(t, r.openWith(cfg), "3.0", true, true)
		})
		t.Run("an emulator without the bus has nothing of it read", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{NoType: "espi-extern"})
			c, _, path := flashed(t, r)
			if _, err := os.Stat(path); !os.IsNotExist(err) || c.ReadHeld(every) != nil {
				t.Errorf("a flash is there (%v), or is read", err)
			}
		})
	})
	t.Run("T-EMUC-196", func(t *testing.T) {
		t.Run("the emulator is given the bus, and each run of it is played the computer as it is", func(t *testing.T) {
			r := newRig(t)
			c := r.open(wired())
			b := espitest.NewBus(7)
			b.Listen(t, filepath.Join(r.dir, "espi.sock"))
			c.SetComputer(espi.Computer{Power: espi.On})
			f := r.running(c)
			want := []string{"-chardev", "socket,id=espi,path=" + r.dir + "/espi.sock,server=on,wait=off", "-device",
				"espi-extern,chardev=espi,target=/machine/soc/espi"}
			if i := slices.Index(f.Args, want[1]); i < 1 || !slices.Equal(f.Args[i-1:i+3], want) {
				t.Errorf("args %q", f.Args)
			}
			b.Await(t, "a computer that runs", b.Up)
			c.Stop()
			<-f.Gone
			c.SetComputer(espi.Computer{})
			r.start(c)
			b.Await(t, "a computer that is off", func() bool { return b.Hellos() == 2 && !b.Up() })
			c.Close()
			if _, err := os.Stat(filepath.Join(r.dir, "espi.sock")); !os.IsNotExist(err) {
				t.Errorf("the bus's socket is left behind: %v", err)
			}
			if !c.OnESPI() || onBus([]string{r.log.String()}) {
				t.Errorf("on the bus: %v, and the log says %q", c.OnESPI(), r.log.String())
			}
		})
		t.Run("the firmware is told the temperature and the time that the chipset is given, else none and the controller's",
			func(t *testing.T) {
				at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
				for _, x := range []struct {
					chipset Chipset
					celsius byte
					now     time.Time
				}{
					{Chipset{func() (int, bool) { return 41, true }, func() time.Time { return at }}, 41, at},
					{Chipset{}, 0xff, epoch},
				} {
					r := newRig(t)
					cfg := r.config(wired())
					cfg.Chipset = x.chipset
					c := r.openWith(cfg)
					b := espitest.NewBus(7)
					b.Listen(t, filepath.Join(r.dir, "espi.sock"))
					c.SetComputer(espi.Computer{Power: espi.On})
					r.running(c)
					b.Await(t, "a computer that runs", b.Up)
					for _, command := range []byte{1, 2, 9} { // the temperature, the clock, and what no chipset knows
						b.Send(t, []byte{0x21, 0, 4, 0x02, command, 1, 0x0f})
					}
					b.Await(t, "both answers", func() bool { return len(b.Answers()) == 2 })
					bcd := func(n int) byte { return byte(n/10<<4 | n%10) } //nolint:gosec // two digits
					clock := []byte{bcd(x.now.Second()), bcd(x.now.Minute()), bcd(x.now.Hour())}
					if got := b.Answers(); got[0][len(got[0])-1] != x.celsius || !bytes.Contains(got[1], clock) {
						t.Errorf("answered % x, want %#x and % x", got, x.celsius, clock)
					}
					if got := c.ESPIReadied(); !slices.Contains(got, "OOB messages") {
						t.Errorf("the firmware was ready for %q", got)
					}
					r.log.Await(t, "the firmware asked the chipset over eSPI for what it does not know: it gets no answer\n")
				}
			})
		t.Run("an emulator that breaks the bus's protocol is connected to anew, and the log says so once", func(t *testing.T) {
			r := newRig(t)
			c := r.open(wired())
			b := espitest.NewBus(7)
			b.Listen(t, filepath.Join(r.dir, "espi.sock"))
			r.running(c)
			for i := range 2 {
				b.Await(t, "the host", func() bool { return b.Hellos() == i+1 })
				b.Raw('Z', []byte{0})
				r.clk.AwaitArms(t, redialEvery, i+1)
				r.clk.Advance(redialEvery)
			}
			b.Await(t, "the host again", func() bool { return b.Hellos() == 3 })
			if log := r.log.String(); strings.Count(log, "broke the protocol of the eSPI bus: it is connected to anew\n") != 1 {
				t.Errorf("the log says %q", log)
			}
		})
		t.Run("an emulator without the device runs the firmware without, and says so", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{NoType: "espi-extern"})
			c := r.open(wired())
			if f := r.running(c); onBus(f.Args) || c.OnESPI() {
				t.Errorf("args %q", f.Args)
			}
			if log := r.log.String(); strings.Count(log, "has no espi-extern device") != 1 {
				t.Errorf("the log says %q", log)
			}
			c.SettleComputer(t.Context())
		})
		t.Run("an emulator that does not say whether it has the device is given the bus", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{MuteType: "espi-extern"})
			late := make(chan struct{})
			go func() {
				defer close(late)
				r.clk.AwaitArms(t, espiListed, 1)
				r.clk.Advance(espiListed)
			}()
			c := r.open(wired())
			<-late
			if f := r.running(c); !onBus(f.Args) || !c.OnESPI() {
				t.Errorf("args %q", f.Args)
			}
			if log := r.log.String(); strings.Count(log, "did not say whether it has the espi-extern device") != 1 ||
				strings.Contains(log, "has no espi-extern device") {
				t.Errorf("the log says %q", log)
			}
		})
		t.Run("a host in its reset has written no POST code", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
			rec := wired()
			rec.PostCodes = true
			c := r.open(rec)
			b := espitest.NewBus(7)
			b.Listen(t, filepath.Join(r.dir, "espi.sock"))
			c.SetComputer(espi.Computer{Power: espi.On})
			f := r.running(c)
			b.Await(t, "a computer that runs", b.Up)
			c.SettleComputer(t.Context())
			held, waits := r.clk.Armed(resetHold), r.clk.Armed(settleBound)
			c.SetComputer(espi.Computer{Power: espi.On, Resets: 1})
			c.Post(Posted{Begins: true, Codes: []byte{1}})
			r.clk.AwaitArms(t, resetHold, held+1)
			r.clk.AwaitArms(t, settleBound, waits+1)
			r.wroteNoMore(f)
			r.clk.Advance(resetHold)
			r.wrote(f, 1)
			if !b.Up() {
				t.Errorf("the code came with the wires at %v", b.Wires())
			}
		})
		t.Run("a bus whose emulator says nothing holds the codes once", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{Snoops: true})
			rec := wired()
			rec.PostCodes = true
			c := r.open(rec)
			b := espitest.NewBus(7)
			b.Mute()
			b.Listen(t, filepath.Join(r.dir, "espi.sock"))
			c.SetComputer(espi.Computer{Power: espi.On})
			f := r.running(c)
			b.Await(t, "the host's hello", func() bool { return b.Hellos() == 1 })
			waits := r.clk.Armed(settleBound)
			c.Post(Posted{Begins: true, Codes: []byte{1, 2, 3, 4}})
			r.clk.AwaitArms(t, settleBound, waits+1)
			r.wroteNoMore(f)
			r.clk.Advance(settleBound)
			r.wrote(f, 1, 2, 3, 4)
			if n := r.clk.Armed(settleBound) - waits; n != 1 {
				t.Errorf("%d waits for the wires, want one", n)
			}
		})
		t.Run("a recipe without the bus gives none", func(t *testing.T) {
			r := newRig(t)
			c := r.open(recipe(30 * time.Minute))
			if f := r.running(c); onBus(f.Args) || c.OnESPI() || onBus([]string{r.log.String()}) {
				t.Errorf("args %q, log %q", f.Args, r.log.String())
			}
		})
	})
}
