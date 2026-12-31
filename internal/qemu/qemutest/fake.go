// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/libhootl/process/group"
	"github.com/sineferro/libhootl/qemu/child"
)

// The test binary stands in for the program: run by a name that a test linked it under, it plays a monitor on descriptor 3
// and a console on 4, as the settings in the file beside it say, and is held by a connection to the test that started it.

// Conf says how the fake program behaves. The file is read afresh by each process, so a test may change it between starts.
type Conf struct {
	Ctl       string // where the test listens
	Recording string // a recording to play in place of answering by itself
	Run       int    // which process of the recording to play, from 1; 0 for all that it holds as one
	Hang      string // the command it stops answering at, or "greeting" for no greeting at all
	Die       string // what it writes to its standard error before it exits at once
	Dies      int    // how many starts die so, of those that died so before them; 0 for every one
	Silent    bool   // it tells of no reset that it was asked for, as the test does by Proc.Event if any is to be told
	Deaf      bool   // it reads nothing of what is typed at its console until Proc.Listen
	Stray     bool   // it leaves a process in a group of its own, which holds its standard error and outlives it
	// StrayHolds is the descriptor, child.MonitorFD or child.ConsoleFD, that the process left holds instead of standard error.
	StrayHolds int
	Keep       bool   // it tells of no device that it was asked to delete, as the test does by Proc.Event if any is to be told
	Refuse     string // the command it answers with an error
	Class      string // the class of that error, GenericError if empty
	RefusePin  string // the pin of the GPIO device that qom-get and qom-set of it answer with an error; "*" for every pin
	NoType     string // the device type that it has not, where it has every other that it is asked for
	MuteType   string // the device type that it does not answer about, and does not end
	Snoops     bool   // its LPC device has the snoop channels of the host's POST codes
	NoADC      bool   // it refuses every property of the converter's engines, as an emulator without them does
	Package    string // what it says after the number of its version, 11.2.0
	Events     string // the trace events it lists when asked for them, in place of running, one to a line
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

// Main plays the fake program if this process is the test binary linked under its name, and never returns then;
// otherwise it returns. Call it first in a TestMain.
func Main() {
	group.Reaper()
	if filepath.Base(os.Args[0]) == "fake" {
		fakeMain()
	}
	_ = os.Setenv("GORACE", quickExit(os.Getenv("GORACE")))
}

// quickExit is the race detector's options with its sleep at exit taken out. The fake and the reaper are this test binary,
// so under the detector each of their processes would otherwise wait a second to end, and every test that runs one with it.
func quickExit(options string) string {
	return strings.TrimSpace(options + " atexit_sleep_ms=0")
}

// dies says whether this start is to die: every one where n is 0, else while fewer than n have. A start that dies notes its
// arguments in the file beside the program, a line each.
func dies(n int) bool {
	path := os.Args[0] + ".died"
	b, err := os.ReadFile(path) //nolint:gosec // the file beside the program
	if err != nil && !os.IsNotExist(err) {
		os.Exit(9)
	}
	if n > 0 && bytes.Count(b, []byte("\n")) >= n {
		return false
	}
	line, err := json.Marshal(os.Args[1:])
	if err != nil {
		os.Exit(9)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // as above
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		os.Exit(9)
	}
	return true
}

func writeConf(path string, c Conf) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func fakeMain() {
	var conf Conf
	b, err := os.ReadFile(os.Args[0] + ".json") //nolint:gosec // the file beside the program, which a test wrote
	if err == nil {
		err = json.Unmarshal(b, &conf)
	}
	if err != nil {
		os.Exit(9)
	}
	if conf.Die != "" && dies(conf.Dies) {
		fmt.Fprint(os.Stderr, conf.Die)
		os.Exit(1)
	}
	if n := len(os.Args); n > 2 && os.Args[n-2] == "-trace" && os.Args[n-1] == "help" {
		listEvents(conf)
	}
	if n := len(os.Args); n > 2 && os.Args[n-2] == "-device" && strings.HasSuffix(os.Args[n-1], ",help") {
		kind := strings.TrimSuffix(os.Args[n-1], ",help")
		if kind == conf.MuteType {
			time.Sleep(time.Hour) // a select without a case would end it, as a deadlock
		}
		if kind != conf.NoType {
			fmt.Println(kind + " options:")
		}
		os.Exit(0)
	}
	ctl, err := net.Dial("tcp", conf.Ctl)
	if err != nil {
		os.Exit(9)
	}
	stray := 0
	if conf.Stray {
		for _, fd := range []int{child.MonitorFD, child.ConsoleFD} {
			if fd != conf.StrayHolds {
				syscall.CloseOnExec(fd)
			}
		}
		cmd := exec.Command("sleep", "600")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if conf.StrayHolds == 0 {
			cmd.Stderr = os.Stderr
		}
		if cmd.Start() != nil {
			os.Exit(9)
		}
		stray = cmd.Process.Pid
	}
	// Go 1.27 may miss a goroutine that enters a blocking read just as a garbage collection stops the program, which then
	// stands still for up to a minute. Reads of these go through the runtime's poller instead.
	for _, fd := range []int{child.MonitorFD, child.ConsoleFD} {
		if syscall.SetNonblock(fd, true) != nil {
			os.Exit(9)
		}
	}
	f := &fakeProc{ctl: ctl, qmp: os.NewFile(child.MonitorFD, "qmp"), con: os.NewFile(child.ConsoleFD, "console"),
		goOn: make(chan struct{}, 64), release: make(chan struct{}, 1), pins: map[string]bool{},
		lpc: map[string]uint32{}, monitors: map[string]string{}}
	dir, _ := os.Getwd()
	f.say(map[string]any{"hello": os.Getpid(), "pgid": syscall.Getpgrp(), "args": os.Args[1:], "stray": stray, "dir": dir})
	cr := bufio.NewReader(ctl)
	if _, err := cr.ReadString('\n'); err != nil {
		os.Exit(9)
	}
	go f.control(cr)
	if conf.Recording != "" {
		f.play(conf.Recording, conf.Run)
	} else {
		if !conf.Deaf {
			go f.typed()
		}
		f.serve(conf)
	}
	select {}
}

// listEvents prints the events and ends, as the program does, once it has kept its arguments beside itself for the test.
// One that hangs at "trace" never ends.
func listEvents(conf Conf) {
	args, _ := json.Marshal(os.Args[1:])
	_ = os.WriteFile(os.Args[0]+".help", args, 0o600) //nolint:gosec // the file beside the program
	fmt.Print(conf.Events)
	if conf.Hang == "trace" {
		time.Sleep(time.Hour)
	}
	os.Exit(0)
}

type fakeProc struct {
	ctl net.Conn
	qmp *os.File
	con *os.File
	// state is the port's stream, once the test asked for it.
	state *os.File
	// goOn lets a recording's console go on past a reset.
	goOn chan struct{}
	mu   sync.Mutex // the writes to the monitor, which the control's events share with the answers

	gm       sync.Mutex        // the pins
	pins     map[string]bool   // the level of each pin, false where none was set
	lpc      map[string]uint32 // the KCS registers, 0 where none was set
	untaken  bool              // the firmware takes no byte of the snoop channels
	codeless bool              // the snoop channels refuse what the host writes
	glitch   bool              // the next read of a pin is preceded by a reset of the firmware's own
	resetAt  string            // the pin or KCS register whose next set is followed, before its answer, by the firmware's reset
	holdAt   string            // the pin whose next set is answered only once the test releases it
	release  chan struct{}
	monitor  string            // what a command of the human monitor answers
	monitors map[string]string // what a command line of it answers instead, by the line
	hold     chan struct{}     // where not nil, a command of the human monitor is answered once it is closed
	status   string            // the run state query-status answers, where set
}

// drop is what a reset does to the pins: each reads 0 until it is driven again. The event that tells of the reset, if any,
// is written under the same lock, as QEMU does both at once: a read between them would answer the reset's level untold.
func (f *fakeProc) drop(event string) {
	f.gm.Lock()
	defer f.gm.Unlock()
	clear(f.pins)
	clear(f.lpc)
	if event != "" {
		f.write(f.qmp, `{"timestamp": {"seconds": 1, "microseconds": 2}, "event": "RESET", "data": `+event+"}\r\n")
	}
}

func (f *fakeProc) guestReset() { f.drop(`{"guest": true, "reason": "guest-reset"}`) }

func (f *fakeProc) say(m map[string]any) {
	b, _ := json.Marshal(m)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = f.ctl.Write(append(b, '\n'))
}

func (f *fakeProc) write(w io.Writer, line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = io.WriteString(w, line)
}

// set changes what the fake answers by.
func (f *fakeProc) set(change func()) {
	f.gm.Lock()
	defer f.gm.Unlock()
	change()
}

func (f *fakeProc) done(id int) { f.write(f.qmp, fmt.Sprintf(`{"return": {}, "id": %d}`+"\r\n", id)) }

func (f *fakeProc) refuse(id int) { f.refuseAs("GenericError", id) }

func (f *fakeProc) refuseAs(class string, id int) {
	f.write(f.qmp, fmt.Sprintf(`{"error": {"class": %q, "desc": "refused"}, "id": %d}`+"\r\n", class, id))
}

// control does what the test says: put a line on the monitor or text on the console, write to standard error, exit, or
// answer a ping, which proves everything said before it has been done.
func (f *fakeProc) control(r *bufio.Reader) {
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var m struct {
			Monitor        *string
			MonitorFor     string
			HoldMonitor    bool
			ReleaseMonitor bool
			Status         string
			Send           json.RawMessage
			Console        string
			Stderr         string
			Die            *int
			Ping           bool
			Listen         bool
			GoOn           bool
			ReadPort       bool
			WritePort      string
			AwaitPort      bool
			Pin            string
			Level          *bool
			Reset          bool
			Glitch         bool
			ResetAt        string
			HoldAt         string
			Release        bool
			Ask            string
			TakeCodes      *bool
			Unread         string
			RefuseCodes    bool
			LPC            *struct {
				Channel string
				Take    bool
				Str     uint32
				Odr     *uint32
			}
		}
		if json.Unmarshal(line, &m) != nil {
			os.Exit(9)
		}
		switch {
		case m.Monitor != nil && m.MonitorFor != "":
			f.set(func() { f.monitors[m.MonitorFor] = *m.Monitor })
		case m.Monitor != nil:
			f.set(func() { f.monitor = *m.Monitor })
		case m.HoldMonitor:
			f.set(func() { f.hold = make(chan struct{}) })
		case m.ReleaseMonitor:
			f.gm.Lock()
			close(f.hold)
			f.hold = nil
			f.gm.Unlock()
		case m.Status != "":
			f.set(func() { f.status = m.Status })
		case m.Send != nil:
			f.write(f.qmp, string(m.Send)+"\r\n")
		case m.Console != "":
			f.write(f.con, m.Console)
		case m.Stderr != "":
			fmt.Fprint(os.Stderr, m.Stderr)
		case m.Die != nil:
			os.Exit(*m.Die)
		case m.Listen:
			go f.typed()
		case m.ReadPort:
			go f.told()
		case m.AwaitPort:
			f.filled()
		case m.WritePort != "":
			_, _ = f.port().WriteString(m.WritePort)
		case m.GoOn:
			f.goOn <- struct{}{}
		case m.Pin != "" && m.Level != nil:
			f.set(func() { f.pins[m.Pin] = *m.Level })
		case m.Reset:
			f.guestReset()
		case m.Glitch:
			f.set(func() { f.glitch = true })
		case m.ResetAt != "":
			f.set(func() { f.resetAt = m.ResetAt })
		case m.HoldAt != "":
			f.set(func() { f.holdAt = m.HoldAt })
		case m.Release:
			f.release <- struct{}{}
		case m.Ask != "":
			f.gm.Lock()
			level := f.pins[m.Ask]
			f.gm.Unlock()
			f.say(map[string]any{"pin": m.Ask, "level": level})
		case m.TakeCodes != nil:
			f.set(func() {
				if f.untaken = !*m.TakeCodes; !f.untaken {
					delete(f.lpc, "snoop0")
					delete(f.lpc, "snoop1")
				}
			})
		case m.RefuseCodes:
			f.set(func() { f.codeless = true })
		case m.Unread != "":
			f.set(func() { f.lpc[m.Unread] = 1 })
		case m.LPC != nil:
			f.gm.Lock()
			str := "str" + m.LPC.Channel
			f.lpc[str] = f.lpc[str]&^lpcState | m.LPC.Str&lpcState
			if m.LPC.Take {
				f.lpc[str] &^= lpcIBF
			}
			if m.LPC.Odr != nil {
				f.lpc["odr"+m.LPC.Channel] = *m.LPC.Odr
				f.lpc["str"+m.LPC.Channel] |= lpcOBF
			}
			f.gm.Unlock()
		case m.Ping:
			f.say(map[string]any{"pong": true})
		}
	}
}

