// SPDX-License-Identifier: BSD-3-Clause

// Package software is a backend that runs a program of the user's as the software of a computer's host: what an operating
// system and its services are on a real one. It has no firmware, so the machine walks the POST and the program begins once
// the boot is complete.
//
// The program is run as the user, with the user's rights and nothing between it and the system. It is told which host it is by
// its environment alone: TYTO_NODE, the number of the node; TYTO_COMPUTER, the computer's id; and TYTO_SERIAL and TYTO_UUID,
// what the computer's firmware would tell an operating system of it, empty where the machine shows none. Every other variable
// that begins with TYTO_ is taken out, since a setting of tyto's may be a secret.
//
// The program's standard input, output and error are the host's serial console. What it writes is told as it comes, and it waits
// while the machine is away, so that no more than a pipe holds waits. What is typed goes into the pipe it reads, and what
// finds no room there is lost, as at a serial port that nobody reads.
//
// A press of the power button, which is also what a graceful request is, is a SIGTERM to the program. A program that ends after a
// press, or at any time with status 0, is an operating system that turned its computer off. One that ends otherwise is an
// operating system that crashed: the computer stays on with nothing running until it is reset or loses its power, as a server
// does whose kernel panicked, and Config.Crashed is called. The order of a reset, a forced off or a loss of power ends it by
// a kill that it cannot take. An NMI, a cable and an image that is attached do nothing to it.
//
// What the program leaves running ends with it, as nothing runs on a host whose first process is gone, and all of it ends with
// this process, even if that is killed. A small reaper sees to it, this binary run again. What gets away, as Reaper says, is a
// process of another user, what a daemon runs at the program's request, and elsewhere than on Linux what left the group.
package software

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// ErrProgram is the refusal of a program that is not there or that this user may not run.
var ErrProgram = errors.New("software: program not found or not runnable")

const (
	maxWrote = 4 << 10 // the bytes of one word of what the program writes
	// maxRest is what is read of the console once the program has ended: the most that a user's pipe holds on any system, as a
	// process that got away from the reaper may write on.
	maxRest    = 1 << 20
	reaperWait = 5 * time.Second // the wait, on the wall clock, for a reaper that was told to end its program
)

// Config is what a node gives the program that is its host's software.
type Config struct {
	Path         string // the program: a path, or a name looked up on the path of programs
	Node         int
	Computer     string // the computer whose host runs here, named in every word told of it
	Serial, UUID string
	Tell         func(machine.Act) machine.Result
	Crashed      func(how string) // called where the program ended as no shutdown does, or could not be run
}

// Program is the backend of one computer's host.
type Program struct {
	cfg Config
	env []string

	do sync.Mutex // one order at a time, and Close

	mu     sync.Mutex
	closed bool
	cur    *run // the last that began, which may have ended
}

var _ backend.Software = (*Program)(nil)

// Open finds the program, and runs nothing.
func Open(c Config) (*Program, error) {
	path, err := exec.LookPath(c.Path)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return nil, ErrProgram
	}
	c.Path = path
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") })
	return &Program{cfg: c, env: append(env, "TYTO_NODE="+strconv.Itoa(c.Node), "TYTO_COMPUTER="+c.Computer,
		"TYTO_SERIAL="+c.Serial, "TYTO_UUID="+c.UUID)}, nil
}

// NoFirmware says that the machine walks the POST.
func (*Program) NoFirmware() {}

// Do carries out one order, and does nothing once the backend is closed. An order that ends the program returns once it is
// gone and all that it wrote is told. A program that has become another user's process refuses that end, and is left running
// after reaperWait.
func (p *Program) Do(o backend.Order) {
	p.do.Lock()
	defer p.do.Unlock()
	switch o.Op {
	case backend.Start, backend.Reset, backend.Kill:
		p.end()
	case backend.Handover:
		p.end() // or nothing would end one that still runs
		p.begin(o.Start, o.Resets)
	case backend.Press:
		p.press()
	case backend.Type:
		if r := p.running(); r != nil {
			offer(r.in, o.Data)
		}
	}
}

// Close ends the program and returns once nothing of it runs and no call of Tell or Crashed is in progress, so its caller holds
// nothing that those wait for. It is safe to call again.
func (p *Program) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.end() // ahead of an order in progress, which may wait for the program's end
	p.do.Lock()
	defer p.do.Unlock()
	p.end()
}

func (p *Program) running() *run {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur
}

func (p *Program) begin(start, resets uint64) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	r, err := launch(p.cfg.Path, p.env)
	if err == nil {
		p.cur = r
	}
	p.mu.Unlock()
	if err != nil {
		p.cfg.Crashed(unrunFor(err))
		return
	}
	go p.watch(r, start, resets)
}

func (p *Program) press() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur != nil {
		p.cur.pressed = true
		offer(p.cur.guard, askEnd)
	}
}

