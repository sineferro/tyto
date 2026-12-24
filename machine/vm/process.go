// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/internal/qemu/qmp"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// maxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const maxStderr = qemu.MaxStderr

// proc is one run of the program, with the ends of its two streams that are ours. The fields below the line belong to
// the VM's lock.
type proc struct {
	*qemu.Process
	start   uint64
	cmd     *exec.Cmd
	qmp     net.Conn // like console, nil where the streams could not be made
	console net.Conn

	offset  time.Duration // how far ahead of the node's time its RTC was started
	resets  uint64        // how many resets the machine had ordered of the start when the boot that runs began
	ordered uint64        // the same once the reset under way has happened, if one is
	turning chan struct{} // closed as the reset that was asked of the program happens; nil where none is under way

	client  *qmp.Client
	ours    bool          // the VM ended it, so its end is no loss
	off     bool          // its guest is off, or it is gone
	out     bool          // an order or Close took it out of the VM, so a word of it that Tell refused is owed no more
	stopped bool          // the VM stopped its guest, which has not been let go
	nothing bool          // its guest was given no devices and a copy of the variables, to find nothing to boot
	asked   bool          // its boot was asked something in the variables, where it stands until the firmware takes it
	taken   bool          // the firmware has been seen to start an entry
	ungiven bool          // its boot could not be given its request, as the variables were unusable
	noOrder bool          // nor the order written last
	setup   bool          // its boot was asked to open the firmware's setup, which has not been told
	look    lookout       // reads its console for the firmware's word on its boot
	drained chan struct{} // closed once its console was read to its end; nil where it is not read

	report *report // the port that its guest reads the machine's state on; nil where it has none

	down map[int]bool // the cards whose link it was given down, which the device lock holds

	rc      syscall.RawConn // our end of the console, for reading
	reading sync.Mutex      // held while a read of the console is taken, so that reads are taken in order
	theirs  *os.File        // the program's end of the console, which we keep to take back what its guest has not read
	typed   *typing         // what is typed at its console
}

// newProc makes the streams and the command of a run of path, and the files that the child inherits, which run closes: its ends
// of the streams, and more. One whose streams cannot be made fails as it is run, as one does that cannot be started.
func newProc(path string, args []string, stderr io.Writer, start uint64, more ...*os.File) (*proc, []*os.File) {
	q, children := qemu.New(path, args, stderr, more...)
	return &proc{Process: q, start: start, cmd: q.Cmd, qmp: q.Monitor, console: q.Console, theirs: q.Theirs}, children
}

// launch runs a process for start, let go once it has greeted unless it is to stay stopped.
func (v *VM) launch(start, resets uint64, b backend.Boot, stopped bool) {
	p, err := v.spawn(start, resets, b)
	if err != nil {
		return
	}
	v.give(p)
	if stopped {
		v.mu.Lock()
		p.stopped = true
		v.mu.Unlock()
		return
	}
	if err := p.client.Execute("cont"); err != nil {
		p.client.Close()
	}
}

var errShut = errors.New("vm: closed")

