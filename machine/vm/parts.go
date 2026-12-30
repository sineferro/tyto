// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/libhootl/qemu/qmp"
)

// fitting is the device of a slot that has a part, in one process. All but its slot is the VM's lock's.
type fitting struct {
	slot int
	Slot
	there  bool            // the program has the device, or is being given it
	asked  bool            // the guest was asked to let go of it, and has it until it does
	due    time.Time       // when it is asked again
	late   bool            // it was asked again, and has it still
	tried  bool            // the program has been given it since the part last came
	gone   uint64          // how many times the part had gone by then
	logged bool            // the log has why the guest could not be asked
	word   string          // what Unmet says
	next   time.Time       // when its program, which did not become the part, is told of it again; zero before
	said   map[string]bool // what the log has of the identity, which only who tells that uses
}

func (k *fitting) id() string { return "slotdev" + strconv.Itoa(k.slot) }

// letGo takes the program's word that the device id is gone, the VM's lock held.
func (p *proc) letGo(id string) {
	for _, k := range p.fittings {
		if !k.there || id != k.id() {
			continue
		}
		if !k.asked {
			k.word = fmt.Sprintf("slot %d without its device, as the guest let go of it", k.slot)
		}
		k.there, k.asked, k.late, k.logged = false, false, false, false
		p.wake()
	}
}

// wake has the slots of p looked at.
func (p *proc) wake() {
	select {
	case p.stir <- struct{}{}:
	default:
	}
}

// Parts are the parts that the slots have, each of which the machine tells the state of.
func (v *VM) Parts() []string {
	var out []string
	for _, n := range slices.Sorted(maps.Keys(v.cfg.Slots)) {
		if part := v.cfg.Slots[n].Part; part != "" && !slices.Contains(out, part) {
			out = append(out, part)
		}
	}
	return out
}

// fit is the fittings that a process starts with, for the slots with a part, and those of all slots that have their device then.
func (v *VM) fit() ([]*fitting, Slots) {
	v.mu.Lock()
	defer v.mu.Unlock()
	with := maps.Clone(v.cfg.Slots)
	var fits []*fitting
	for _, n := range slices.Sorted(maps.Keys(v.cfg.Slots)) {
		s := v.cfg.Slots[n]
		if s.Part == "" {
			continue
		}
		gone, works := v.parts[s.Part]
		fits = append(fits, &fitting{slot: n, Slot: s, there: works, tried: works, gone: gone})
		if !works {
			delete(with, n)
		}
	}
	return fits, with
}

// byPart are the fittings of each part, in the order of their slots.
func byPart(fits []*fitting) [][]*fitting {
	var out [][]*fitting
	for _, k := range fits {
		i := slices.IndexFunc(out, func(of []*fitting) bool { return of[0].Part == k.Part })
		if i < 0 {
			i, out = len(out), append(out, nil)
		}
		out[i] = append(out[i], k)
	}
	return out
}

// bereft gives slots of a part that have no device the words for it: each its own, and one without any that it waits for that
// of k.
func bereft(of []*fitting, k *fitting, words map[*fitting]string) {
	for _, other := range of {
		word, own := words[other]
		if !own {
			word = fmt.Sprintf("slot %d without its device, as it comes with that of slot %d", other.slot, k.slot)
		}
		other.word = word
	}
}

// controlled is which of a part's slots has a control socket, -1 where none has.
func controlled(of []*fitting) int {
	return slices.IndexFunc(of, func(k *fitting) bool { return k.Control != "" })
}

// virtual says whether a device among those of a part has virtual functions, with which none can go in while the host runs.
func virtual(of []*fitting) bool {
	return slices.ContainsFunc(of, func(k *fitting) bool { return k.Functions.Count > 0 })
}

// unserved are the words for those of a part's slots at whose sockets no program listens, and the first of them.
func unserved(of []*fitting) (first *fitting, words map[*fitting]string) {
	words = map[*fitting]string{}
	for _, k := range of {
		if absent := k.absent(); len(absent) != 0 {
			words[k] = slotWithout(k.slot, k.Functions.Count, absent)
			if first == nil {
				first = k
			}
		}
	}
	return first, words
}

// fitted are the slots of p that have their device and are to keep it, the VM's lock held.
func (v *VM) fitted(p *proc) Slots {
	with := maps.Clone(v.cfg.Slots)
	for _, k := range p.fittings {
		if !k.there || k.asked {
			delete(with, k.slot)
		}
	}
	return with
}

// tend has the slots of p follow their parts. An order wakes it and waits for nothing that it does, but for a reset, which
// waits as the program puts a device in: the program does one command at a time, and answers that one within the monitor's bound.
func (v *VM) tend(p *proc) {
	parts := byPart(p.fittings)
	for {
		v.pull(p, false)
		var due time.Time
		for _, of := range parts {
			due = sooner(due, v.place(p, of))
		}
		var wait <-chan time.Time
		stop := func() bool { return false }
		if !due.IsZero() {
			t := v.cfg.Clock.NewTimerAt(due)
			wait, stop = t.C(), t.Stop
		}
		select {
		case <-wait:
		case <-p.stir:
		case <-p.client.Done():
			stop()
			return
		}
		stop()
	}
}

