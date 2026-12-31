// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sineferro/libhootl/pcie/pci"
	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// maxStderr bounds what is kept of a program's standard error: it is for finding why one did not start.
const maxStderr = child.MaxStderr

// proc is one run of the program. The fields below the line belong to the VM's lock.
type proc struct {
	*child.Process // nil where the program was not started
	start          uint64

	boot     backend.Boot
	identity []string // the arguments that it was given for the identity of the machine
	cards    []byte   // the addresses of its cards, none where it was started with nothing

	offset  time.Duration // how far ahead of the node's time its RTC was started
	moved   time.Duration // how far its RTC is from there since, as its monitor last said; VM.mu guards it
	resets  uint64        // how many resets the machine had ordered of the start when the boot that runs began
	ordered uint64        // the same once the reset under way has happened, if one is
	turning chan struct{} // closed as the reset that was asked of the program happens; nil where none is under way

	client  *qmp.Client
	ours    bool    // the VM ended it, so its end is no loss
	off     bool    // its guest is off, or it is gone
	out     bool    // an order or Close took it out of the VM, so a word of it that Tell refused is owed no more
	stopped bool    // the VM stopped its guest, which has not been let go
	halts   int     // how many stops the VM asked for that the program has not told of
	halted  bool    // the program stopped its guest by itself
	nothing bool    // its guest was given no devices and a copy of the variables, to find nothing to boot
	asked   bool    // its boot was asked something in the variables, where it stands until the firmware takes it
	taken   bool    // the firmware has been seen to start an entry
	ungiven bool    // its boot could not be given its request, as the variables were unusable
	noOrder bool    // nor the order written last
	direct  bool    // its guest starts from the kernel of an order, and it ends at the guest's reset
	went    bool    // its guest was let go
	again   bool    // that guest reset itself, and is to be started from its disk
	setup   bool    // its boot was asked to open the firmware's setup, which has not been told
	look    lookout // reads its console for the firmware's word on its boot

	few *fewWarnings // what its standard error passes

	report *report // the port that its guest reads the machine's state on; nil where it has none

	fittings []*fitting    // the devices of the slots with a part
	stir     chan struct{} // has the goroutine that tends them look
	askable  time.Time     // when its guest will have run for long enough to be asked for one; zero until it is let go
	pulling  sync.Mutex    // held as some go in or are asked back, which a reset comes after; before the VM's lock

	down map[int]bool // the cards whose link it was given down, which the device lock holds

	rc      syscall.RawConn // our end of the console, for reading; nil where the program was not started
	reading sync.Mutex      // held while a read of the console is taken, so that reads are taken in order
	typed   *typing         // what is typed at its console
}

// run starts the program of p, and reads its console from then on.
func (v *VM) run(p *proc, c child.Command) error {
	ready, drained := make(chan struct{}), make(chan struct{})
	c.Drain = func(*child.Process) {
		defer close(drained)
		<-ready
		if p.rc != nil {
			v.read(p)
		}
	}
	proc, err := qemu.Start(c)
	if err != nil {
		return err
	}
	p.Process = proc
	if p.start != proofStart {
		p.typed = newTyping(p.Theirs, v.tapTyped)
	}
	p.rc, err = p.Console.(syscall.Conn).SyscallConn()
	close(ready)
	v.goroutine(func() { <-drained })
	if port := p.report; port != nil {
		v.goroutine(func() { <-p.Done(); port.close() })
		if p.start != proofStart {
			v.goroutine(func() { port.tell(v.cfg.State, p.Done()) })
			v.goroutine(port.drop)
		}
	}
	return err
}

// launch runs a process for start, let go once it has greeted unless it is to stay stopped, from d where that is given.
func (v *VM) launch(start, resets uint64, b backend.Boot, d *directBoot, stopped bool) {
	p, err := v.spawn(start, resets, b, d)
	if err != nil {
		return
	}
	v.give(p)
	if len(p.fittings) > 0 {
		v.goroutine(func() { v.tend(p) })
	}
	if stopped {
		v.mu.Lock()
		p.stopped = true
		v.mu.Unlock()
		return
	}
	if err := p.client.Run(v.base, "cont", nil); err != nil {
		p.client.Close()
	} else {
		v.mu.Lock()
		p.went = true
		v.mu.Unlock()
	}
	v.runs(p, true)
}

var errShut = errors.New("vm: closed")

