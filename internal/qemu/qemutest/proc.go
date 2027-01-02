// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/qemutest"
)

// Failsafe bounds each wait of the package, for a test that would otherwise hang for good.
const Failsafe = qemutest.Failsafe

// Proc is the test's end of a process of the fake program.
type Proc struct {
	*qemutest.Proc
	t      *testing.T
	levels chan bool     // what the fake said a pin it was asked about reads
	asked  chan struct{} // the fake was asked a command
	lpc    chan LPCWrite // the bytes the host wrote to the KCS registers
	codes  chan SnoopWrite
	Told   chan string // the lines read from the port of the machine's state, once ReadPort was called
}

func newProc(t *testing.T, p *qemutest.Proc) *Proc {
	return &Proc{Proc: p, t: t, levels: make(chan bool, 1), asked: make(chan struct{}, 1), lpc: make(chan LPCWrite, 1<<12),
		codes: make(chan SnoopWrite, 1<<12), Told: make(chan string, 1<<12)}
}

// heard takes a line that the fake's devices said.
func (f *Proc) heard(line json.RawMessage) {
	var m struct {
		Told   string
		Asked  bool
		Pin    string
		Level  bool
		LPC    string
		Val    uint32
		CD     bool
		Snoop  string
		Unread bool
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch {
	case m.Asked:
		select {
		case f.asked <- struct{}{}:
		default:
		}
	case m.Pin != "":
		f.levels <- m.Level
	case m.LPC != "":
		f.lpc <- LPCWrite{Channel: m.LPC, Byte: byte(m.Val), //nolint:gosec // a byte, as the test sends it
			Command: m.CD}
	case m.Snoop != "":
		f.codes <- SnoopWrite{Channel: m.Snoop, Byte: byte(m.Val), Over: m.Unread} //nolint:gosec // a byte, as it was sent
	case m.Told != "":
		f.Told <- m.Told
	}
}

// have tells the fake m, and returns once it has done it.
func (f *Proc) have(m map[string]any) {
	f.Tell(m)
	f.Heard()
}

// ReadPort has the fake read the port of the machine's state from now on, as it does while a guest reads it.
func (f *Proc) ReadPort() { f.Tell(map[string]any{"readPort": true}) }

// AwaitPort returns once something waits at the port to be read.
func (f *Proc) AwaitPort() { f.have(map[string]any{"awaitPort": true}) }

// WritePort has the guest write text to that port, and returns once the program has.
func (f *Proc) WritePort(text string) { f.have(map[string]any{"writePort": text}) }

// PortOpen has the program say that the guest opened the port of the machine's state, or closed it.
func (f *Proc) PortOpen(open bool) {
	f.Event("VSERPORT_CHANGE", `{"id": "state", "open": `+strconv.FormatBool(open)+`}`)
}

// SetPin sets the level of a pin of the fake's GPIO device as the firmware would drive it.
// It returns once the fake has done it.
func (f *Proc) SetPin(pin string, level bool) {
	f.have(map[string]any{"pin": pin, "level": level})
}

// Pin is the level the fake holds of a pin, once everything told it before has been done.
func (f *Proc) Pin(pin string) bool {
	f.t.Helper()
	f.Tell(map[string]any{"ask": pin})
	select {
	case level := <-f.levels:
		return level
	case <-f.Gone:
	case <-time.After(Failsafe):
		f.t.Fatal("the fake did not answer")
	}
	return false
}

// AwaitPin returns once the fake holds pin at level, looking again each time it has been asked a command.
func (f *Proc) AwaitPin(pin string, level bool) {
	f.t.Helper()
	for f.Pin(pin) != level {
		select {
		case <-f.asked:
		case <-f.Gone:
			f.t.Fatalf("the fake ended before pin %s read %t", pin, level)
		case <-time.After(Failsafe):
			f.t.Fatalf("pin %s never read %t", pin, level)
		}
	}
}

// FirmwareReset has the firmware reset itself: every pin drops to 0 and the monitor tells of a reset of the guest.
func (f *Proc) FirmwareReset() { f.Tell(map[string]any{"reset": true}) }

// ResetAtSet has the firmware reset itself once, as the next set of pin, or of a KCS register, is made and before the set is
// answered.
func (f *Proc) ResetAtSet(pin string) {
	f.have(map[string]any{"resetAt": pin})
}

// HoldSet has the fake hold its answer to the next set of pin, once it has made it, until Release.
func (f *Proc) HoldSet(pin string) {
	f.have(map[string]any{"holdAt": pin})
}

// Release has the fake answer the set that HoldSet held.
func (f *Proc) Release() { f.Tell(map[string]any{"release": true}) }

// Glitch has the next read of a pin come after a reset of the firmware, which the monitor tells of just before it answers.
func (f *Proc) Glitch() {
	f.have(map[string]any{"glitch": true})
}

// LPCWrite is a byte the host wrote to a KCS channel's data or command register: Command says which, by the command/data bit
// the channel's status register had then.
type LPCWrite struct {
	Channel string
	Byte    byte
	Command bool
}

// LPC is the host's writes to the KCS registers, in order, for the test that plays the firmware's side of the channel.
func (f *Proc) LPC() <-chan LPCWrite { return f.lpc }

// LPCReply is the firmware's side of a KCS channel acting on it in one step: it takes the byte the host wrote, where take
// says so, by its read of the data register, which clears the input-full bit; the state bits of its status register become
// those of str; and a byte of odr, where one is given, is written to the data register, which sets the output-full bit. It
// changes no other bit: the command/data bit is the host's, and only the host's read of the data register clears the
// output-full bit.
func (f *Proc) LPCReply(channel string, take bool, str uint32, odr *uint32) {
	f.Tell(map[string]any{"lpc": map[string]any{"channel": channel, "take": take, "str": str, "odr": odr}})
}

// SnoopWrite is a byte the host wrote to a snoop channel, and whether it went over one that the firmware had not taken.
type SnoopWrite struct {
	Channel string
	Byte    byte
	Over    bool
}

// Codes is the bytes the host wrote to the snoop channels, in order.
func (f *Proc) Codes() <-chan SnoopWrite { return f.codes }

// TakeCodes has the firmware take each byte of the snoop channels at once, those that wait included, or none from now on.
func (f *Proc) TakeCodes(take bool) { f.have(map[string]any{"takeCodes": take}) }

// RefuseCodes has the monitor refuse each write of a snoop channel from now on.
func (f *Proc) RefuseCodes() { f.have(map[string]any{"refuseCodes": true}) }

// Unread has the snoop channel hold a byte that the firmware has not taken.
func (f *Proc) Unread(channel string) { f.have(map[string]any{"unread": channel}) }
