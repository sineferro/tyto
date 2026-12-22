// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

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
// set what the firmware writes to it.
func newParts(r *platform.Recipe, now func() time.Time, set func(time.Time)) ([]i2c.Device, error) {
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
		default:
			return nil, ErrSettings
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

// socketPath is where the emulator listens for part i.
func socketPath(dir string, i int) string { return filepath.Join(dir, "i2c"+strconv.Itoa(i)+".sock") }

// partArgs are the emulator's arguments for the parts of r: for each, a socket it listens at in dir and a device on its bus
// that is played over it.
func partArgs(r *platform.Recipe, dir string) ([]string, error) {
	var args []string
	for i, x := range r.I2C {
		path := socketPath(dir, i)
		if len(path) > maxSocket {
			return nil, ErrDirectory
		}
		id := "i2c" + strconv.Itoa(i)
		args = append(args, "-chardev", "socket,id="+id+",path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", fmt.Sprintf("i2c-extern,chardev=%s,bus=%s,address=0x%02x", id, busPath(x), x.Address))
	}
	if r.SSIF != nil {
		path := filepath.Join(dir, ssifSocket)
		if len(path) > maxSocket {
			return nil, ErrDirectory
		}
		args = append(args, "-chardev", "socket,id=ssif,path="+qemu.Quote(path)+",server=on,wait=off",
			"-device", "i2c-extern-controller,chardev=ssif,bus="+r.SSIF.Bus)
	}
	return args, nil
}

// Parts are the controller's parts, in the order of its recipe's i2c list. What they answer is what was last set on them: they
// are safe to set from any goroutine, and never wait on the controller.
func (c *Controller) Parts() []i2c.Device { return c.parts }

// keepParts has each part connect to the emulator of r and answer it until r ends.
func (c *Controller) keepParts(r *run) {
	for i := range c.parts {
		c.goroutine(r, func() { c.keep(r, i) })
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
