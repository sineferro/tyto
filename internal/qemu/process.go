// SPDX-License-Identifier: BSD-3-Clause

// Package qemu runs an emulator program as a child of this process, for the packages that run a machine in one. A run has a
// monitor stream and a console stream that the child inherits as descriptors, so that no path is left to collide on or to
// leak, a process group of its own that a kill takes whole, and a bound on what is kept of its standard error. The child is
// started on an OS thread that is kept until the child is gone, since on Linux the kernel ends a child with the thread that
// started it. On a system whose kernel does not do that, the child is run under a reaper that ends its whole group when this
// process ends, even by a kill that cannot be caught. A reaper that is killed or stopped from outside is passed over by a kill
// from this process, which then ends the group itself; only one killed after this process has ended leaves the group running.
package qemu

import (
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/qemu/qmp"
)

// MaxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const MaxStderr = 8 << 10

// stragglers bounds, on the wall clock, the wait for what still holds a program's standard error once it has ended: a process
// that left the program's group, which nothing of ours ends.
const stragglers = time.Second

// lastWords bounds the wait for the rest of a console whose program has ended.
const lastWords = 2 * time.Second

// Sandbox is what the program's -sandbox option is given to run it under seccomp, which only Linux's program has: no
// obsolete system call, no new privilege, no child and no change of its own scheduling.
const Sandbox = "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"

// reaperWait bounds, on the wall clock, the wait of a kill for a reaper to end its program and itself, and then for a program
// whose reaper did not to be taken by whoever adopted it. The reaper's own work is a kill and a wait, so the bound is what
// the kernel may take to tear down a large guest on a loaded machine, with room to spare; past it the reaper is taken for
// stopped or wedged, and the kill does its work. It is a variable for the tests alone, which pass it in a moment.
var reaperWait = 5 * time.Second

// Process is one run of the program, with the ends of its two streams that are ours.
type Process struct {
	Cmd     *exec.Cmd
	Monitor net.Conn      // our end of the first stream, nil where the streams could not be made
	Console net.Conn      // our end of the second
	Theirs  *os.File      // the program's end of the console, which we keep to take back what its guest has not read
	Started chan struct{} // closed once the program is running or failed to
	Exited  chan struct{} // closed once it has been waited for
	Err     error         // of the streams or the start, valid once Started is closed
	Pid     int           // the program's process, which leads its group; valid once Started is closed with no Err

	// The write end of the reaper's guard, whose closing ends the program, and the read end of the pipe the reaper tells the
	// program's start on; nil without a reaper. Only Kill, Run once the reaper is gone, and HangUp close them: Run holds the
	// guard until then, so that the collector never closes it while the program runs.
	guard, told *os.File

	killing sync.Once
	killed  chan struct{} // closed once its kill has been sent
	drained chan struct{} // closed once its console has been read to its end
}

// New makes the streams and the command of a run of path. The child inherits its ends of the streams, and then more, from
// descriptor 5 on: files that are the run's to close from here. One whose streams cannot be made fails as it is run, as one
// does that cannot be started.
func New(path string, args []string, stderr io.Writer, more ...*os.File) *Process {
	return build(path, args, stderr, reaped, more...)
}

func build(path string, args []string, stderr io.Writer, reap bool, more ...*os.File) *Process {
	cmd := exec.Command(path, args...) //nolint:gosec // the program is the one the user named
	cmd.Stderr = stderr
	// A shell set up for capture holds a BMC's credentials in these, which are no business of the program's.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") })
	cmd.SysProcAttr = attrs(reap)
	cmd.WaitDelay = stragglers
	p := &Process{Cmd: cmd, Started: make(chan struct{}), killed: make(chan struct{}), drained: make(chan struct{}),
		Exited: make(chan struct{})}
	for _, ours := range []*net.Conn{&p.Monitor, &p.Console} {
		conn, theirs, err := Pair()
		if err != nil {
			p.Err = err
			break
		}
		*ours = conn
		cmd.ExtraFiles = append(cmd.ExtraFiles, theirs)
		p.Theirs = theirs
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, more...)
	if reap && p.Err == nil && cmd.Err == nil {
		p.Err = p.reap()
	}
	return p
}

// HangUp closes the streams and a reaper's pipes: all that a run that was never started holds. Of one that was, it is
// called once Kill has returned.
func (p *Process) HangUp() {
	for _, f := range p.Cmd.ExtraFiles {
		f.Close()
	}
	for _, c := range []net.Conn{p.Monitor, p.Console} {
		if c != nil {
			c.Close()
		}
	}
	p.guard.Close() // a nil file's close is a harmless error
	p.told.Close()
}

