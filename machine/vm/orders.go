// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/machine/backend"
)

// Do carries out one order, and returns once it has been. It is for one caller at a time, and does nothing once the VM
// is closed.
func (v *VM) Do(o backend.Order) {
	v.ord <- struct{}{}
	defer func() { <-v.ord }()
	if v.isClosed() {
		return
	}
	switch o.Op {
	case backend.Start:
		v.begin(o.Start, o.Boot, o.Attached)
	case backend.Kill:
		v.stop(o.Start)
	case backend.Reset:
		if o.Start != proofStart {
			v.reset(o)
		}
	case backend.Dark:
		v.darken()
	case backend.Lit:
		v.lighten()
	case backend.Lapse:
		v.mu.Lock()
		v.lapse(o.Asked)
		v.mu.Unlock()
	case backend.Media, backend.Cable, backend.Part:
		if v.current(o.Start) {
			v.attach(o.Attached)
		}
	case backend.Press:
		v.ask(o.Start, "system_powerdown")
	case backend.NMI:
		v.ask(o.Start, "inject-nmi")
	case backend.Pause:
		v.hold(o.Start, true)
	case backend.Resume:
		v.hold(o.Start, false)
	case backend.Type:
		v.typeText(o.Start, o.Data)
	}
	v.mu.Lock()
	v.orders++
	if o := v.owed; o != nil {
		v.owed = nil
		v.push(*o)
	}
	v.mu.Unlock()
}

// launches is the launch of a host that is under way, if any, and the last start that is to be killed. Its lock is a leaf, and
// apart from the VM's, which is held for longer.
type launches struct {
	mu     sync.Mutex
	doomed uint64
	start  uint64
	cancel context.CancelFunc // nil for none
}

// begins gives the context of the launch of start, which ends as the VM does or as a kill of the start waits, and what ends it
// once the program has greeted.
func (l *launches) begins(base context.Context, start uint64) (context.Context, func()) {
	ctx, cancel := context.WithCancel(base)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.start, l.cancel = start, cancel
	if start <= l.doomed {
		cancel()
	}
	return ctx, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.cancel = nil
		cancel()
	}
}

// Doom implements [backend.Doomer]: the launch of the start, or of an older one, ends without a greeting to wait for.
func (v *VM) Doom(start uint64) {
	l := &v.launching
	l.mu.Lock()
	defer l.mu.Unlock()
	l.doomed = max(l.doomed, start)
	if l.cancel != nil && l.start <= start {
		l.cancel()
	}
}

// current says whether start is the one that runs, or the last that was killed.
func (v *VM) current(start uint64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return start == v.number
}

// next takes the process that runs out of the VM, for the order that ends or replaces it, and the launch that waits.
func (v *VM) next() *proc {
	p := v.cur
	if p != nil {
		p.out = true
	}
	v.cur, v.owed, v.held = nil, nil, false
	if v.pend != nil {
		close(v.pend.stop)
		v.pend = nil
	}
	return p
}

func (v *VM) begin(start uint64, b backend.Boot, att backend.Attached) {
	v.mu.Lock()
	if start <= v.number {
		v.mu.Unlock()
		return
	}
	v.number = start
	v.power(true)
	v.unwant()
	old, held := v.next(), v.holds
	v.held = held
	v.mu.Unlock()
	if old != nil {
		v.end(old)
	}
	v.attach(att)
	if held {
		v.logOrder(stillHeld)
		return
	}
	v.boot(start, 0, b, nil)
}

const stillHeld = "the host is held still, which was started or reset by another than the program"

func (v *VM) stop(start uint64) {
	v.mu.Lock()
	if start < v.number {
		v.mu.Unlock()
		return
	}
	v.number = start
	v.power(false)
	v.unwant()
	old := v.next()
	v.mu.Unlock()
	if old != nil {
		v.end(old)
	}
	v.dropAll()
}

