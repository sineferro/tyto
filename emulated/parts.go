// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated/cpld"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/internal/qemu"
)

const (
	// redialEvery is how long a part waits before it connects again, whatever made it let go: the emulator's socket is not yet
	// there, or it cut the connection off. It is the bound on how often a part meets an emulator that accepts and closes.
	redialEvery = 100 * time.Millisecond
	maxSocket   = unixsocket.MaxPath
)

// Part is a part of the board: where it sits and what it reads, as the recipe says, and what answers there.
type Part struct {
	platform.RecipeI2C
	Device i2c.Device
}

// newParts are the parts of r, each as its kind says, in the order of the recipe, and then the reset address of each
// configuration port, which answers three up from it. A sensor, an EEPROM and a power
// part are silent until the board says what they hold. A clock chip tells what now says and gives set what the firmware writes
// to it. A firmware device says to log what it drops; a configuration port calls reconfigured each time its CPLD configures
// itself.
func newParts(r *platform.Recipe, now func() time.Time, set func(time.Time), log func(string),
	reconfigured func()) ([]Part, error) {
	var out []Part
	for _, x := range r.I2C {
		var d i2c.Device
		switch x.Kind {
		case platform.PartSensor:
			s := i2c.NewSensor()
			s.SetSilent(true)
			d = s
		case platform.PartEEPROM:
			e, ok := i2c.NewEEPROM(int(x.Size))
			if !ok {
				return nil, ErrSettings
			}
			e.SetSilent(true)
			d = e
		case platform.PartCPLD:
			d = i2c.NewRegisters()
		case platform.PartClock:
			chip, ok := i2c.NewClock(x.Chip, now, set)
			if !ok {
				return nil, ErrSettings
			}
			d = chip
		case platform.PartPMBus:
			p, ok := i2c.NewPMBus(x.Chip, x.Shunt, byte(x.Address)) //nolint:gosec // 7 bits
			if !ok {
				return nil, ErrSettings
			}
			p.SetSilent(true)
			d = p
		case platform.PartPLDM:
			uuid, err := hex.DecodeString(strings.ReplaceAll(x.UUID, "-", ""))
			if err != nil || len(uuid) != 16 {
				return nil, ErrSettings
			}
			address, to := uint8(x.Address), uint8(x.Controller) //nolint:gosec // 0x08 to 0x77, as the file is checked
			d = endpoint.New(endpoint.Config{Address: address, Controller: to, IANA: x.IANA, UUID: [16]byte(uuid),
				Component: x.Component, Log: log})
		case platform.PartCPLDConfig:
			c, ok := cpld.New(x.Chip, reconfigured)
			if !ok {
				return nil, ErrSettings
			}
			d = c
		default:
			return nil, ErrSettings
		}
		out = append(out, Part{x, d})
	}
	for _, p := range out {
		if c, ok := p.Device.(*cpld.Port); ok {
			p.Address += 3
			out = append(out, Part{p.RecipeI2C, c.Reset()})
		}
	}
	return out, nil
}

// busPath is the bus part x is on, by the name the emulator has it: the channel of its multiplexer where it is behind one,
// which holds where the board gives the multiplexer no name of its own.
func busPath(x Part) string {
	if x.Mux == nil || x.Mux.Channel == nil {
		return x.Bus
	}
	return fmt.Sprintf("%s/pca954x[%x]/i2c.%d", x.Bus, x.Mux.Address, *x.Mux.Channel)
}

// socketPath is where the emulator listens for part i.
func socketPath(dir string, i int) string { return filepath.Join(dir, "i2c"+strconv.Itoa(i)+".sock") }

// controllerPath is where the emulator listens for what part i writes as a controller of its bus.
func controllerPath(dir string, i int) string {
	return filepath.Join(dir, "i2c"+strconv.Itoa(i)+"c.sock")
}

// partArgs are the emulator's arguments for the parts, and for the firmware's SSIF, host, where it has one: for each part, a
// socket it listens at in dir and a device on its bus that is played over it, and for a firmware device a second of both, by
// which it writes to the controller.
func partArgs(parts []Part, host *platform.RecipeSSIF, dir string) ([]string, error) {
	var args []string
	for i, x := range parts {
		path := socketPath(dir, i)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		id := "i2c" + strconv.Itoa(i)
		args = append(args, "-chardev", "socket,id="+id+",path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", fmt.Sprintf("i2c-extern,chardev=%s,bus=%s,address=0x%02x", id, busPath(x), x.Address))
		if x.Kind != platform.PartPLDM {
			continue
		}
		path = controllerPath(dir, i)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		args = append(args, "-chardev", "socket,id="+id+"c,path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", "i2c-extern-controller,chardev="+id+"c,bus="+x.Bus)
	}
	if host != nil {
		path := filepath.Join(dir, ssifSocket)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		args = append(args, "-chardev", "socket,id=ssif,path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", "i2c-extern-controller,chardev=ssif,bus="+host.Bus)
	}
	return args, nil
}

// Reconfigured receives after the firmware has had a CPLD configure itself again.
func (c *Controller) Reconfigured() <-chan struct{} { return c.reconfigured }

// Parts are the controller's parts. What they answer is what was last set on them: they are safe to set from any goroutine,
// and never wait on the controller.
func (c *Controller) Parts() []Part { return c.parts }

// keepParts has each part connect to the emulator of r and answer it until r ends.
func (c *Controller) keepParts(r *run) {
	for i, p := range c.parts {
		c.goroutine(r, func() {
			c.keep(r, socketPath(c.cfg.Directory, i), func(conn net.Conn) { _ = i2c.Serve(conn, p.Device) })
		})
		if d, ok := p.Device.(*endpoint.Endpoint); ok {
			c.goroutine(r, func() { c.speak(r, d, uint8(p.Controller), i) }) //nolint:gosec // as checked
		}
	}
}

// keep connects to the socket at path and serves the connection until it ends, and again after a pause, until r ends. The
// emulator listens, takes one connection at a time, and cuts a part's connection off that answers late, to which the part's
// own answer then goes nowhere.
func (c *Controller) keep(r *run, path string, serve func(net.Conn)) {
	for r.ctx.Err() == nil {
		if conn, err := new(net.Dialer).DialContext(r.ctx, "unix", path); err == nil {
			release := context.AfterFunc(r.ctx, func() { conn.Close() })
			serve(conn)
			release()
			conn.Close()
		}
		_ = clock.Wait(r.ctx, c.cfg.Clock, redialEvery)
	}
}

// speak runs d, the firmware device that part i is, until r ends, writing what it says to the controller at to.
func (c *Controller) speak(r *run, d *endpoint.Endpoint, to uint8, i int) {
	w := &endpoint.Wire{Clock: c.cfg.Clock, To: to,
		Dial: func(ctx context.Context) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", controllerPath(c.cfg.Directory, i))
		}}
	defer w.Close()
	d.Run(r.ctx, c.cfg.Clock, w.Send)
}
