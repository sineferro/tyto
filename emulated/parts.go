// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/emulated/i2c"
	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/platform"
)

const (
	// redialEvery is how long a part waits before it connects again, whatever made it let go: the emulator's socket is not yet
	// there, or it cut the connection off. It is the bound on how often a part meets an emulator that accepts and closes.
	redialEvery = 100 * time.Millisecond
	// maxSocket is the longest path a unix socket has on this system, its end not counted.
	maxSocket = len(syscall.RawSockaddrUnix{}.Path) - 1
)

// newParts are the parts of r, each as its kind says, in the order of the recipe. A clock chip tells what now says and gives
// set what the firmware writes to it. A firmware device says to log what it drops; a configuration port calls reconfigured
// each time its CPLD configures itself.
func newParts(r *platform.Recipe, now func() time.Time, set func(time.Time), log func(string),
	reconfigured func()) ([]i2c.Device, error) {
	var out []i2c.Device
	for _, x := range r.I2C {
		switch x.Kind {
		case platform.PartSensor:
			out = append(out, i2c.NewSensor())
		case platform.PartEEPROM:
			e, ok := i2c.NewEEPROM(int(x.Size))
			if !ok {
				return nil, ErrSettings
			}
			out = append(out, e)
		case platform.PartCPLD:
			out = append(out, i2c.NewCPLD())
		case platform.PartClock:
			out = append(out, i2c.NewClock(now, set))
		case platform.PartPMBus:
			p, ok := i2c.NewPMBus(x.Chip, x.Shunt, byte(x.Address)) //nolint:gosec // 7 bits
			if !ok {
				return nil, ErrSettings
			}
			out = append(out, p)
		case platform.PartPLDM:
			uuid, err := hex.DecodeString(strings.ReplaceAll(x.UUID, "-", ""))
			if err != nil || len(uuid) != 16 {
				return nil, ErrSettings
			}
			address, to := uint8(x.Address), uint8(x.Controller) //nolint:gosec // 0x08 to 0x77, as the file is checked
			out = append(out, endpoint.New(endpoint.Config{Address: address, Controller: to, IANA: x.IANA, UUID: [16]byte(uuid),
				Component: x.Component, Log: log}))
		case platform.PartCPLDConfig:
			c, ok := i2c.NewCPLDConfig(x.Chip, reconfigured)
			if !ok {
				return nil, ErrSettings
			}
			out = append(out, c)
		default:
			return nil, ErrSettings
		}
	}
	// The reset addresses follow the recipe's parts, whose places the node knows them by.
	for i := range r.I2C {
		if c, ok := out[i].(*i2c.CPLDConfig); ok {
			out = append(out, c.Reset())
		}
	}
	return out, nil
}

// busPath is the bus part x is on, by the name the emulator has it: the channel of its multiplexer where it is behind one,
// which holds where the board gives the multiplexer no name of its own.
func busPath(x platform.RecipeI2C) string {
	if x.Mux == nil || x.Mux.Channel == nil {
		return x.Bus
	}
	return fmt.Sprintf("%s/pca954x[%x]/i2c.%d", x.Bus, x.Mux.Address, *x.Mux.Channel)
}

// wired is where each of the parts of r sits: those of the recipe, then the reset address of each configuration port, in
// the order newParts gives them.
func wired(r *platform.Recipe) []platform.RecipeI2C {
	out := slices.Clone(r.I2C)
	for _, x := range r.I2C {
		if x.Kind == platform.PartCPLDConfig {
			x.Address += 3
			out = append(out, x)
		}
	}
	return out
}

// socketPath is where the emulator listens for part i.
func socketPath(dir string, i int) string { return filepath.Join(dir, "i2c"+strconv.Itoa(i)+".sock") }

// controllerPath is where the emulator listens for what part i writes as a controller of its bus.
func controllerPath(dir string, i int) string {
	return filepath.Join(dir, "i2c"+strconv.Itoa(i)+"c.sock")
}

// partArgs are the emulator's arguments for the parts of r: for each, a socket it listens at in dir and a device on its bus
// that is played over it, and for a firmware device a second of both, by which it writes to the controller.
func partArgs(r *platform.Recipe, dir string) ([]string, error) {
	var args []string
	for i, x := range wired(r) {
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
	if r.SSIF != nil {
		path := filepath.Join(dir, ssifSocket)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		args = append(args, "-chardev", "socket,id=ssif,path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", "i2c-extern-controller,chardev=ssif,bus="+r.SSIF.Bus)
	}
	return args, nil
}

// Reconfigured receives after the firmware has had a CPLD configure itself again.
func (c *Controller) Reconfigured() <-chan struct{} { return c.reconfigured }

// Parts are the controller's parts, in the order of its recipe's i2c list, then the reset address of each configuration
// port, in the order of their ports. What they answer is what was last set on them: they
// are safe to set from any goroutine, and never wait on the controller.
func (c *Controller) Parts() []i2c.Device { return c.parts }

// keepParts has each part connect to the emulator of r and answer it until r ends.
func (c *Controller) keepParts(r *run) {
	for i := range c.parts {
		c.goroutine(r, func() { c.keep(r, i) })
		if d, ok := c.parts[i].(*endpoint.Endpoint); ok {
			c.goroutine(r, func() { c.speak(r, d, i) })
		}
	}
}

// keep connects part i to its socket and serves the connection until it ends, and again after a pause, until r ends. The
// emulator listens, takes one connection at a time, and cuts a connection off that answers late, to which the part's own
// answer then goes nowhere.
func (c *Controller) keep(r *run, i int) {
	path := socketPath(c.cfg.Directory, i)
	for r.ctx.Err() == nil {
		if conn, err := new(net.Dialer).DialContext(r.ctx, "unix", path); err == nil {
			release := context.AfterFunc(r.ctx, func() { conn.Close() })
			_ = i2c.Serve(conn, c.parts[i])
			release()
			conn.Close()
		}
		pause := c.cfg.Clock.NewTimer(redialEvery)
		select {
		case <-pause.C():
		case <-r.ctx.Done():
			pause.Stop()
		}
	}
}

// speak runs the firmware device that part i is until r ends, writing what it says over its controller socket.
func (c *Controller) speak(r *run, d *endpoint.Endpoint, i int) {
	w := &endpoint.Wire{Clock: c.cfg.Clock, To: uint8(c.cfg.Recipe.I2C[i].Controller), //nolint:gosec // as checked
		Dial: func(ctx context.Context) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", controllerPath(c.cfg.Directory, i))
		}}
	defer w.Close()
	d.Run(r.ctx, c.cfg.Clock, w.Send)
}