// sooner is the earlier of two times, of which a zero one is none.
func sooner(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// pull asks the guest for each device whose part has gone, as for an orderly removal: the device works until the guest has let go
// of it, as a driver may talk to its device for as long. An operating system that was not up yet as it was asked has to be asked
// again, and a reset lets go of all that was asked for before it: ahead of one it need not have run.
func (v *VM) pull(p *proc, reset bool) {
	p.pulling.Lock()
	defer p.pulling.Unlock()
	for _, k := range p.fittings {
		v.mu.Lock()
		now, again := v.cfg.Clock.Now(), k.asked
		ask := v.stale(k) && (reset || !p.askable.IsZero() && !now.Before(p.askable)) || again && !now.Before(k.due)
		if ask {
			k.asked, k.due = true, now.Add(v.lim.eject)
		}
		v.mu.Unlock()
		if !ask {
			continue
		}
		err := p.client.Run(v.base, "device_del", map[string]any{"id": k.id()})
		no, refused := errors.AsType[*qmp.Refusal](err)
		if refused && no.Class == noDevice { // the guest has let go, and the word of that is on its way
			continue
		}
		v.mu.Lock()
		k.late = k.late || again && k.asked
		tell := refused && !k.logged
		k.logged = k.logged || refused
		v.mu.Unlock()
		if tell {
			v.logRefusal(k, "device_del", no)
		}
	}
}

// stale says whether k has the device of a part that has gone, which was not asked for yet, the VM's lock held.
func (v *VM) stale(k *fitting) bool {
	gone, works := v.parts[k.Part]
	return k.there && !k.asked && (!works || gone != k.gone)
}

// runs takes that the guest of p was let go, or stopped, just now.
func (v *VM) runs(p *proc, goes bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.cfg.Clock.Now()
	if !p.askable.IsZero() && !now.Before(p.askable) {
		return
	}
	p.askable = time.Time{}
	if goes {
		p.askable = now.Add(v.lim.run)
	}
	p.wake()
}

// noDevice is the class of the program's answer that it has no such device.
const noDevice = "DeviceNotFound"

// logRefusal has the program's own words in the log, the VM's lock not held, as the log may take its time.
func (v *VM) logRefusal(k *fitting, command string, no *qmp.Refusal) {
	v.logMu.Lock()
	defer v.logMu.Unlock()
	fmt.Fprintf(v.cfg.Log, "slot %d: the program of the host refused %s: %q\n", k.slot, command, no.Desc)
}

// place gives the slots of a part their devices where the part works and the guest has let go of all that were there before, and
// says when to look again, zero where nothing is waited for but a change. The devices are of one card, so none goes in before
// each of them has a program, and before the one that has a control socket for them all has been told which part they are.
func (v *VM) place(p *proc, of []*fitting) time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	part := of[0].Part
	gone, works := v.parts[part]
	same := func() bool { now, still := v.parts[part]; return still && now == gone }
	var due time.Time
	var first, late *fitting
	held := false      // by the guest
	var out []*fitting // those that are to have a device
	for _, k := range of {
		switch {
		case k.asked:
			k.word, held = "", true
			if k.late {
				late = k
				k.word = fmt.Sprintf("slot %d with its old device still, as the guest has not let go of it", k.slot)
			}
			due = sooner(due, k.due)
		case v.stale(k):
			k.word, held = "", true
			due = sooner(due, p.askable)
		case !works || k.there:
			k.word = ""
		case !k.tried || k.gone != gone: // else nothing has come since that the guest let go of, or the program did not take
			out = append(out, k)
		}
	}
	if held {
		for _, k := range out {
			k.word = ""
		}
		if late != nil {
			bereft(out, late, nil)
		}
	}
	if held || len(out) == 0 {
		return due
	}
	now := v.cfg.Clock.Now()
	if virtual(out) {
		words := map[*fitting]string{}
		for _, k := range out {
			if !k.next.IsZero() && k.gone == gone { // they have the words of the start, which left them out
				return time.Time{}
			}
			if k.Functions.Count > 0 {
				first = k
				words[k] = fmt.Sprintf("slot %d without its device until the host's next start, "+
					"as it has virtual functions", k.slot)
			}
		}
		bereft(out, first, words)
		return time.Time{}
	}
	if now.Before(out[0].next) {
		return out[0].next
	}
	if first, words := unserved(out); first != nil {
		bereft(out, first, words)
		return now.Add(v.lim.eject)
	}
	if i := controlled(out); i >= 0 {
		control := out[i]
		v.mu.Unlock()
		word, busy := v.introduceTo(p, control)
		v.mu.Lock()
		if !same() { // the order that says so has the slots looked at again
			return time.Time{}
		}
		if word != "" {
			wait := v.lim.eject
			if busy {
				wait = v.lim.again
			}
			next := v.cfg.Clock.Now().Add(wait)
			bereft(out, control, map[*fitting]string{control: word})
			for _, k := range out {
				k.tried, k.gone, k.next = false, gone, next
			}
			return next
		}
	}
	// A slot counts as having its device from before the program is given it, and nothing may ask for that back meanwhile: the
	// program would know of none, and take the device after it.
	v.mu.Unlock()
	p.pulling.Lock()
	defer p.pulling.Unlock()
	v.mu.Lock()
	for _, k := range out {
		if !same() {
			return time.Time{}
		}
		k.there, k.tried, k.gone, k.word = true, true, gone, ""
		v.mu.Unlock()
		err := p.client.Run(v.base, "device_add", k.physical("slot"+strconv.Itoa(k.slot), k.id()))
		no, refused := errors.AsType[*qmp.Refusal](err)
		if refused {
			v.logRefusal(k, "device_add", no)
		}
		v.mu.Lock()
		if refused {
			k.there, k.asked = false, false
			k.word = fmt.Sprintf("slot %d with a device that the program of the host did not take", k.slot)
		}
	}
	return time.Time{}
}
