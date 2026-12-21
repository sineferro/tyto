// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/tyto/machine/vm/qmp"
)

// maxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const maxStderr = 8 << 10

// stragglers bounds, on the wall clock, the wait for what still holds a program's standard error once it has ended: a process
// that left the program's group, which nothing of ours ends.
const stragglers = time.Second

// proc is one run of the program, with the ends of its two streams that are ours. The fields below the line belong to
// the VM's lock.
type proc struct {
	start   uint64
	cmd     *exec.Cmd
	qmp     net.Conn // like console, nil where the streams could not be made
	console net.Conn
	started chan struct{} // closed once the program is running or failed to
	killing sync.Once
	killed  chan struct{} // closed once its kill has been sent
	exited  chan struct{} // closed once it has been waited for
	err     error         // of the streams or the start, valid once started is closed

	offset  time.Duration // how far ahead of the node's time its RTC was started
	resets  uint64        // how many resets the machine had ordered of the start when the boot that runs began
	ordered uint64        // the same once the reset under way has happened, if one is
	turning chan struct{} // closed as the reset that was asked of the program happens; nil where none is under way

	client  *qmp.Client
	ours    bool          // the VM ended it, so its end is no loss
	off     bool          // its guest is off, or it is gone
	stopped bool          // the VM stopped its guest, which has not been let go
	nothing bool          // its guest was given no devices and a copy of the variables, to find nothing to boot
	asked   bool          // its boot was asked something in the variables, where it stands until the firmware takes it
	taken   bool          // the firmware has been seen to start an entry
	ungiven bool          // its boot could not be given its request, as the variables were unusable
	noOrder bool          // nor the order written last
	setup   bool          // its boot was asked to open the firmware's setup, which has not been told
	look    lookout       // reads its console for the firmware's word on its boot
	drained chan struct{} // closed once its console was read to its end; nil where it is not read

	down map[int]bool // the cards whose link it was given down, which the device lock holds

	rc      syscall.RawConn // our end of the console, for reading
	reading sync.Mutex      // held while a read of the console is taken, so that reads are taken in order
	theirs  *os.File        // the program's end of the console, which we keep to take back what its guest has not read
	typed   *typing         // what is typed at its console
}

// newProc makes the streams and the command of a run of path, and the child's ends of the streams, which run closes. One
// whose streams cannot be made fails as it is run, as one does that cannot be started.
func newProc(path string, args []string, stderr io.Writer, start uint64) (*proc, []*os.File) {
	cmd := exec.Command(path, args...) //nolint:gosec // the program is the one the user named
	cmd.Stderr = stderr
	cmd.SysProcAttr = attrs()
	cmd.WaitDelay = stragglers
	p := &proc{start: start, cmd: cmd, started: make(chan struct{}), killed: make(chan struct{}),
		exited: make(chan struct{})}
	for _, ours := range []*net.Conn{&p.qmp, &p.console} {
		conn, theirs, err := pair()
		if err != nil {
			p.err = err
			break
		}
		*ours = conn
		cmd.ExtraFiles = append(cmd.ExtraFiles, theirs)
		p.theirs = theirs
	}
	return p, cmd.ExtraFiles
}

// hangUp closes our ends of the streams.
func (p *proc) hangUp() {
	for _, c := range []net.Conn{p.qmp, p.console} {
		if c != nil {
			c.Close()
		}
	}
}

// pair is a connected pair of stream sockets: one end for us, and one for the child to inherit.
func pair() (net.Conn, *os.File, error) {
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

// run starts the program and, once its kill has been sent, waits for it, on one thread that it keeps until the program is
// gone: the kernel ends a child with the thread that started it, and a goroutine that moved off its thread would take the
// program with it. A program that ends by itself is waited for no sooner: until then its number, which is its group's, is no
// other process's, so the kill reaches what is left of the group and nothing else.
func (p *proc) run(children []*os.File) {
	runtime.LockOSThread()
	if p.err == nil {
		p.err = p.cmd.Start()
	}
	for _, f := range children {
		if f != p.theirs {
			f.Close()
		}
	}
	close(p.started)
	if p.err == nil {
		<-p.killed
		_ = p.cmd.Wait()
	}
	if p.theirs != nil {
		p.theirs.Close() // the console ends now for who reads it
	}
	close(p.exited)
}

// kill ends the program, with all of its process group, and returns once it is gone. It is for any number of callers.
func (p *proc) kill() {
	<-p.started
	if p.err == nil {
		p.killing.Do(func() {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			close(p.killed)
		})
	}
	<-p.exited
}

// capped is a writer that keeps the first max bytes written to it, and is never full for its writer.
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
