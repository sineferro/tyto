// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/qemu/qemutest"
)

// Main plays the fake program if this process is the test binary linked under its name, and never returns then;
// otherwise it returns. Call it first in a TestMain.
func Main() { qemutest.Main(newBoard) }

// extras is what Conf says of the devices, handed to the fake's process.
type extras struct {
	RefusePin string // the pin of the GPIO device that qom-get and qom-set of it answer with an error; "*" for every pin
	Snoops    bool   // its LPC device has the snoop channels of the host's POST codes
	NoADC     bool   // it refuses every property of the converter's engines, as an emulator without them does
}

// gpioPath is the object whose properties are the pins that the fake keeps levels of, as the emulated SoC's GPIO device has.
const gpioPath = "/machine/soc/gpio"

// lpcPath is the object whose properties are the KCS registers of the emulated SoC, idrN, odrN and strN of each channel, which
// the fake keeps as the device does for the host's side: a write of idrN sets the input-full bit of strN, a write of strN
// changes only its command/data bit, and a read of odrN clears the output-full bit. The firmware's side is the test's, by
// Proc.LPCReply, which acts as the firmware's own reads and writes of the registers do: its read of idrN clears the input-full
// bit, its write of odrN sets the output-full bit, and its write of strN changes only the state bits.
const lpcPath = "/machine/soc/lpc"

// Where Conf.Snoops is set the object has the properties snoop0 and snoop1 as well: a write is a byte of the host's, which the
// firmware takes at once unless Proc.TakeCodes says that it does not, and a read is 1 while the last one is not taken.

// The bits of a KCS status register that the fake knows.
const (
	lpcOBF   = 1 << 0
	lpcIBF   = 1 << 1
	lpcCD    = 1 << 3
	lpcState = 3 << 6
)

// board is the devices of the emulated controller, played in the fake's process.
type board struct {
	f    *qemutest.Fake
	conf extras
	// state is the port's stream, once the test asked for it.
	state *os.File

	gm       sync.Mutex        // the pins
	pins     map[string]bool   // the level of each pin, false where none was set
	lpc      map[string]uint32 // the KCS registers, 0 where none was set
	untaken  bool              // the firmware takes no byte of the snoop channels
	codeless bool              // the snoop channels refuse what the host writes
	glitch   bool              // the next read of a pin is preceded by a reset of the firmware's own
	resetAt  string            // the pin or KCS register whose next set is followed, before its answer, by the firmware's reset
	holdAt   string            // the pin whose next set is answered only once the test releases it
	release  chan struct{}
}

func newBoard(f *qemutest.Fake, conf json.RawMessage) qemutest.Player {
	b := &board{f: f, release: make(chan struct{}, 1), pins: map[string]bool{}, lpc: map[string]uint32{}}
	if len(conf) > 0 && json.Unmarshal(conf, &b.conf) != nil {
		os.Exit(9)
	}
	return b
}

// Reset is what a reset does to the pins and registers: each reads 0 until it is driven again.
func (b *board) Reset() {
	b.gm.Lock()
	defer b.gm.Unlock()
	clear(b.pins)
	clear(b.lpc)
}

// set changes what the devices answer by.
func (b *board) set(change func()) {
	b.gm.Lock()
	defer b.gm.Unlock()
	change()
}

// asked has the test look again at a pin it awaits.
func (b *board) asked() { b.f.Say(map[string]any{"asked": true}) }

// Answer answers the commands of the emulated devices, and leaves every other to the fake.
func (b *board) Answer(c qemutest.Command) bool {
	qom := c.Execute == "qom-get" || c.Execute == "qom-set"
	switch {
	case b.conf.NoADC && strings.Contains(string(c.Arguments), `"/machine/soc/adc/`):
		b.f.Saw(c)
		b.f.Refuse(c)
	case qom && strings.Contains(string(c.Arguments), gpioPath+`"`):
		b.pin(c)
	case qom && strings.Contains(string(c.Arguments), lpcPath+`"`):
		if b.conf.Snoops && strings.Contains(string(c.Arguments), `"snoop`) {
			b.snoop(c)
		} else {
			b.lpcRegister(c)
		}
	default:
		b.asked()
		return false
	}
	return true
}

// Told does what the test says of the devices and the port.
func (b *board) Told(line json.RawMessage) bool {
	var m struct {
		ReadPort    bool
		WritePort   string
		AwaitPort   bool
		Pin         string
		Level       *bool
		Reset       bool
		Glitch      bool
		ResetAt     string
		HoldAt      string
		Release     bool
		Ask         string
		TakeCodes   *bool
		Unread      string
		RefuseCodes bool
		LPC         *struct {
			Channel string
			Take    bool
			Str     uint32
			Odr     *uint32
		}
	}
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	switch {
	case m.ReadPort:
		go b.told()
	case m.AwaitPort:
		b.filled()
	case m.WritePort != "":
		_, _ = b.port().WriteString(m.WritePort)
	case m.Pin != "" && m.Level != nil:
		b.set(func() { b.pins[m.Pin] = *m.Level })
	case m.Reset:
		b.f.GuestReset()
	case m.Glitch:
		b.set(func() { b.glitch = true })
	case m.ResetAt != "":
		b.set(func() { b.resetAt = m.ResetAt })
	case m.HoldAt != "":
		b.set(func() { b.holdAt = m.HoldAt })
	case m.Release:
		b.release <- struct{}{}
	case m.Ask != "":
		b.gm.Lock()
		level := b.pins[m.Ask]
		b.gm.Unlock()
		b.f.Say(map[string]any{"pin": m.Ask, "level": level})
	case m.TakeCodes != nil:
		b.set(func() {
			if b.untaken = !*m.TakeCodes; !b.untaken {
				delete(b.lpc, "snoop0")
				delete(b.lpc, "snoop1")
			}
		})
	case m.RefuseCodes:
		b.set(func() { b.codeless = true })
	case m.Unread != "":
		b.set(func() { b.lpc[m.Unread] = 1 })
	case m.LPC != nil:
		b.gm.Lock()
		str := "str" + m.LPC.Channel
		b.lpc[str] = b.lpc[str]&^lpcState | m.LPC.Str&lpcState
		if m.LPC.Take {
			b.lpc[str] &^= lpcIBF
		}
		if m.LPC.Odr != nil {
			b.lpc["odr"+m.LPC.Channel] = *m.LPC.Odr
			b.lpc["str"+m.LPC.Channel] |= lpcOBF
		}
		b.gm.Unlock()
	default:
		return false
	}
	return true
}

