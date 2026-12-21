// SPDX-License-Identifier: BSD-3-Clause

// Package qemu runs an emulator program as a child of this process, for the packages that run a machine in one. A run has a
// monitor stream and a console stream that the child inherits as descriptors, so that no path is left to collide on or to
// leak, a process group of its own that a kill takes whole, and a bound on what is kept of its standard error. The child is
// started on an OS thread that is kept until the child is gone, since on Linux the kernel ends a child with the thread that
// started it.
package qemu

import (
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// MaxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const MaxStderr = 8 << 10

// stragglers bounds, on the wall clock, the wait for what still holds a program's standard error once it has ended: a process
// that left the program's group, which nothing of ours ends.
const stragglers = time.Second

// Process is one run of the program, with the ends of its two streams that are ours.
type Process struct {
	Cmd     *exec.Cmd
	Monitor net.Conn      // our end of the first stream, nil where the streams could not be made
	Console net.Conn      // our end of the second
	Theirs  *os.File      // the program's end of the console, which we keep to take back what its guest has not read
	Started chan struct{} // closed once the program is running or failed to
	Exited  chan struct{} // closed once it has been waited for
	Err     error         // of the streams or the start, valid once Started is closed

	killing sync.Once
	killed  chan struct{} // closed once its kill has been sent
}

// New makes the streams and the command of a run of path, and the child's ends of the streams, which Run closes. One whose
// streams cannot be made fails as it is run, as one does that cannot be started.
func New(path string, args []string, stderr io.Writer) (*Process, []*os.File) {
	cmd := exec.Command(path, args...) //nolint:gosec // the program is the one the user named
	cmd.Stderr = stderr
	cmd.SysProcAttr = attrs()
	cmd.WaitDelay = stragglers
	p := &Process{Cmd: cmd, Started: make(chan struct{}), killed: make(chan struct{}), Exited: make(chan struct{})}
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
	return p, cmd.ExtraFiles
}

// HangUp closes our ends of the streams.
func (p *Process) HangUp() {
	for _, c := range []net.Conn{p.Monitor, p.Console} {
		if c != nil {
			c.Close()
		}
	}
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
func (p *Process) Run(children []*os.File) {
	runtime.LockOSThread()
	if p.Err == nil {
		p.Err = p.Cmd.Start()
	}
	for _, f := range children {
		if f != p.Theirs {
			f.Close()
		}
	}
	close(p.Started)
	if p.Err == nil {
		<-p.killed
		_ = p.Cmd.Wait()
	}
	if p.Theirs != nil {
		p.Theirs.Close() // the console ends now for who reads it
	}
	close(p.Exited)
}

// Kill ends the program, with all of its process group, and returns once it is gone. It is for any number of callers.
func (p *Process) Kill() {
	<-p.Started
	if p.Err == nil {
		p.killing.Do(func() {
			_ = syscall.Kill(-p.Cmd.Process.Pid, syscall.SIGKILL)
			close(p.killed)
		})
	}
	<-p.Exited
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
