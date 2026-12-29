// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Failsafe bounds each wait of the package, for a test that would otherwise hang for good.
const Failsafe = 30 * time.Second

// Proc is the test's end of a process of the fake program.
type Proc struct {
	t          *testing.T
	PID, PGID  int
	Stray      int // the process it left behind, 0 for none
	Args       []string
	Dir        string // the directory it was started in
	conn       net.Conn
	wmu        sync.Mutex // the lines to the fake, the first of which is the go its start waits for
	mu         sync.Mutex
	saw        []string
	sawFull    []string
	typedText  bytes.Buffer
	typedMore  chan struct{}
	sawMore    chan struct{}
	mismatched string
	waitsAt    int    // the step of a played recording that holds the next command the monitor waits for
	waitsFor   string // that command
	typedAt    int    // the step of the last typing that the console took, -1 for none
	waitsMore  chan struct{}
	pong       chan struct{}
	levels     chan bool     // what the fake said a pin it was asked about reads
	lpc        chan LPCWrite // the bytes the host wrote to the KCS registers
	codes      chan SnoopWrite
	Told       chan string   // the lines read from the port of the machine's state, once ReadPort was called
	Gone       chan struct{} // closed once the connection to it ended, which its end does
}

func newProc(t *testing.T, conn net.Conn) (*Proc, bool) {
	f := &Proc{t: t, conn: conn, pong: make(chan struct{}, 1), Gone: make(chan struct{}), typedMore: make(chan struct{}, 1),
		sawMore: make(chan struct{}, 1), levels: make(chan bool, 1), lpc: make(chan LPCWrite, 1<<12),
		codes:     make(chan SnoopWrite, 1<<12),
		waitsMore: make(chan struct{}, 1), typedAt: -1, Told: make(chan string, 1<<12)}
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	var hello struct {
		Hello int
		Pgid  int
		Stray int
		Args  []string
		Dir   string
	}
	if err != nil || json.Unmarshal(line, &hello) != nil {
		conn.Close()
		return nil, false
	}
	f.PID, f.PGID, f.Stray, f.Args, f.Dir = hello.Hello, hello.Pgid, hello.Stray, hello.Args, hello.Dir
	go f.read(r)
	return f, true
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (f *Proc) read(r *bufio.Reader) {
	defer close(f.Gone)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var m struct {
			Saw      string
			Args     json.RawMessage
			Typed    string
			Pong     bool
			Mismatch string
			WaitsAt  *int
			Command  string
			TypedAt  *int
			Told     string
			Pin      string
			Level    bool
			LPC      string
			Val      uint32
			CD       bool
			Snoop    string
			Unread   bool
		}
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		f.mu.Lock()
		switch {
		case m.Saw != "":
			f.saw = append(f.saw, m.Saw)
			full := m.Saw
			if string(m.Args) != "null" && m.Args != nil {
				full += " " + string(m.Args)
			}
			f.sawFull = append(f.sawFull, full)
			wake(f.sawMore)
		case m.Typed != "":
			f.typedText.WriteString(m.Typed)
			wake(f.typedMore)
		case m.Mismatch != "":
			f.mismatched = m.Mismatch
		case m.WaitsAt != nil:
			f.waitsAt, f.waitsFor = *m.WaitsAt, m.Command
			wake(f.waitsMore)
		case m.TypedAt != nil:
			f.typedAt = *m.TypedAt
		case m.Pin != "":
			f.levels <- m.Level
		case m.LPC != "":
			f.lpc <- LPCWrite{Channel: m.LPC, Byte: byte(m.Val), //nolint:gosec // a byte, as the test sends it
				Command: m.CD}
		case m.Snoop != "":
			f.codes <- SnoopWrite{Channel: m.Snoop, Byte: byte(m.Val), Over: m.Unread} //nolint:gosec // a byte, as it was sent
		case m.Told != "":
			f.Told <- m.Told
		case m.Pong:
			f.pong <- struct{}{}
		}
		f.mu.Unlock()
	}
}

func (f *Proc) Tell(m map[string]any) {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	f.write(m)
}

func (f *Proc) write(m map[string]any) {
	b, _ := json.Marshal(m)
	_, _ = f.conn.Write(append(b, '\n'))
}

// have tells the fake m, and returns once it has done it.
func (f *Proc) have(m map[string]any) {
	f.Tell(m)
	f.Heard()
}