// port is the program's end of the stream of the port that a host reads its machine's state on.
func (f *fakeProc) port() *os.File {
	f.gm.Lock()
	defer f.gm.Unlock()
	if f.state == nil {
		_ = syscall.SetNonblock(child.FilesFD, true) // where there is no port, its use fails
		f.state = os.NewFile(child.FilesFD, "state")
	}
	return f.state
}

// filled returns once something waits to be read from the port, and leaves it there.
func (f *fakeProc) filled() {
	if rc, err := f.port().SyscallConn(); err == nil {
		_ = rc.Read(func(fd uintptr) bool {
			n, _, _ := unix.Recvfrom(int(fd), make([]byte, 1), unix.MSG_PEEK|unix.MSG_DONTWAIT) //nolint:gosec // a descriptor
			return n > 0
		})
	}
}

// told tells the test each line that the port gives, from now on.
func (f *fakeProc) told() {
	r := bufio.NewReader(f.port())
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		f.say(map[string]any{"told": line})
	}
}

// typed tells the test what was typed at the console.
func (f *fakeProc) typed() {
	buf := make([]byte, 4096)
	for {
		n, err := f.con.Read(buf)
		if n > 0 {
			f.say(map[string]any{"typed": string(buf[:n])})
		}
		if err != nil {
			return
		}
	}
}

