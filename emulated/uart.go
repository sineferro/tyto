// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/platform"
)

const (
	uartSocket = "console.sock"
	// maxUART is the most text that waits for the firmware's port, past which the oldest is dropped, as a port's FIFO drops.
	maxUART = 64 << 10
	// defaultBootUART is the number of the board's UART that its own console is on, which the emulator's first serial option
	// reaches, where the machine's options do not choose another.
	defaultBootUART = 5
	// lastUART is the number of the SoC's last UART that the emulator wires to a serial option.
	lastUART = 13
)

// bootUART is the number of the UART that carries the board's own console.
func bootUART(r *platform.Recipe) int {
	if n, err := strconv.Atoi(strings.TrimPrefix(string(r.Machine.Options["uart"]), "uart")); err == nil && n > 0 {
		return n
	}
	return defaultBootUART
}

// uartSerial is the number of the emulator's serial option that reaches the recipe's console port, and false for a recipe that
// names none, or one that is the board's own console. A port ttySn is the UART number n+1. The first option goes to the board's
// own console; the rest go to the other UARTs from the first, each in turn.
func uartSerial(r *platform.Recipe) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(r.Console, "ttyS"))
	if r.Console == "" || err != nil {
		return 0, false
	}
	uart, boot := n+1, bootUART(r)
	switch {
	case uart > lastUART || uart == boot:
		return 0, false
	case uart < boot:
		return uart, true
	}
	return uart - 1, true
}

// uartArgs adds to args the serial options that reach the console port of r: none for the options before it, a socket that the
// emulator listens at for it.
func uartArgs(r *platform.Recipe, dir string, args []string) ([]string, error) {
	if r.Console == "" {
		return args, nil
	}
	at, ok := uartSerial(r)
	path := filepath.Join(dir, uartSocket)
	switch {
	case !ok:
		return nil, ErrSettings
	case len(path) > maxSocket:
		return nil, ErrSocketPath
	}
	for range at - 1 {
		args = append(args, "-serial", "none")
	}
	return append(args, "-chardev", "socket,id=host,path="+qemu.Quote(path)+",server=on,wait=off", "-serial", "chardev:host"), nil
}

// uartText is the host's text waiting for the firmware's port.
type uartText struct {
	mu   sync.Mutex
	text []byte
	wake chan struct{}
}

// Console gives the firmware's host-console port text that the host wrote. It never waits: what the firmware has not read
// when more than a bound waits is dropped, oldest first, and text from before the firmware started is dropped at its start.
func (c *Controller) Console(text []byte) {
	if c.cfg.Recipe.Console == "" {
		return
	}
	u := c.uart
	u.mu.Lock()
	u.text = append(u.text, text...)
	u.text = u.text[max(len(u.text)-maxUART, 0):]
	u.mu.Unlock()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func (u *uartText) take() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	t := u.text
	u.text = nil
	return t
}

// keepUART has the firmware's console port joined to the host's console until r ends: the emulator listens, and this dials.
func (c *Controller) keepUART(r *run) {
	if c.cfg.Recipe.Console == "" {
		return
	}
	c.uart.take()
	c.goroutine(r, func() {
		for r.ctx.Err() == nil {
			if conn, err := new(net.Dialer).DialContext(r.ctx, "unix", filepath.Join(c.cfg.Directory, uartSocket)); err == nil {
				release := context.AfterFunc(r.ctx, func() { conn.Close() })
				c.pump(r, conn)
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
	})
}

// pump carries text both ways until the connection or the run ends: what the firmware writes to its port goes to Config.Typed,
// and what waits for the port is written to it.
func (c *Controller) pump(r *run, conn net.Conn) {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 && c.cfg.Typed != nil {
				c.cfg.Typed(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() { conn.Close(); <-gone }()
	for {
		if text := c.uart.take(); len(text) > 0 {
			if _, err := conn.Write(text); err != nil {
				return
			}
		}
		select {
		case <-c.uart.wake:
		case <-gone:
			return
		case <-r.ctx.Done():
			return
		}
	}
}