// reset resets the guest of the order's start, which then has been through as many resets as that says. It returns once the
// program tells that it has, so that no other order comes between the two, or once the wait for that is up, after which the
// reset is taken to have happened: a program that tells of none must not have its guest's words refused for good. A guest whose
// boot is given what the process it has was not given is run by a new process: the program takes its variables, its devices,
// their addresses and the identity of the machine only as it starts. The reset that a wanted one is starts from what that says,
// and no other does. A computer that the program holds has no guest after it.
func (v *VM) reset(o backend.Order) {
	start, resets, b := o.Start, o.Resets, o.Boot
	if v.current(start) {
		v.attach(o.Attached)
		if p, _ := v.live(); p != nil {
			v.pull(p, true) // what is asked for before the reset goes with it
		}
	}
	written, identity, cards := v.st.given(), v.identity(), addresses(v.addressed())
	v.mu.Lock()
	if start != v.number {
		v.mu.Unlock()
		return
	}
	var d *directBoot
	switch w := v.want; {
	case w != nil && w.ask == o.Asked:
		d, v.want = w.boot, nil
	case v.holds:
		p := v.next()
		v.held = true
		v.mu.Unlock()
		if p != nil {
			v.end(p)
		}
		v.logOrder(stillHeld)
		return
	case o.Asked != 0 && v.held: // it was asked for before the order that holds the computer, which stands
		v.mu.Unlock()
		return
	}
	p := v.cur
	if p != nil && !p.off && d == nil && !p.replaced(b, written, identity, cards) {
		stopped, turned := p.stopped, make(chan struct{})
		p.stopped, p.ordered, p.turning, p.ungiven = false, resets, turned, false
		v.mu.Unlock()
		p.typed.clear()
		_ = v.exec(p, "system_reset")
		t := v.cfg.Clock.NewTimer(resetWait)
		select {
		case <-turned:
		case <-p.client.Done():
		case <-t.C():
		}
		t.Stop()
		p.settle(make([]byte, readBuffer), func(b []byte) { v.output(p, b) }, func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if p.turning != nil {
				v.turn(p)
			}
		})
		v.mu.Lock()
		if !p.off || p.resets == resets {
			stopped = stopped || p.halted // it is told in order, before the reset
			p.halted = false
			v.mu.Unlock()
			if stopped {
				_ = v.exec(p, "cont")
				v.runs(p, true)
			}
			return
		}
	}
	v.next()
	v.mu.Unlock()
	if p != nil {
		v.end(p)
	}
	v.boot(start, resets, b, d)
	d.drop()
}

// replaced says whether the boot b needs a new process of the guest p runs in, the VM's lock held: a request is to be put in the
// store, or an order that it has not got, or what the process lacks or has too much of; or what an earlier request put in the
// store stands there still, as the firmware has not been seen to take it; or the identity of the machine or the address of a
// card is another than the process was given; or it was started from a kernel, which it would load again.
func (p *proc) replaced(b backend.Boot, written uint64, identity []string, cards []byte) bool {
	return p.direct || b.Target != "" || b.Written != written || b.Nothing != p.nothing || p.asked && !p.taken ||
		!slices.Equal(identity, p.identity) || !p.nothing && !bytes.Equal(cards, p.cards)
}

// turn has p be in the boot that its reset began, the lock held: the lookout looks afresh, and the guest's words are of that
// boot. A guest that turned off ahead of the reset is in no boot, and the order that asked the reset starts it again.
func (v *VM) turn(p *proc) {
	p.look.arm()
	if p.turning == nil {
		return
	}
	close(p.turning)
	p.turning = nil
	if !p.off {
		p.resets = p.ordered
	}
}

// ask gives a guest that runs a command that does something only to a guest that runs.
func (v *VM) ask(start uint64, command string) {
	v.mu.Lock()
	p := v.cur
	ok := start == v.number && p != nil && !p.off
	v.mu.Unlock()
	if ok {
		_ = v.exec(p, command)
	}
}

// hold stops the guest that runs, or lets it go, and does nothing where it is as asked. A launch that waits for its images
// launches its guest as the last of these asked.
func (v *VM) hold(start uint64, stop bool) {
	v.mu.Lock()
	p := v.cur
	if start == v.number && p == nil && v.pend != nil {
		v.pend.stopped = stop
	}
	ok := start == v.number && p != nil && !p.off && p.stopped != stop
	tells := ok && stop && !p.halted // the program tells of no stop where the guest does not run
	if ok {
		p.stopped = stop
		if tells {
			p.halts++
		}
	}
	v.mu.Unlock()
	if !ok {
		return
	}
	if err := v.exec(p, map[bool]string{true: "stop", false: "cont"}[stop]); errors.Is(err, qmp.ErrRefused) {
		v.mu.Lock()
		p.stopped = !stop
		if tells && p.halts > 0 { // nor of one that it refused
			p.halts--
		}
		v.mu.Unlock()
		return
	}
	v.runs(p, !stop)
}

// typeText has the guest that runs read text at its console, as far as it reads.
func (v *VM) typeText(start uint64, text string) {
	v.mu.Lock()
	p := v.cur
	ok := start == v.number && p != nil && !p.off
	v.mu.Unlock()
	if ok {
		p.typed.add(text)
	}
}

// exec runs a command of the monitor. What it fails with is not the order's to answer: a monitor that broke is a loss, which
// watch tells, and one that refused leaves the guest as it was.
func (v *VM) exec(p *proc, command string) error {
	v.mu.Lock()
	c := p.client
	v.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Run(v.base, command, nil)
}