// Event has the fake send the monitor's event name with data.
func (f *Proc) Event(name, data string) {
	f.Tell(map[string]any{"send": json.RawMessage(`{"timestamp": {"seconds": 1, "microseconds": 2}, "event": "` + name +
		`", "data": ` + data + `}`)})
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

func (f *Proc) GuestShutdown() { f.Event("SHUTDOWN", `{"guest": true, "reason": "guest-shutdown"}`) }
func (f *Proc) GuestReset()    { f.Event("RESET", `{"guest": true, "reason": "guest-reset"}`) }

// Heard returns once the fake has done everything the test told it, and the test has taken everything the fake said before.
func (f *Proc) Heard() {
	f.Tell(map[string]any{"ping": true})
	select {
	case <-f.pong:
	case <-f.Gone:
	case <-time.After(Failsafe):
		f.t.Fatal("the fake did not answer")
	}
}

// Sync returns what the fake has been asked since the last call, once everything the test told it has been done.
func (f *Proc) Sync() []string {
	f.Heard()
	f.mu.Lock()
	defer f.mu.Unlock()
	saw := f.saw
	f.saw, f.sawFull = nil, nil
	return saw
}

// SyncFull is Sync with each command's arguments after its name, as the compact JSON that they were sent as.
func (f *Proc) SyncFull() []string {
	f.Heard()
	f.mu.Lock()
	defer f.mu.Unlock()
	saw := f.sawFull
	f.saw, f.sawFull = nil, nil
	return saw
}

func (f *Proc) Alive() bool { return syscall.Kill(f.PID, 0) == nil }

// Die kills it from outside, as a crash does, and returns once it is gone.
func (f *Proc) Die() {
	_ = syscall.Kill(f.PID, syscall.SIGKILL)
	<-f.Gone
}

// Monitor has the fake answer each command of its human monitor with output from now on.
func (f *Proc) Monitor(output string) {
	f.have(map[string]any{"monitor": output})
}

// MonitorFor has the fake answer the command line of its human monitor with output from now on, whatever Monitor says.
func (f *Proc) MonitorFor(command, output string) {
	f.have(map[string]any{"monitor": output, "monitorFor": command})
}

// HoldMonitor has the fake keep its answer to each command of its human monitor from now on, until ReleaseMonitor.
func (f *Proc) HoldMonitor() {
	f.have(map[string]any{"holdMonitor": true})
}

// ReleaseMonitor has it give the answers it keeps, and the next at once.
func (f *Proc) ReleaseMonitor() {
	f.have(map[string]any{"releaseMonitor": true})
}

// Status has the fake answer query-status with the run state given from now on.
func (f *Proc) Status(state string) {
	f.have(map[string]any{"status": state})
}

// Listen has a deaf fake read what is typed at its console from now on.
func (f *Proc) Listen() { f.Tell(map[string]any{"listen": true}) }

// GoOn lets the console of a fake that plays a recording go on past the next reset, once the VM has seen that.
func (f *Proc) GoOn() { f.Tell(map[string]any{"goOn": true}) }

// Typed waits until text has been typed at its console, and says what.
func (f *Proc) Typed(n int) string {
	for {
		f.mu.Lock()
		got := f.typedText.String()
		f.mu.Unlock()
		if len(got) >= n {
			return got
		}
		select {
		case <-f.typedMore:
		case <-time.After(Failsafe):
			f.t.Fatal("nothing typed")
		}
	}
}

// Mismatch is what a fake that plays a recording found other than the recording's next message, once it has said so, or
// else the command that the recording has tyto send before a typing the console has taken, which tyto has not sent by the
// time the fake is gone or the failsafe passes; empty when there is neither.
func (f *Proc) Mismatch() string {
	f.Heard()
	timeout := time.After(Failsafe)
	for last := false; ; {
		f.mu.Lock()
		mismatched, missing, command := f.mismatched, f.waitsAt < f.typedAt, f.waitsFor
		f.mu.Unlock()
		switch {
		case mismatched != "":
			return mismatched
		case !missing:
			return ""
		case last:
			return "a recorded command never sent: " + command
		}
		// tyto may have sent the command and the fake not yet have read it.
		select {
		case <-f.waitsMore:
		case <-f.Gone:
			last = true
		case <-timeout:
			last = true
		}
	}
}

// Await waits until a command named name has been seen since the last Sync, and leaves what it saw to be taken by Sync.
func (f *Proc) Await(name string) { f.t.Helper(); f.AwaitN(name, 1) }

// AwaitN waits until n commands named name have been seen since the last Sync.
func (f *Proc) AwaitN(name string, n int) {
	f.t.Helper()
	for {
		f.mu.Lock()
		seen := 0
		for _, saw := range f.saw {
			if saw == name {
				seen++
			}
		}
		f.mu.Unlock()
		if seen >= n {
			return
		}
		select {
		case <-f.sawMore:
		case <-time.After(Failsafe):
			f.t.Fatalf("the fake was asked %q %d times, not %d", name, seen, n)
		}
	}
}

// Write has the fake write text to its console. It returns at once; Sync returns once the fake has written it all, which
// is when whoever reads the console has taken it.
func (f *Proc) Write(text string) { f.Tell(map[string]any{"console": text}) }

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
		case <-f.sawMore:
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