// spawn runs the program with the full command line and returns it once its monitor has greeted. A process that is to run
// the host, rather than prove the settings, is the VM's current one from the moment it is made, so that Close reaches it,
// and is lost, and no longer current, if it fails to start.
func (v *VM) spawn(start, resets uint64, b backend.Boot) (*proc, error) {
	host := start != proofStart
	var args []string
	var g given
	switch {
	case host && b.Nothing:
		// A copy, since the firmware strips the entries of devices that are not there from the variables it runs on. Where the
		// copy fails the program is given a file it cannot open, and is lost as any program that does not start is.
		none := filepath.Join(v.cfg.Directory, noneFile)
		v.st.mu.Lock()
		v.st.unmet = nil
		_ = v.st.copyTo(none)
		v.st.mu.Unlock()
		args = commandLine(runtime.GOOS, v.set.Code, none, nil, v.set.Memory, v.set.Processors, !v.set.NoSandbox)
	default:
		if host {
			g = v.provision(start, b)
		}
		args = append(commandLine(runtime.GOOS, v.set.Code, v.vars, v.disks, v.set.Memory, v.set.Processors,
			!v.set.NoSandbox),
			networkArgs(v.cards, v.cfg.Network)...)
		args = append(args, redirectArgs(v.cfg.Redirects, host)...)
	}
	if v.cfg.SecondPort {
		// The program numbers the ports in the order they are given.
		args = append([]string{"-serial", "null"}, args...)
	}
	args = append(append(args, identityArgs(v.cfg.Identity)...), ipmiArgs(v.cfg.IPMI, v.cfg.Directory)...)
	var offset time.Duration
	if v.cfg.RTC != nil {
		var at time.Time
		at, offset = v.cfg.RTC()
		v.mu.Lock()
		if host && v.rtcOf == start {
			offset = v.rtc
		}
		v.mu.Unlock()
		args = append(args, rtcArgs(at, offset)...)
	}
	var port *report
	var inherited []*os.File
	var unmade error
	if v.cfg.State != nil {
		args = append(args, reportArgs()...)
		port, inherited, unmade = newReport()
	}
	p, children := newProc(v.set.QEMU, args, qemu.Capped(&v.logMu, v.cfg.Log, maxStderr), start, inherited...)
	p.report = port
	if unmade != nil {
		p.Err = unmade
	}
	p.offset = offset
	p.resets, p.ordered = resets, resets
	p.nothing, p.asked, p.setup, p.ungiven, p.noOrder = b.Nothing, g.asked, g.setup, g.ungiven, g.noOrder
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		for _, f := range children {
			f.Close()
		}
		p.HangUp()
		port.close()
		return nil, errShut
	}
	if host {
		v.cur = p
	}
	v.mu.Unlock()
	v.goroutine(func() { p.Run(children) })
	if port != nil {
		v.goroutine(func() { <-p.Exited; port.close() })
		if host {
			v.goroutine(func() { port.tell(v.cfg.State, p.Exited) })
			v.goroutine(port.drop)
		}
	}
	fail := func() (*proc, error) {
		if host {
			v.lose(p)
		}
		v.end(p)
		v.mu.Lock()
		if v.cur == p {
			v.cur = nil
		}
		v.mu.Unlock()
		return nil, ErrStart
	}
	if <-p.Started; p.Err != nil {
		return fail()
	}
	rc, err := p.console.(syscall.Conn).SyscallConn()
	if err != nil {
		return fail()
	}
	v.mu.Lock()
	p.rc = rc
	if host {
		p.look.arm()
		p.typed = newTyping(p.theirs, v.tapTyped)
		p.drained = make(chan struct{})
	}
	v.mu.Unlock()
	if host {
		v.goroutine(func() { v.typeTo(p) })
	}
	v.goroutine(func() {
		v.read(p)
		if host {
			close(p.drained)
		}
	})
	c, err := qmp.New(v.tapConn(p), v.cfg.Clock, func(e qmp.Event) { v.event(p, e) })
	if err != nil {
		return fail()
	}
	v.mu.Lock()
	p.client = c
	ours := p.ours
	v.mu.Unlock()
	if ours {
		c.Close()
		<-c.Done()
		return nil, errShut
	}
	if host {
		v.goroutine(func() { v.watch(p) })
		if v.cfg.IPMI != nil {
			v.bridge(p)
		}
	}
	return p, nil
}

// end ends a process that was ours to end, and returns once it and its monitor's handler are gone.
func (v *VM) end(p *proc) {
	v.mu.Lock()
	p.ours = true
	c := p.client
	v.mu.Unlock()
	p.Kill()
	if c != nil {
		c.Close()
		<-c.Done() // a handler still in an event may read the variables, which are another VM's once Close frees the directory
	}
	v.lastWordsOf(p)
	p.HangUp()
	v.mu.Lock()
	asked, taken := p.asked, p.taken
	for _, s := range v.slots {
		if s.at == p {
			s.at = nil
		}
	}
	v.mu.Unlock()
	if p.start != proofStart {
		if asked {
			v.st.took(taken)
		}
		v.readBack(p.start)
	}
}

// watch ends a process whose monitor has broken, and tells that it is lost unless it was ours to end. The monitor breaks
// when the process goes, and when it stops answering, which leaves the process there to end.
func (v *VM) watch(p *proc) {
	<-p.client.Done()
	p.Kill()
	v.lastWordsOf(p)
	p.console.Close()
	v.lose(p)
}

func (v *VM) lose(p *proc) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	p.off, p.resets = true, p.ordered // a reset under way ends with the process
	v.push(told{act: machine.GuestOff{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets, Lost: true}, p: p})
}
