// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"io"
	"slices"
	"time"

	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/machine"
)

// told is what waits for Tell: a word of the guest, or, where act is nil, console text of the process.
type told struct {
	act  machine.Act
	text []byte
	p    *proc        // nil for a reset that is wanted
	want *wantedReset // for which act asks the machine
}

// event takes an event of the monitor of p. A reset or a shutdown is taken after all the text that the console holds now, which
// came before it, and a reset has the lookout look afresh for what comes after: the two streams have no order between them, and
// this is the one that the VM gives them. Text of the new boot that came ahead of the event is counted as the old boot's, so
// that a handover that is readable before the event is taken would be missed, which a firmware is far too slow for.
//
// While a reset that the machine ordered is under way, the first reset told, whoever's, is taken as it: the program tells of
// one where a guest resets itself in the same moment, and where it tells of both the second only has the lookout look again.
//
// The run that proves the settings is held stopped, so an event of its monitor is a malfunction, and is dropped.
func (v *VM) event(p *proc, e qmp.Event) {
	if p.start == proofStart {
		return
	}
	if e.Name != "RESET" && e.Name != "SHUTDOWN" {
		v.handle(p, e)
		return
	}
	p.settle(make([]byte, readBuffer), func(b []byte) { v.output(p, b) }, func() {
		if e.Name == "RESET" {
			v.mu.Lock()
			ordered := p.turning != nil
			v.turn(p)
			v.mu.Unlock()
			if ordered {
				return
			}
		}
		v.handle(p, e)
	})
}

// handle takes an event of a process's monitor: its guest's own shutdown or reset, its setting its RTC,
// and a stop.
func (v *VM) handle(p *proc, e qmp.Event) {
	switch e.Name {
	case "RTC_CHANGE":
		v.clockSet(p, e.Data)
		return
	case "DEVICE_DELETED":
		v.deletedEvent(p, e.Data)
		return
	case "STOP":
		v.halt(p)
		return
	case "RESUME":
		v.mu.Lock()
		p.halted = false
		v.mu.Unlock()
		return
	case "VSERPORT_CHANGE":
		p.report.event(e.Data)
		return
	}
	var data struct {
		Guest  bool
		Reason string
	}
	if json.Unmarshal(e.Data, &data) != nil || !data.Guest {
		return
	}
	if e.Name == "RESET" {
		v.readBack(p.start)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	switch reset := p.direct && data.Reason == "guest-reset"; {
	case e.Name == "SHUTDOWN" && reset:
		p.off, p.again = true, true
		v.push(told{act: machine.GuestReset{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets}, p: p})
		v.active++
		go func() { v.again(p); v.ended() }()
	case e.Name == "SHUTDOWN":
		p.off = true
		v.push(told{act: machine.GuestOff{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets}, p: p})
	case e.Name == "RESET":
		p.typed.clear()
		v.push(told{act: machine.GuestReset{Computer: v.cfg.Computer, Start: p.start, Resets: p.resets}, p: p})
	}
}

// halt takes that the guest of p was stopped. The program does that by itself where KVM gives up on the guest, or a disk fails.
func (v *VM) halt(p *proc) {
	v.mu.Lock()
	asked := p.halts > 0
	if asked {
		p.halts--
	}
	p.halted = !asked && !p.off && !p.ours
	say := p.halted
	v.mu.Unlock()
	if say {
		v.logMu.Lock()
		defer v.logMu.Unlock()
		_, _ = io.WriteString(v.cfg.Log, "the program stopped the guest by itself, as it does after an error of KVM or of a disk"+
			": the guest goes on once the computer is reset\n")
	}
}

// push queues a word for Tell, the lock held. Past the bound a reset goes: the guest that resets in a loop while the
// machine is away has nothing more to say with the later ones. So does a word of the firmware's boot, but the oldest of them,
// for the last is the one of the boot that goes on. The console text that waits is no word and is bounded on its own. A
// set of the clock takes the place of one still waiting from the same process, which it says all of, and an order of the
// boot read back takes the place of one still waiting of the same start, as the store holds only the last.
func (v *VM) push(t told) {
	full := v.words() >= maxTold
	switch t.act.(type) {
	case machine.GuestReset:
		if full {
			return
		}
	case machine.GuestBoot:
		if full {
			i := slices.IndexFunc(v.queue, func(w told) bool { _, boot := w.act.(machine.GuestBoot); return boot })
			if i < 0 {
				return
			}
			v.queue = slices.Delete(v.queue, i, i+1)
		}
	}
	switch a := t.act.(type) {
	case machine.GuestClock:
		v.queue = slices.DeleteFunc(v.queue, func(w told) bool {
			_, again := w.act.(machine.GuestClock)
			return again && w.p == t.p
		})
	case machine.GuestOrder:
		v.queue = slices.DeleteFunc(v.queue, func(w told) bool {
			was, again := w.act.(machine.GuestOrder)
			return again && was.Start == a.Start
		})
	}
	v.queue = append(v.queue, t)
	v.cond.Broadcast()
}

// words is how many words of the guest wait for Tell, the lock held.
func (v *VM) words() int {
	n := 0
	for _, t := range v.queue {
		if t.act != nil {
			n++
		}
	}
	return n
}

// teller is the one goroutine that calls Tell, so that words reach the machine in the order they came.
func (v *VM) teller() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for {
		for len(v.queue) == 0 && !v.closed {
			v.cond.Wait()
		}
		if v.closed {
			return
		}
		t := v.queue[0]
		if t.act == nil {
			v.say1(t)
			continue
		}
		v.queue = v.queue[1:]
		if t.want != nil && v.want != t.want {
			continue // a newer order took its place, or the computer went off
		}
		seen := v.orders
		r := v.tell(t.act)
		if t.want != nil {
			if r.Outcome != machine.Applied || r.Constraint != "" && r.Constraint != machine.InTransition {
				v.lapse(t.want.ask)
			}
			continue
		}
		if _, off := t.act.(machine.GuestOff); !off || r.Outcome != machine.Refused || r.Constraint != busy {
			continue
		}
		switch {
		case t.p.out: // an order ended the process while Tell was away
		case v.orders != seen: // an order carried out meanwhile has not seen this word
			v.push(t)
		default:
			v.owed = &t
		}
	}
}