// Pair is a connected pair of stream sockets: one end for us, and one for the child to inherit.
func Pair() (net.Conn, *os.File, error) {
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	ours := os.NewFile(uintptr(fds[0]), "stream")
	defer ours.Close()
	conn, err := net.FileConn(ours)
	if err != nil {
		syscall.Close(fds[1])
		return nil, nil, err
	}
	return conn, os.NewFile(uintptr(fds[1]), "stream"), nil
}

// Run starts the program and, once its kill has been sent, waits for it, on one thread that it keeps until the program is
// gone: the kernel ends a child with the thread that started it, and a goroutine that moved off its thread would take the
// program with it. A program that ends by itself is waited for no sooner: until then its number, which is its group's, is no
// other process's, so the kill reaches what is left of the group and nothing else.
func (p *Process) Run() {
	runtime.LockOSThread()
	if p.Err == nil {
		p.Err = p.Cmd.Start()
	}
	for _, f := range p.Cmd.ExtraFiles {
		if f != p.Theirs {
			f.Close()
		}
	}
	started := p.Err == nil
	if started {
		p.Pid = p.Cmd.Process.Pid
		if p.told != nil {
			p.Pid, p.Err = told(p.told)
		}
	}
	close(p.Started)
	if started {
		if p.Err == nil {
			<-p.killed
		}
		_ = p.Cmd.Wait()
	}
	if p.Theirs != nil {
		p.Theirs.Close() // the console ends now for who reads it
	}
	if p.guard != nil {
		p.guard.Close()
	}
	close(p.Exited)
}

// Kill ends the program, with all of its process group, and returns once it is gone. It is for any number of callers. A
// reaper is told by its guard, and ends with what it runs; one that a signal ended, or that has not ended within
// reaperWait, is passed over, and the program then counts as gone once its adopter has taken it or reaperWait has passed
// again.
func (p *Process) Kill() {
	<-p.Started
	if p.Err == nil {
		p.killing.Do(p.kill)
	}
	<-p.Exited
}

// Drain runs read, which takes the console to its end. A program that started and is to be ended by Finish has it called once.
func (p *Process) Drain(read func()) {
	defer close(p.drained)
	read()
}

// Finish ends the program and the client of its monitor, nil where it has none, and hangs up. It returns once the client has
// given its handler the last event, so it is not for the handler to call, and once what the program wrote last to its console
// has been read, or a bound on clk has passed: the console ends with the program, unless a process that it left elsewhere
// holds it open. It is for any number of callers.
func (p *Process) Finish(clk clock.Clock, client *qmp.Client) {
	if client != nil {
		client.Close()
	}
	p.Kill()
	if client != nil {
		<-client.Done()
	}
	if p.Err == nil {
		t := clk.NewTimer(lastWords)
		defer t.Stop()
		select {
		case <-p.drained:
		case <-t.C():
		}
	}
	p.HangUp()
}

func (p *Process) kill() {
	if p.guard == nil {
		_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
		close(p.killed)
		return
	}
	p.guard.Close()
	close(p.killed)
	bound := time.NewTimer(reaperWait)
	defer bound.Stop()
	select {
	case <-p.Exited:
		if ws, ok := p.Cmd.ProcessState.Sys().(syscall.WaitStatus); ok && !ws.Signaled() {
			return // the reaper ended by itself, as it does once it has waited for the program
		}
	case <-bound.C:
	}
	// The reaper was killed from outside, or is stopped or wedged, and the program may run on. Until someone waits for the
	// program its number is no other process's, and the group's number is no other group's while any process of it is left:
	// a stopped reaper has not waited for it, nor has one that was killed, though whoever adopted it may have since, which
	// is the one way, besides a reaper that ends just as the bound passes, that this kill reaches a group of another's.
	_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
	_ = p.Cmd.Process.Signal(syscall.SIGKILL)
	<-p.Exited
	// The program is now no child of ours, so nothing tells of its end: it is gone once its adopter has waited for it.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	bound.Reset(reaperWait)
	for syscall.Kill(p.Pid, 0) == nil {
		select {
		case <-tick.C:
		case <-bound.C:
			return
		}
	}
}

// Quote doubles the commas of a value of an option, which is how the option's own syntax takes one.
func Quote(s string) string { return strings.ReplaceAll(s, ",", ",,") }

// Capped is a writer that keeps the first max bytes written to it, under mu, and is never full for its writer.
func Capped(mu *sync.Mutex, w io.Writer, max int) io.Writer { return &capped{mu, w, max} }

type capped struct {
	mu   *sync.Mutex
	w    io.Writer
	left int
}

func (c *capped) Write(b []byte) (int, error) {
	n := len(b)
	b = b[:min(n, c.left)]
	c.left -= len(b)
	if len(b) > 0 {
		c.mu.Lock()
		_, _ = c.w.Write(b)
		c.mu.Unlock()
	}
	return n, nil
}
