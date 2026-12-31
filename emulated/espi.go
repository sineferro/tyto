// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/qemu/devices/espi"
	"github.com/sineferro/roost/platform"
)

const (
	espiSocket = "espi.sock"
	// espiPath is the eSPI controller of the emulated SoC, and espiDevice the emulator's device that hands its host's end on.
	espiPath   = "/machine/soc/espi"
	espiDevice = "espi-extern"
	// espiListed bounds how long the emulator takes to say whether it has the device.
	espiListed = 10 * time.Second
)

// Chipset is what the host's chipset tells a firmware that asks it over eSPI: its temperature in whole degrees, false for no
// reading, and the computer's clock. Each is called from goroutines that Close waits for, and must not wait for the
// controller. One left nil has no reading, and the controller's own clock.
type Chipset struct {
	Temperature func() (int, bool)
	Now         func() time.Time
}

// findESPI has an emulator without the device run the firmware as it is, with nothing on its bus. One that does not say so
// in time is taken to have it: if it has not, its start fails and says so, where a bus left out would be so for good.
func (c *Controller) findESPI() {
	list, told := lists(c.cfg.Clock, c.cfg.QEMU, []string{"-device", espiDevice + ",help"}, !c.cfg.NoSandbox, espiListed)
	if !told {
		c.logLine("the emulator did not say whether it has the " + espiDevice + " device: it is taken to have it")
		return
	}
	if !strings.Contains(list, espiDevice+" options:") {
		c.logLine("the emulator has no " + espiDevice + " device: nothing is on the firmware's eSPI bus")
		without := *c.cfg.Recipe
		without.ESPI = nil
		c.cfg.Recipe = &without
	}
}

// lineHandler hands on the message of each record as one line, as the controller's log has lines alone.
type lineHandler func(string)

func (h lineHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h lineHandler) Handle(_ context.Context, r slog.Record) error {
	h(r.Message)
	return nil
}
func (h lineHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h lineHandler) WithGroup(string) slog.Handler      { return h }

// joinESPI makes the chipset's end of the bus, with its flash, whose file is built by then.
func (c *Controller) joinESPI() error {
	if c.cfg.Recipe.ESPI == nil {
		return nil
	}
	of := c.cfg.Chipset
	if of.Temperature == nil {
		of.Temperature = func() (int, bool) { return 0, false }
	}
	if of.Now == nil {
		of.Now = c.cfg.Clock.Now
	}
	cfg := espi.Config{Clock: c.cfg.Clock, Temperature: of.Temperature, Now: of.Now, Log: slog.New(lineHandler(c.logLine))}
	if f := c.cfg.Recipe.ESPI.Flash; f != nil {
		file, err := os.OpenFile(filepath.Join(c.cfg.Directory, chipsetName), os.O_RDWR, 0)
		if err != nil {
			return ErrDirectory
		}
		c.rom, cfg.Flash = file, &espi.Flash{Chip: file, Size: int64(f.Size)}
	}
	c.chips = espi.New(cfg)
	return nil
}

// closeROM closes the file of the chipset's flash, once nothing plays the chipset.
func (c *Controller) closeROM() {
	if c.rom != nil {
		c.rom.Close()
	}
}

// espiArgs are the emulator's arguments for the eSPI bus: a socket it listens at in dir, and the device that hands the host's
// end of the bus to who connects there.
func espiArgs(r *platform.Recipe, dir string) ([]string, error) {
	if r.ESPI == nil {
		return nil, nil
	}
	path := filepath.Join(dir, espiSocket)
	if len(path) > maxSocket {
		return nil, ErrSocketPath
	}
	return []string{"-chardev", "socket,id=espi,path=" + child.Quote(path) + ",server=on,wait=off",
		"-device", espiDevice + ",chardev=espi,target=" + espiPath}, nil
}

// keepESPI plays the chipset to the emulator of r until r ends.
func (c *Controller) keepESPI(r *run) {
	if c.chips == nil {
		return
	}
	c.goroutine(r, func() {
		c.keep(r, filepath.Join(c.cfg.Directory, espiSocket), func(conn net.Conn) { c.tellESPI(c.chips.Serve(conn)) })
	})
}

// tellESPI logs each way in which the emulator can fail the bus once, as it is connected to again and again.
func (c *Controller) tellESPI(err error) {
	for i, x := range []struct {
		is   error
		says string
	}{
		{espi.ErrFrame, "the emulator broke the protocol of the eSPI bus: it is connected to anew"},
		{espi.ErrVersion, "the emulator speaks another version of the eSPI bus's protocol: " +
			"nothing is on the firmware's eSPI bus"},
	} {
		if errors.Is(err, x.is) && !c.espiTold[i] {
			c.espiTold[i] = true
			c.logLine(x.says)
		}
	}
}

// OnESPI says whether the controller has the host's chipset on its eSPI bus.
func (c *Controller) OnESPI() bool { return c.chips != nil }

// ESPIReadied is the channels of the eSPI bus that the firmware was ready for at some time.
func (c *Controller) ESPIReadied() []string {
	if c.chips == nil {
		return nil
	}
	return c.chips.Readied()
}

// SetComputer gives the wires of the eSPI bus, where there is one, the computer as it is now. It never waits.
func (c *Controller) SetComputer(now espi.Computer) {
	if c.chips != nil {
		c.chips.Set(now)
	}
}

// SettleComputer returns once the firmware's eSPI bus shows the computer as it was last set, at once where nothing plays it,
// and after a bound in any case.
func (c *Controller) SettleComputer(ctx context.Context) {
	if c.chips != nil {
		c.chips.Settle(ctx)
	}
}