// say1 tells the machine the first of the text at the front of the queue, as much of it as one word holds, which it takes
// out, and returns with the lock held again.
func (v *VM) say1(t told) {
	n := min(len(t.text), maxWrote)
	text := string(t.text[:n])
	if n == len(t.text) {
		v.queue = v.queue[1:]
	} else {
		v.queue[0].text = t.text[n:]
	}
	v.waits -= n
	v.tell(machine.GuestWrote{Computer: v.cfg.Computer, Start: t.p.start, Text: text})
}

// tell tells the machine act, with the lock let go meanwhile.
func (v *VM) tell(act machine.Act) machine.Result {
	v.telling = true
	v.cond.Broadcast()
	v.mu.Unlock()
	r := v.cfg.Tell(act)
	v.mu.Lock()
	v.telling = false
	v.cond.Broadcast()
	return r
}

// setStep is the least move of an RTC that is a guest's setting it.
const setStep = 2 * time.Second

// clockSet takes an RTC_CHANGE of a process's monitor, whose data say how far the new RTC is from the one the process was
// started with, and tells the machine how far it is from the node's time. What is not a whole number of seconds within the
// bound is no set, nor is a move of under setStep from where the RTC was: a firmware writes it back at each boot, up to a
// second late, and what is lost so adds up only until the next process.
func (v *VM) clockSet(p *proc, data json.RawMessage) {
	var d struct{ Offset *int64 }
	if v.cfg.RTC == nil || json.Unmarshal(data, &d) != nil || d.Offset == nil ||
		*d.Offset < -maxSet || *d.Offset > maxSet {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if p.ours || p.off {
		return
	}
	moved := time.Duration(*d.Offset) * time.Second
	step := moved - p.moved
	p.moved = moved
	if step.Abs() < setStep {
		return
	}
	v.rtcOf, v.rtc = p.start, p.offset+moved
	v.push(told{act: machine.GuestClock{Computer: v.cfg.Computer, Start: p.start, Offset: v.rtc}, p: p})
}