const greeting = `{"QMP": {"version": {"qemu": {"micro": 3, "minor": 1, "major": 11}, "package": ""}, "capabilities": ["oob"]}}`

// serve answers every command with an empty return, after saying it was asked, until it reaches the command it hangs at.
func (f *fakeProc) serve(conf Conf) {
	hang, silent := conf.Hang, conf.Silent
	r := bufio.NewReader(f.qmp)
	if hang == "greeting" {
		go func() { _, _ = io.Copy(io.Discard, r) }()
		return
	}
	f.write(f.qmp, greeting+"\r\n")
	go func() {
		stuck := false
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				select {}
			}
			var c struct {
				Execute   string
				ID        int
				Arguments json.RawMessage
			}
			if json.Unmarshal(line, &c) != nil {
				os.Exit(9)
			}
			if c.Execute == "human-monitor-command" {
				f.gm.Lock()
				var line struct {
					CommandLine string `json:"command-line"`
				}
				_ = json.Unmarshal(c.Arguments, &line)
				answer, ok := f.monitors[line.CommandLine]
				if !ok {
					answer = f.monitor
				}
				// Taken before the test is told of the command, which may then change it.
				reply, _ := json.Marshal(struct {
					Return any `json:"return"`
					ID     int `json:"id"`
				}{answer, c.ID})
				hold := f.hold
				f.gm.Unlock()
				f.say(map[string]any{"saw": c.Execute, "args": c.Arguments})
				if hold != nil {
					<-hold
				}
				f.write(f.qmp, string(reply)+"\r\n")
				continue
			}
			f.gm.Lock()
			status := f.status
			f.gm.Unlock()
			if c.Execute == "query-version" { // asked once, of the proof of a command line; no test waits for it
				f.write(f.qmp, fmt.Sprintf(`{"return": {"qemu": {"micro": 0, "minor": 2, "major": 11}, "package": %q}, "id": %d}`+
					"\r\n", conf.Package, c.ID))
				continue
			}
			if c.Execute == "query-status" && status != "" {
				f.say(map[string]any{"saw": c.Execute, "args": c.Arguments})
				f.write(f.qmp, fmt.Sprintf(`{"return": {"running": %t, "status": %q}, "id": %d}`+"\r\n",
					status == "running", status, c.ID))
				continue
			}
			onPin := (c.Execute == "qom-get" || c.Execute == "qom-set") && strings.Contains(string(c.Arguments), gpioPath+`"`)
			onLPC := (c.Execute == "qom-get" || c.Execute == "qom-set") && strings.Contains(string(c.Arguments), lpcPath+`"`)
			if !onPin && !onLPC {
				f.say(map[string]any{"saw": c.Execute, "args": c.Arguments})
			}
			stuck = stuck || c.Execute == hang
			if stuck {
				continue
			}
			switch {
			case c.Execute == "system_reset" && silent:
				f.drop("")
			case c.Execute == "system_reset":
				f.drop(`{"guest": false, "reason": "host-qmp-system-reset"}`)
			}
			if c.Execute == conf.Refuse {
				f.refuseAs(cmp.Or(conf.Class, "GenericError"), c.ID)
				continue
			}
			if conf.NoADC && strings.Contains(string(c.Arguments), `"/machine/soc/adc/`) {
				f.refuse(c.ID)
				continue
			}
			if onPin {
				f.pin(c.Execute, c.ID, c.Arguments, conf.RefusePin)
				continue
			}
			if onLPC {
				if conf.Snoops && strings.Contains(string(c.Arguments), `"snoop`) {
					f.snoop(c.Execute, c.ID, c.Arguments)
					continue
				}
				f.lpcRegister(c.Execute, c.ID, c.Arguments)
				continue
			}
			if c.Execute == "qom-list-types" {
				var asked struct{ Implements string }
				types := `{"name": "asked for"}`
				if json.Unmarshal(c.Arguments, &asked) == nil && asked.Implements == conf.NoType {
					types = ""
				}
				f.write(f.qmp, fmt.Sprintf(`{"return": [%s], "id": %d}`+"\r\n", types, c.ID))
				continue
			}
			f.done(c.ID)
			var device struct{ ID string }
			if c.Execute == "device_del" && !conf.Keep && json.Unmarshal(c.Arguments, &device) == nil {
				f.write(f.qmp, `{"timestamp": {"seconds": 1, "microseconds": 2}, "event": "DEVICE_DELETED", "data": `+
					fmt.Sprintf(`{"device": %q, "path": "/machine/peripheral/%s"}}`, device.ID, device.ID)+"\r\n")
			}
		}
	}()
}