// end ends the program that runs, if one does.
func (p *Program) end() {
	p.mu.Lock()
	r := p.cur
	if r != nil {
		r.ours = true
	}
	p.mu.Unlock()
	if r != nil {
		r.kill()
		<-r.done
	}
}

// watch tells what the program of r writes, and then of its end where no order was the cause.
func (p *Program) watch(r *run, start, resets uint64) {
	defer close(r.done)
	tell := func(b []byte) {
		p.cfg.Tell(machine.GuestWrote{Computer: p.cfg.Computer, Start: start, Text: string(b)})
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		b := make([]byte, maxWrote)
		for {
			n, err := r.out.Read(b)
			if n > 0 {
				tell(b[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	status := r.wait()
	// The rest of what the program wrote is in the pipe by now, whose end may never come where a process got away.
	_ = r.out.SetReadDeadline(time.Now())
	<-stopped
	_ = r.out.SetReadDeadline(time.Time{})
	b := make([]byte, maxWrote)
	for rest := 0; rest < maxRest; {
		n := take(r.out, b)
		if n == 0 {
			break
		}
		tell(b[:n])
		rest += n
	}
	r.release()
	p.mu.Lock()
	ours, pressed := r.ours, r.pressed
	p.mu.Unlock()
	switch {
	case ours:
	case pressed || status == statusOff:
		p.cfg.Tell(machine.GuestOff{Computer: p.cfg.Computer, Start: start, Resets: resets})
	default:
		p.cfg.Crashed(status)
	}
}

// run is one run of the program, under its reaper. The backend's lock guards ours and pressed.
type run struct {
	reaper *exec.Cmd // leads a session of its own, which the program is not in
	in     *os.File  // what is typed
	out    *os.File  // what the program writes
	guard  *os.File  // tells the reaper to ask the program to end, and by its closing to end it
	told   *os.File  // the reaper tells the program's process, then how it ended
	done   chan struct{}
	within time.Duration // the wait for the reaper to end the program once it is told to

	ours    bool // an order ended it
	pressed bool
}

// launch runs path with env under a reaper. A program that the reaper cannot start is one that ended at once.
func launch(path string, env []string) (*run, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	r := &run{done: make(chan struct{}), within: reaperWait}
	var typed, wrote, orders, tell *os.File // the reaper's ends
	defer func() {
		for _, f := range []*os.File{typed, wrote, orders, tell} {
			f.Close() // a nil file's close is a harmless error
		}
	}()
	for _, p := range []struct{ read, write **os.File }{{&typed, &r.in}, {&r.out, &wrote}, {&orders, &r.guard},
		{&r.told, &tell}} {
		if *p.read, *p.write, err = os.Pipe(); err != nil {
			r.release()
			return nil, err
		}
	}
	cmd := exec.Command(self, reaperArg, path) //nolint:gosec // the program is the one the user named
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, typed, wrote, wrote
	cmd.ExtraFiles = []*os.File{orders, tell}
	// A session of its own has no terminal, so that an interrupt typed at the user's does not reach the reaper.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		r.release()
		return nil, err
	}
	r.reaper = cmd
	return r, nil
}

func (r *run) release() {
	for _, f := range []*os.File{r.in, r.out, r.guard, r.told} {
		f.Close()
	}
}

// wait returns how the program ended, as its reaper tells it, once the reaper is gone. A reaper that was killed tells no end, and
// the program's group, which it had told, ends here.
func (r *run) wait() string {
	told := bufio.NewReader(r.told)
	how, err := told.ReadString('\n')
	group, none := strconv.Atoi(strings.TrimSuffix(how, "\n")) // none where the program never began
	if none == nil {
		how, err = told.ReadString('\n')
	}
	_, _ = io.Copy(io.Discard, told) // to its end, which is the reaper's: it has ended what the program left by then
	if err != nil {
		how = "its reaper was killed"
		if none == nil {
			_ = syscall.Kill(-group, syscall.SIGKILL)
		}
	}
	_ = r.reaper.Wait()
	return strings.TrimSuffix(how, "\n")
}

// kill has the reaper end the program and all it started, and ends a reaper that does not.
func (r *run) kill() {
	r.guard.Close()
	t := time.AfterFunc(r.within, func() { _ = r.reaper.Process.Kill() })
	defer t.Stop()
	<-r.done
}

// take reads what a pipe holds now, up to the length of b, and never waits.
func take(f *os.File, b []byte) int {
	c, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	n := 0
	_ = c.Read(func(fd uintptr) bool {
		for {
			if n, err = syscall.Read(int(fd), b); !errors.Is(err, syscall.EINTR) {
				return true
			}
		}
	})
	return max(n, 0)
}

// offer writes as much of s to a pipe as it has room for now, and never waits.
func offer(f *os.File, s string) {
	c, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = c.Write(func(fd uintptr) bool {
		for {
			if _, err := syscall.Write(int(fd), []byte(s)); !errors.Is(err, syscall.EINTR) {
				return true
			}
		}
	})
}
