// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qmp"
	"github.com/sineferro/tyto/internal/unixsocket"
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
		if part := v.cfg.Slots[n].Part; part != "" {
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

// tend has the slots of p follow their parts. An order wakes it and waits for nothing that it does: it holds no lock while the
// program puts a device in, which waits for the one that serves it.
func (v *VM) tend(p *proc) {
	for {
		v.pull(p, false)
		var due time.Time
		for _, k := range p.fittings {
			if at := v.place(p, k); due.IsZero() || !at.IsZero() && at.Before(due) {
				due = at
			}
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
		err := p.client.Run("device_del", map[string]any{"id": k.id()})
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

// place gives the slot its device where its part works and the guest has let go of the one before, and says when to look again,
// zero where nothing is waited for but a change.
func (v *VM) place(p *proc, k *fitting) time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	gone, works := v.parts[k.Part]
	switch {
	case k.asked:
		k.word = ""
		if k.late {
			k.word = fmt.Sprintf("slot %d with its old device still, as the guest has not let go of it", k.slot)
		}
		return k.due
	case v.stale(k):
		k.word = ""
		return p.askable
	case !works || k.there:
		k.word = ""
	case k.tried && k.gone == gone: // nothing has come since that the guest let go of, or the program did not take
	case k.Functions.Count > 0:
		if k.next.IsZero() || k.gone != gone { // else it has the word of the start, which left it out
			k.word = fmt.Sprintf("slot %d without its device until the host's next start, as it has virtual functions", k.slot)
		}
	case v.cfg.Clock.Now().Before(k.next):
		return k.next
	case !unixsocket.Served(k.Socket):
		k.word = slotWithout(k.slot, 0, []int{0})
		return v.cfg.Clock.Now().Add(v.lim.eject)
	default:
		if k.Control != "" {
			v.mu.Unlock()
			word, busy := v.introduceTo(p, k)
			v.mu.Lock()
			if now, works := v.parts[k.Part]; !works || now != gone { // the order that says so has the slots looked at again
				return time.Time{}
			}
			if word != "" {
				wait := v.lim.eject
				if busy {
					wait = v.lim.again
				}
				k.tried, k.gone, k.word, k.next = false, gone, word, v.cfg.Clock.Now().Add(wait)
				return k.next
			}
		}
		k.there, k.tried, k.gone, k.word = true, true, gone, ""
		v.mu.Unlock()
		err := p.client.Run("device_add", k.physical("slot"+strconv.Itoa(k.slot), k.id()))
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