// pin answers a read or a write of a pin of the GPIO device: a read of a pin that a glitch is armed for first has the firmware
// reset, and so answers the level after the reset, which is the stream's order that a client with a handler cannot know.
func (f *fakeProc) pin(command string, id int, args json.RawMessage, refuse string) {
	var a struct {
		Path     string
		Property string
		Value    bool
	}
	said := map[string]any{"saw": command, "args": args}
	if json.Unmarshal(args, &a) != nil || a.Property == refuse || refuse == "*" {
		f.say(said)
		f.refuse(id)
		return
	}
	if command == "qom-set" {
		f.gm.Lock()
		f.pins[a.Property] = a.Value
		reset, hold := a.Property == f.resetAt, a.Property == f.holdAt
		if reset {
			f.resetAt = ""
		}
		if hold {
			f.holdAt = ""
		}
		f.gm.Unlock()
		if reset {
			f.guestReset()
		}
		f.say(said) // after the level is held, so that whoever waits on being told of it finds it
		if hold {
			<-f.release
		}
		f.done(id)
		return
	}
	f.say(said)
	f.gm.Lock()
	glitch := f.glitch
	f.glitch = false
	f.gm.Unlock()
	if glitch {
		f.guestReset()
	}
	f.gm.Lock()
	level := f.pins[a.Property]
	f.gm.Unlock()
	f.write(f.qmp, fmt.Sprintf(`{"return": %t, "id": %d}`+"\r\n", level, id))
}