// spawn runs the program with the full command line and returns it once its monitor has greeted. A process that is to run
// the host, rather than prove the settings, is the VM's current one from the moment it runs, so that Close reaches it, and is
// lost, and no longer current, if it does not greet. A Close that comes before it runs finds none, so it is ended here, as one
// is whose start is to be killed before it has greeted.
func (v *VM) spawn(start, resets uint64, b backend.Boot, d *directBoot) (*proc, error) {
	host := start != proofStart
	ctx := v.base
	if host {
		var done func()
		ctx, done = v.launching.begins(ctx, start)
		defer done()
	}
	if b.Nothing {
		d = nil
	}
	asked := b
	if d != nil {
		b.Target, b.Next = "", ""
	}
	var args []string
	var g given
	var unmade error    // what the program is not run for
	var unserved string // the slots that it is not run for
	var fits []*fitting
	var with Slots
	switch {
	case host && b.Nothing:
		// A copy, since the firmware strips the entries of devices that are not there from the variables it runs on. Where the
		// copy fails the program is given a file it cannot open, and is lost as any program that does not start is.
		none := filepath.Join(v.cfg.Directory, noneFile)
		v.st.mu.Lock()
		v.st.unmet = nil
		if v.st.copyTo(none) != nil {
			v.st.unmet = []string{NoStore}
		}
		v.st.mu.Unlock()
		args = v.set.commandLine(none, nil)
	default:
		if host {
			ask := b
			if d != nil {
				ask.Target = setupTarget // where the firmware goes in place of the disk if it refuses the kernel
			}
			g = v.provision(start, ask)
		}
		args = append(v.set.commandLine(v.vars, v.disks),
			networkArgs(slices.Concat(v.cards, v.cfg.Unlisted), v.cfg.Network, v.cfg.Directory, v.closing)...)
		args = append(args, redirectArgs(v.cfg.Redirects, host)...)
		if host {
			fits, with = v.fit()
			v.introduceAll(ctx, fits, with)
		}
		args = append(args, v.cfg.Slots.args(v.set.Memory, with)...)
		if host {
			v.st.mu.Lock()
			if unserved = v.slotsUnserved(with); unserved != "" {
				unmade = errUnserved
			}
			v.st.mu.Unlock()
		}
	}
	// A machine has two serial ports. The program numbers them in the order they are given, and a Linux whose console is one
	// that is not there can stop for good as it starts.
	if other := []string{"-serial", "null"}; v.cfg.SecondPort {
		args = append(other, args...)
	} else {
		args = append(args, other...)
	}
	identity := v.identity()
	args = append(append(args, identity...), ipmiArgs(v.cfg.IPMI, architectures[v.set.Architecture].kcs, v.cfg.Directory)...)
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
	args = append(args, d.args()...)
	console, ports := v.cfg.Console, slices.Clone(v.cfg.Ports)
	if !host { // where nobody listens: who is at the other end sees no guest that comes and goes
		if console != "" {
			console = os.DevNull
		}
		for i := range ports {
			ports[i].Socket = os.DevNull
		}
	}
	args = append(args, portArgs(v.cfg.State != nil, console, ports)...)
	if !host {
		args = append(args, v.layout.args(nil)...)
	} else if !b.Nothing { // last, as the program puts a device that names no bus on the root that it was given last
		var gone map[pci.Address]bool
		if v.cfg.Gone != nil {
			gone = v.cfg.Gone()
		}
		args = append(args, v.layout.args(gone)...)
	}
	var port *report
	var inherited []*os.File
	if v.cfg.State != nil {
		var err error
		port, inherited, err = newReport()
		unmade = errors.Join(unmade, err)
	}
	few := &fewWarnings{to: child.Capped(&v.logMu, v.cfg.Log, maxStderr)}
	p := &proc{start: start, stir: make(chan struct{}, 1), report: port, few: few, fittings: fits, offset: offset,
		identity: identity}
	if !b.Nothing {
		v.mu.Lock()
		p.cards = addresses(v.cards)
		v.mu.Unlock()
	}
	p.boot, p.direct = b, d != nil
	p.resets, p.ordered = resets, resets
	p.nothing, p.asked, p.setup, p.noOrder = b.Nothing, g.asked, g.setup, g.noOrder
	p.ungiven = g.ungiven && !p.direct || asked.Target != b.Target
	if host {
		p.look.kernel = p.direct
		p.look.arm()
	}
	failed, closed := unmade, v.isClosed() || ctx.Err() != nil
	if failed == nil && !closed {
		failed = v.run(p, child.Command{Path: v.set.QEMU, Args: args, Stderr: few, Files: inherited})
	} else {
		for _, f := range inherited {
			f.Close()
		}
	}
	if p.Process == nil {
		port.close()
	}
	if closed {
		v.end(p)
		return nil, errShut
	}
	v.mu.Lock()
	closed = v.closed
	if host && failed == nil && !closed {
		v.cur = p
	}
	v.mu.Unlock()
	if closed {
		v.end(p)
		return nil, errShut
	}
	drop := func() {
		v.end(p)
		v.mu.Lock()
		if v.cur == p {
			v.cur = nil
		}
		v.mu.Unlock()
	}
	fail := func(err error, cause string) (*proc, error) {
		if host {
			v.finish(p)
			switch {
			case unserved != "":
				cause = unserved
			case unmade == nil:
				cause = cmp.Or(v.nameSlots(p), cause)
			}
			v.lose(p, cause)
		}
		drop()
		if p.few.held {
			err = errHeld
		}
		return nil, err
	}
	if failed != nil {
		return fail(ErrNoQEMU, notRun)
	}
	if host {
		v.goroutine(func() { v.typeTo(p) })
	}
	c, err := qmp.New(ctx, v.tapConn(p), qmp.Options{Clock: v.cfg.Clock, Handler: func(e qmp.Event) { v.event(p, e) }})
	if err != nil && ctx.Err() != nil { // nobody waits for it any more, so it is not lost
		drop()
		return nil, errShut
	}
	if errors.Is(err, qmp.ErrLate) {
		return fail(ErrLate, ungreeted)
	}
	if err != nil {
		return fail(ErrStart, endedEarly)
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

// The causes of a loss that are known without a slot.
const (
	notRun      = "its program could not be run"
	ungreeted   = "its program did not greet in time, and was ended"
	endedEarly  = "its program ended, or failed, before it greeted"
	unanswering = "its program did not answer in time, and was ended"
)

// slotsUnserved is the cause of a loss for those of slots that have a socket at which no program listens, none where there is no
// such slot, the store's lock held. Unmet names each too: QEMU ends for it, and says so only in words of its own.
func (v *VM) slotsUnserved(slots Slots) string {
	var causes []string
	for _, n := range slices.Sorted(maps.Keys(slots)) {
		slot := slots[n]
		absent := slot.absent()
		if len(absent) == 0 {
			continue
		}
		v.st.unmet = append(v.st.unmet, slotWithout(n, slot.Functions.Count, absent))
		more := ""
		if len(absent) > 1 {
			more = fmt.Sprintf(", nor for %d more of its %d virtual functions", len(absent)-1, slot.Functions.Count)
		}
		causes = append(causes, fmt.Sprintf("slot %d: no program listens at %q%s", n, slot.sockets()[absent[0]], more))
	}
	return strings.Join(causes, "; ")
}

// mayHang adds to a cause that the program at one of slots may be behind it. QEMU waits for one that is there and does not
// answer, and meanwhile neither greets nor answers itself.
func mayHang(slots Slots) string {
	var names []string
	for _, n := range slices.Sorted(maps.Keys(slots)) {
		names = append(names, fmt.Sprintf("slot %d", n))
	}
	return ": the program at a slot may hang (" + strings.Join(names, ", ") + ")"
}

// nameSlots names the slots without a program where p, which had them, is about to be told lost, and gives the cause that they
// are. The store's lock is held from before p is looked at, so that no word comes after the next start has cleared them.
func (v *VM) nameSlots(p *proc) string {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	v.mu.Lock()
	lost, slots := !p.ours && !p.off && !p.nothing, v.fitted(p)
	v.mu.Unlock()
	if !lost {
		return ""
	}
	return v.slotsUnserved(slots)
}

var errUnserved = errors.New("vm: no program at a slot's socket")

// end ends a process that was ours to end, and returns once it and its monitor's handler are gone: a handler still in an event
// may read the variables, which are another VM's once Close frees the directory.
func (v *VM) end(p *proc) {
	v.mu.Lock()
	p.ours = true
	v.mu.Unlock()
	v.finish(p)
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

// finish ends a process, if there is one, and returns once the log has the last that it wrote.
func (v *VM) finish(p *proc) {
	v.mu.Lock()
	c := p.client
	v.mu.Unlock()
	if p.Process != nil {
		p.Finish(v.cfg.Clock, c)
	}
	p.few.flush()
}

// watch ends a process whose monitor has broken, and tells that it is lost unless it was ours to end. The monitor breaks
// when the process goes, and when it stops answering, which leaves the process there to end.
func (v *VM) watch(p *proc) {
	<-p.client.Done()
	v.finish(p)
	cause := v.nameSlots(p)
	if cause == "" && p.client.Unanswered() {
		cause = unanswering
	}
	v.lose(p, cause)
}

// lose tells that p is lost, for the cause, where that is known. One that ended before its guest was let go, for no cause but the
// kernel that it was given, leaves the computer held: a machine whose boot loader is given what is no kernel stays on.
func (v *VM) lose(p *proc, cause string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	if p.direct && !p.went && (cause == "" || cause == endedEarly) {
		if p.out {
			return
		}
		p.off, v.held = true, true
		v.active++
		go func() {
			v.logOrder("the host is held, as its program ended with the files that it was given")
			v.ended()
		}()
		return
	}
	silent := cause == ungreeted || cause == endedEarly || cause == unanswering
	if slots := v.fitted(p); silent && len(slots) > 0 && !p.nothing {
		cause += mayHang(slots)
	}
	p.off, p.resets = true, p.ordered // a reset under way ends with the process
	v.push(told{act: machine.GuestOff{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets, Lost: true,
		Cause: cause}, p: p})
}