// port is the program's end of the stream of the port that a host reads its machine's state on.
func (b *board) port() *os.File {
	b.gm.Lock()
	defer b.gm.Unlock()
	if b.state == nil {
		_ = syscall.SetNonblock(child.FilesFD, true) // where there is no port, its use fails
		b.state = os.NewFile(child.FilesFD, "state")
	}
	return b.state
}

// filled returns once something waits to be read from the port, and leaves it there.
func (b *board) filled() {
	if rc, err := b.port().SyscallConn(); err == nil {
		_ = rc.Read(func(fd uintptr) bool {
			n, _, _ := unix.Recvfrom(int(fd), make([]byte, 1), unix.MSG_PEEK|unix.MSG_DONTWAIT) //nolint:gosec // a descriptor
			return n > 0
		})
	}
}

// told tells the test each line that the port gives, from now on.
func (b *board) told() {
	r := bufio.NewReader(b.port())
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		b.f.Say(map[string]any{"told": line})
	}
}

// pin answers a read or a write of a pin of the GPIO device: a read of a pin that a glitch is armed for first has the firmware
// reset, and so answers the level after the reset, which is the stream's order that a client with a handler cannot know.
func (b *board) pin(c qemutest.Command) {
	var a struct {
		Path     string
		Property string
		Value    bool
	}
	refuse := b.conf.RefusePin
	said := func() {
		b.f.Saw(c)
		b.asked()
	}
	if json.Unmarshal(c.Arguments, &a) != nil || a.Property == refuse || refuse == "*" {
		said()
		b.f.Refuse(c)
		return
	}
	if c.Execute == "qom-set" {
		b.gm.Lock()
		b.pins[a.Property] = a.Value
		reset, hold := a.Property == b.resetAt, a.Property == b.holdAt
		if reset {
			b.resetAt = ""
		}
		if hold {
			b.holdAt = ""
		}
		b.gm.Unlock()
		if reset {
			b.f.GuestReset()
		}
		said() // after the level is held, so that whoever waits on being told of it finds it
		if hold {
			<-b.release
		}
		b.f.Return(c, struct{}{})
		return
	}
	said()
	b.gm.Lock()
	glitch := b.glitch
	b.glitch = false
	b.gm.Unlock()
	if glitch {
		b.f.GuestReset()
	}
	b.gm.Lock()
	level := b.pins[a.Property]
	b.gm.Unlock()
	b.f.Return(c, level)
}

// lpcRegister answers a read or a write of a KCS register as the emulated LPC device does for the host's side, and tells the
// test of each byte the host writes to a data or command register, with the command/data bit it had.
func (b *board) lpcRegister(c qemutest.Command) {
	var a struct {
		Property string
		Value    uint32
	}
	if json.Unmarshal(c.Arguments, &a) != nil || len(a.Property) != 4 {
		b.f.Refuse(c)
		return
	}
	name, channel := a.Property[:3], a.Property[3:]
	b.gm.Lock()
	if c.Execute == "qom-set" && a.Property == b.resetAt {
		b.resetAt = ""
		b.gm.Unlock()
		b.f.GuestReset()
		b.gm.Lock()
	}
	if c.Execute == "qom-set" {
		switch name {
		case "idr":
			b.lpc[a.Property] = a.Value
			b.lpc["str"+channel] |= lpcIBF
			cd := b.lpc["str"+channel]&lpcCD != 0
			b.gm.Unlock()
			b.f.Say(map[string]any{"lpc": channel, "val": a.Value, "cd": cd})
			b.f.Return(c, struct{}{})
			return
		case "str":
			b.lpc[a.Property] = b.lpc[a.Property]&^lpcCD | a.Value&lpcCD
		default:
			b.lpc[a.Property] = a.Value
		}
		b.gm.Unlock()
		b.f.Return(c, struct{}{})
		return
	}
	if name == "odr" {
		b.lpc["str"+channel] &^= lpcOBF
	}
	v := b.lpc[a.Property]
	b.gm.Unlock()
	b.f.Return(c, v)
}

// snoop answers a read or a write of a snoop channel, and tells the test of each byte the host writes.
func (b *board) snoop(c qemutest.Command) {
	var a struct {
		Property string
		Value    uint8
	}
	if json.Unmarshal(c.Arguments, &a) != nil || a.Property != "snoop0" && a.Property != "snoop1" {
		b.f.Refuse(c)
		return
	}
	b.gm.Lock()
	unread := b.lpc[a.Property]
	refuses := c.Execute == "qom-set" && b.codeless
	if c.Execute == "qom-set" && b.untaken {
		b.lpc[a.Property] = 1
	}
	b.gm.Unlock()
	if refuses {
		b.f.Refuse(c)
		return
	}
	if c.Execute == "qom-set" {
		b.f.Say(map[string]any{"snoop": a.Property, "val": a.Value, "unread": unread != 0})
		b.f.Return(c, struct{}{})
		return
	}
	b.f.Return(c, unread)
}