// lpcRegister answers a read or a write of a KCS register as the emulated LPC device does for the host's side, and tells the
// test of each byte the host writes to a data or command register, with the command/data bit it had.
func (f *fakeProc) lpcRegister(command string, id int, args json.RawMessage) {
	var a struct {
		Property string
		Value    uint32
	}
	if json.Unmarshal(args, &a) != nil || len(a.Property) != 4 {
		f.refuse(id)
		return
	}
	name, channel := a.Property[:3], a.Property[3:]
	f.gm.Lock()
	if command == "qom-set" && a.Property == f.resetAt {
		f.resetAt = ""
		f.gm.Unlock()
		f.guestReset()
		f.gm.Lock()
	}
	if command == "qom-set" {
		switch name {
		case "idr":
			f.lpc[a.Property] = a.Value
			f.lpc["str"+channel] |= lpcIBF
			cd := f.lpc["str"+channel]&lpcCD != 0
			f.gm.Unlock()
			f.say(map[string]any{"lpc": channel, "val": a.Value, "cd": cd})
			f.done(id)
			return
		case "str":
			f.lpc[a.Property] = f.lpc[a.Property]&^lpcCD | a.Value&lpcCD
		default:
			f.lpc[a.Property] = a.Value
		}
		f.gm.Unlock()
		f.done(id)
		return
	}
	if name == "odr" {
		f.lpc["str"+channel] &^= lpcOBF
	}
	v := f.lpc[a.Property]
	f.gm.Unlock()
	f.write(f.qmp, fmt.Sprintf(`{"return": %d, "id": %d}`+"\r\n", v, id))
}

// snoop answers a read or a write of a snoop channel, and tells the test of each byte the host writes.
func (f *fakeProc) snoop(command string, id int, args json.RawMessage) {
	var a struct {
		Property string
		Value    uint8
	}
	if json.Unmarshal(args, &a) != nil || a.Property != "snoop0" && a.Property != "snoop1" {
		f.refuse(id)
		return
	}
	f.gm.Lock()
	unread := f.lpc[a.Property]
	refuses := command == "qom-set" && f.codeless
	if command == "qom-set" && f.untaken {
		f.lpc[a.Property] = 1
	}
	f.gm.Unlock()
	if refuses {
		f.refuse(id)
		return
	}
	if command == "qom-set" {
		f.say(map[string]any{"snoop": a.Property, "val": a.Value, "unread": unread != 0})
		f.done(id)
		return
	}
	f.write(f.qmp, fmt.Sprintf(`{"return": %d, "id": %d}`+"\r\n", unread, id))
}

// play plays a recording: on the monitor, what QEMU said up to the next thing tyto sent, then that message, required to be
// the next of the recording's; and on the console, the guest's text and what is typed, each required to be the next. The
// two streams are played apart, as they are not recorded in an order that holds between them. Only a reset parts the console's
// text in two: what comes after waits for Proc.GoOn, as a firmware takes longer than the VM does to see the reset. It tells
// the test which step the monitor waits at and which typing the console last took, by which a command that tyto sent before
// that typing in the recording, and has not sent now, is seen to be missing.
func (f *fakeProc) play(path string, run int) {
	file, err := os.Open(path)
	if err != nil {
		os.Exit(9)
	}
	rec, err := ReadRecording(file)
	file.Close()
	if err != nil {
		os.Exit(9)
	}
	steps := rec.Steps
	if run > 0 {
		if steps = rec.Run(run); steps == nil {
			os.Exit(9)
		}
	}
	r := bufio.NewReader(f.qmp)
	id := 0
	// waits tells the test of the next command from step i on that the monitor waits for, before it answers the last.
	waits := func(i int) {
		for i < len(steps) && steps[i].To == nil {
			i++
		}
		if i == len(steps) {
			f.say(map[string]any{"waitsAt": i})
			return
		}
		f.say(map[string]any{"waitsAt": i, "command": string(steps[i].To)})
	}
	waits(0)
	go func() {
		for i, s := range steps {
			switch {
			case s.Console != "":
				f.write(f.con, s.Console)
			case bytes.Contains(s.From, []byte(`"event":"RESET"`)):
				<-f.goOn
			case s.Typed != "":
				got := make([]byte, len(s.Typed))
				if _, err := io.ReadFull(f.con, got); err != nil {
					select {}
				}
				if string(got) != s.Typed {
					f.say(map[string]any{"mismatch": string(got)})
					os.Exit(3)
				}
				f.say(map[string]any{"typedAt": i})
			}
		}
		select {}
	}()
	go func() {
		for i, s := range steps {
			switch {
			case s.From != nil:
				f.write(f.qmp, withID(s.From, id)+"\r\n")
			case s.To != nil:
				line, err := r.ReadBytes('\n')
				if err != nil {
					select {}
				}
				got, gotID := normalise(line)
				if !bytes.Equal(got, s.To) {
					f.say(map[string]any{"mismatch": string(line)})
					os.Exit(3)
				}
				id = gotID
				waits(i + 1)
			}
		}
		for {
			if _, err := r.ReadBytes('\n'); err != nil {
				select {}
			}
			f.say(map[string]any{"mismatch": "more than recorded"})
			os.Exit(3)
		}
	}()
}

// normalise is a message with its id left out, written the one way every message is, and the id.
func normalise(line []byte) ([]byte, int) {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return nil, 0
	}
	var id int
	_ = json.Unmarshal(m["id"], &id)
	delete(m, "id")
	b, _ := json.Marshal(m)
	return b, id
}

// withID is a recorded message as QEMU would have sent it: an answer with the id of the command, an event with a time.
func withID(msg json.RawMessage, id int) string {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(msg, &m)
	if _, ok := m["event"]; ok {
		m["timestamp"] = json.RawMessage(`{"seconds": 1, "microseconds": 2}`)
	}
	if _, ok := m["return"]; ok {
		m["id"] = json.RawMessage(fmt.Sprint(id))
	}
	if _, ok := m["error"]; ok {
		m["id"] = json.RawMessage(fmt.Sprint(id))
	}
	b, _ := json.Marshal(m)
	return string(b)
}
