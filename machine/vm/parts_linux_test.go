// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// partOrder is an order that tells which parts work, as the JSON object that the machine makes of them.
func partOrder(op backend.Op, start uint64, parts string) backend.Order {
	return backend.Order{Op: op, Start: start, Attached: backend.Attached{Parts: parts}}
}

// tended returns once the slots have been looked at since the orders given so far: the room is for one waking, so that of
// three the second is taken once all is done that the first was for.
func tended(t *testing.T, v *VM) {
	t.Helper()
	v.mu.Lock()
	p := v.cur
	v.mu.Unlock()
	within(t, "the goroutine of the slots", func() {
		for range 3 {
			p.stir <- struct{}{}
		}
	})
}

// No device is asked back while the program is being given it, as it would say that it has none, and a host whose program does
// not come to an end with it can be killed.
func TestSlotPartGoingIn(t *testing.T) {
	r := newRig(t)
	r.listens("card")
	c := r.config()
	c.Slots = Slots{1: {Socket: filepath.Join(r.root, "card"), Part: "c"}}
	v := r.openWith(c)
	r.configure(fakeConf{Hang: "device_add"})
	v.Do(partOrder(backend.Start, 1, `{}`))
	f := r.next()
	f.Sync()
	p, _ := v.live()
	within(t, "a lock that nothing which goes in holds", p.pulling.Lock) // the look that a launch begins has it for a moment
	p.pulling.Unlock()
	v.Do(partOrder(backend.Part, 1, `{"c":20}`))
	f.Await("device_add")
	if p.pulling.TryLock() {
		t.Error("the device could be asked back before the program has it")
		p.pulling.Unlock()
	}
	within(t, "a kill of it", func() { v.Do(backend.Order{Op: backend.Kill, Start: 1}) })
	<-f.Gone
}

// The device of a slot that names a part goes and comes with the part.
func TestSlotPart(t *testing.T) {
	const (
		in, back = `{"c":20}`, `{"c":21}`
		out      = `{}`
		asked    = `device_del {"id":"slotdev2"}`
		held     = "slot 2 with its old device still, as the guest has not let go of it"
	)
	// opened is a VM whose slot 1 names no part and slot 2 the part c, and the command that puts the device of slot 2 in. The
	// programs are there but for those of absent.
	opened := func(t *testing.T, functions int, conf fakeConf, absent ...string) (*rig, *VM, string) {
		t.Helper()
		r := newRig(t)
		for _, name := range []string{"plain", "card", "f1", "f2"} {
			if !slices.Contains(absent, name) {
				r.listens(name)
			}
		}
		at := func(name string) string { return filepath.Join(r.root, name) }
		c := r.config()
		c.Slots = Slots{1: {Socket: at("plain")}, 2: {Socket: at("card"), Part: "c"}}
		if functions > 0 {
			c.Slots[2] = Slot{Socket: at("card"), Part: "c", Functions: Functions{functions, at("f%f")}}
		}
		v := r.openWith(c)
		if got := v.Parts(); !slices.Equal(got, []string{"c"}) {
			t.Errorf("the parts are %q", got)
		}
		r.configure(conf)
		return r, v, `device_add {"driver":"vfio-user-pci","id":"slotdev2","bus":"slot2","socket":{"type":"unix","path":"` +
			at("card") + `"}}`
	}
	// launched is the host of opened, started as parts has it.
	launched := func(t *testing.T, parts string, functions int, conf fakeConf, absent ...string) (*rig, *VM, *fake, string) {
		t.Helper()
		r, v, plug := opened(t, functions, conf, absent...)
		v.Do(partOrder(backend.Start, 1, parts))
		f := r.next()
		f.Sync()
		return r, v, f, plug
	}
	// begun is launched once its guest has run for long enough to be asked for a device.
	begun := func(t *testing.T, parts string, functions int, conf fakeConf, absent ...string) (*rig, *VM, *fake, string) {
		t.Helper()
		r, v, f, plug := launched(t, parts, functions, conf, absent...)
		r.clk.Advance(defaultLimits.run)
		return r, v, f, plug
	}
	wantAsked := func(t *testing.T, v *VM, f *fake, want ...string) {
		t.Helper()
		tended(t, v)
		if len(want) > 0 {
			name, _, _ := strings.Cut(want[len(want)-1], " ")
			n := 0
			for _, w := range want {
				if strings.HasPrefix(w, name+" ") {
					n++
				}
			}
			f.AwaitN(name, n)
		}
		if got := f.SyncFull(); !slices.Equal(got, want) {
			t.Errorf("the program was asked\n%q, want\n%q", got, want)
		}
	}
	wantUnmet := func(t *testing.T, v *VM, want ...string) {
		t.Helper()
		if got := v.Unmet(); !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
	}
	unmet := func(t *testing.T, v *VM, want ...string) {
		t.Helper()
		tended(t, v)
		wantUnmet(t, v, want...)
	}
	// late has the wait of the slots be over. No command may be under way, as each has a wait of its own.
	late := func(t *testing.T, r *rig) {
		t.Helper()
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(defaultLimits.eject)
	}
	gone := func(f *fake) { f.Event("DEVICE_DELETED", `{"device": "slotdev2"}`) }

	t.Run("T-HOST-107", func(t *testing.T) {
		_, v, f, plug := begun(t, in, 0, fakeConf{})
		got := strings.Join(f.Args, " ")
		if !strings.Contains(got, `"id":"slotdev1"`) || !strings.Contains(got, `"id":"slotdev2"`) {
			t.Errorf("the host has %s, want a device in each slot", got)
		}
		v.Do(partOrder(backend.Part, 1, in))
		wantAsked(t, v, f)
		v.Do(partOrder(backend.Part, 1, out))
		wantAsked(t, v, f, asked)
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f, plug)
		v.Do(partOrder(backend.Part, 1, `{"c":22}`)) // it went and came back between two orders
		wantAsked(t, v, f, asked, plug)
		unmet(t, v)
	})
	t.Run("a part that does not work as the host starts leaves the port alone, whoever is at its socket", func(t *testing.T) {
		r, v, f, plug := begun(t, out, 0, fakeConf{}, "card")
		got := strings.Join(f.Args, " ")
		if !strings.Contains(got, "id=slot2,") || strings.Contains(got, "slotdev2") || !strings.Contains(got, "slotdev1") {
			t.Errorf("the host has %s, want no device in slot 2 alone", got)
		}
		wantUnmet(t, v)
		f.Die()
		r.wantTold(v, lost(1))
		wantUnmet(t, v)
		r.listens("card")
		v.Do(partOrder(backend.Start, 2, out))
		f = r.next()
		f.Sync()
		v.Do(partOrder(backend.Part, 2, in))
		wantAsked(t, v, f, plug)
	})
	t.Run("a reset comes after the guest was asked, and the new device after the guest let go", func(t *testing.T) {
		_, v, f, plug := launched(t, in, 0, fakeConf{Keep: true}) // which need not have run, as the reset takes the device
		o := partOrder(backend.Reset, 1, back)
		o.Resets = 1
		v.Do(o)
		wantAsked(t, v, f, asked, "system_reset")
		gone(f)
		wantAsked(t, v, f, plug)
	})
	t.Run("a guest that does not let go is asked again, and the slot is named until it does", func(t *testing.T) {
		for parts, then := range map[string]bool{back: true, out: false} { // a new device comes then
			r, v, f, plug := begun(t, in, 0, fakeConf{Keep: true})
			v.Do(partOrder(backend.Part, 1, parts))
			wantAsked(t, v, f, asked)
			unmet(t, v)
			for range 2 {
				late(t, r)
				wantAsked(t, v, f, asked)
				unmet(t, v, held)
			}
			gone(f)
			if then {
				wantAsked(t, v, f, plug)
			}
			f.GuestReset() // told after what the guest let go of
			r.wantTold(v, machine.GuestReset{Computer: "host", Start: 1})
			unmet(t, v)
			v.Do(partOrder(backend.Part, 1, `{"c":22}`))
			wantAsked(t, v, f, map[bool]string{true: asked, false: plug}[then])
			unmet(t, v) // not yet again
		}
	})
	t.Run("orders do not put off the next asking", func(t *testing.T) {
		r, v, f, _ := begun(t, in, 0, fakeConf{Keep: true})
		v.Do(partOrder(backend.Part, 1, out))
		wantAsked(t, v, f, asked)
		r.clk.Advance(defaultLimits.eject - time.Second)
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f)
		r.clk.Advance(time.Second)
		f.Await("device_del") // before anything else has the slots looked at
		wantAsked(t, v, f, asked)
	})
	t.Run("a guest that was let go is asked once it has run for a time", func(t *testing.T) {
		// waits takes the part out of a guest that was let go just now.
		waits := func(t *testing.T, r *rig, v *VM, f *fake) {
			t.Helper()
			v.Do(partOrder(backend.Part, 1, out))
			wantAsked(t, v, f)
			must(t, r.clk.BlockUntil(1, failsafe))
			r.clk.Advance(defaultLimits.run - 1)
			wantAsked(t, v, f)
			must(t, r.clk.BlockUntil(1, failsafe))
			r.clk.Advance(1)
			f.Await("device_del")
			wantAsked(t, v, f, asked)
		}
		t.Run("by its start", func(t *testing.T) {
			r, v, f, _ := launched(t, in, 0, fakeConf{Keep: true})
			waits(t, r, v, f)
		})
		t.Run("after it was stopped before that", func(t *testing.T) {
			r, v, f, _ := launched(t, in, 0, fakeConf{Keep: true})
			r.clk.Advance(defaultLimits.run - 1)
			v.Do(order(backend.Pause, 1))
			v.Do(partOrder(backend.Part, 1, out))
			r.clk.Advance(defaultLimits.run)
			wantAsked(t, v, f, "stop")
			v.Do(order(backend.Resume, 1))
			wantAsked(t, v, f, "cont")
			waits(t, r, v, f)
		})
		t.Run("after a launch that left it stopped", func(t *testing.T) {
			r, v, _ := opened(t, 0, fakeConf{Keep: true})
			v.number = 1
			v.attach(backend.Attached{Parts: in})
			v.launch(1, 0, backend.Boot{}, nil, true)
			f := r.next()
			r.clk.Advance(defaultLimits.run)
			v.Do(partOrder(backend.Part, 1, out))
			wantAsked(t, v, f, "qmp_capabilities")
			v.Do(order(backend.Resume, 1))
			wantAsked(t, v, f, "cont")
			waits(t, r, v, f)
		})
		t.Run("by a reset", func(t *testing.T) {
			r, v, f, _ := launched(t, in, 0, fakeConf{Keep: true})
			v.Do(order(backend.Pause, 1))
			o := partOrder(backend.Reset, 1, in)
			o.Resets = 1
			v.Do(o)
			wantAsked(t, v, f, "stop", "system_reset", "cont")
			waits(t, r, v, f)
		})
		t.Run("but at once where it had run for that before it was stopped", func(t *testing.T) {
			_, v, f, _ := begun(t, in, 0, fakeConf{Keep: true})
			v.Do(order(backend.Pause, 1))
			v.Do(partOrder(backend.Part, 1, out))
			wantAsked(t, v, f, "stop", asked)
		})
	})
	t.Run("each of two slots is asked for at its own time", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{1: {Socket: r.listens("a").Addr().String(), Part: "a"},
			2: {Socket: r.listens("c").Addr().String(), Part: "c"}}
		v := r.openWith(c)
		r.configure(fakeConf{Keep: true})
		v.Do(partOrder(backend.Start, 1, `{"a":0,"c":0}`))
		f := r.next()
		f.Sync()
		r.clk.Advance(defaultLimits.run)
		const first = `device_del {"id":"slotdev1"}`
		v.Do(partOrder(backend.Part, 1, `{"c":0}`))
		wantAsked(t, v, f, first)
		r.clk.Advance(defaultLimits.eject - time.Second)
		v.Do(partOrder(backend.Part, 1, out))
		wantAsked(t, v, f, asked)
		r.clk.Advance(time.Second)
		f.Await("device_del")
		wantAsked(t, v, f, first)
		unmet(t, v, "slot 1 with its old device still, as the guest has not let go of it")
	})
	t.Run("a guest that has let go as it is asked again is not named, though that is not told yet", func(t *testing.T) {
		r, v, f, plug := begun(t, in, 0, fakeConf{Refuse: "device_del", Class: noDevice})
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f, asked)
		late(t, r)
		wantAsked(t, v, f, asked)
		unmet(t, v)
		if got := r.log.String(); strings.Contains(got, "device_del") {
			t.Errorf("the log has %q", got)
		}
		gone(f)
		wantAsked(t, v, f, plug)
	})
	t.Run("a program that refuses to ask the guest has its words in the log, once for each device", func(t *testing.T) {
		r, v, f, plug := begun(t, in, 0, fakeConf{Refuse: "device_del"})
		for n, parts := range []string{back, `{"c":22}`} {
			v.Do(partOrder(backend.Part, 1, parts))
			wantAsked(t, v, f, asked)
			late(t, r)
			wantAsked(t, v, f, asked)
			unmet(t, v, held)
			const line = "slot 2: the program of the host refused device_del: \"refused\"\n"
			if got := r.log.String(); strings.Count(got, line) != n+1 {
				t.Errorf("after %d devices the log has %q", n+1, got)
			}
			gone(f)
			wantAsked(t, v, f, plug)
		}
	})
	t.Run("no order waits for a program that does not answer as its device is put in", func(t *testing.T) {
		_, v, f, _ := begun(t, out, 0, fakeConf{Hang: "device_add"})
		within(t, "an order", func() {
			v.Do(partOrder(backend.Part, 1, in))
			f.Await("device_add")
			v.Do(partOrder(backend.Part, 1, out))
			v.Do(order(backend.Kill, 1))
		})
		if f.Alive() {
			t.Error("the host runs on")
		}
	})
	t.Run("a socket with no program is named, and looked at until it has one", func(t *testing.T) {
		r, v, f, plug := begun(t, out, 0, fakeConf{}, "card")
		v.Do(partOrder(backend.Part, 1, in))
		must(t, r.clk.BlockUntil(1, failsafe))
		wantUnmet(t, v, "slot 2 with no program at its socket")
		late(t, r)
		must(t, r.clk.BlockUntil(1, failsafe))
		r.listens("card")
		late(t, r)
		wantAsked(t, v, f, plug)
		unmet(t, v)
	})
	t.Run("a device that the program refuses is named, and tried again once the part has gone", func(t *testing.T) {
		r, v, f, plug := begun(t, out, 0, fakeConf{Refuse: "device_add"})
		v.Do(partOrder(backend.Part, 1, in))
		v.Do(partOrder(backend.Part, 1, in))
		wantAsked(t, v, f, plug)
		unmet(t, v, "slot 2 with a device that the program of the host did not take")
		if got := r.log.String(); !strings.Contains(got, "slot 2: the program of the host refused device_add: \"refused\"\n") {
			t.Errorf("the log has %q", got)
		}
		v.Do(partOrder(backend.Part, 1, out))
		unmet(t, v)
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f, plug)
	})
	t.Run("a device that the guest let go of by itself is named, and is back once the part has gone", func(t *testing.T) {
		r, v, f, plug := begun(t, in, 0, fakeConf{})
		f.Event("DEVICE_DELETED", `{"device": "slotdev1"}`)
		f.GuestReset() // told after it
		r.wantTold(v, machine.GuestReset{Computer: "host", Start: 1})
		unmet(t, v)
		gone(f)
		f.GuestReset() // told after it
		r.wantTold(v, machine.GuestReset{Computer: "host", Start: 1})
		v.Do(partOrder(backend.Part, 1, in))
		wantAsked(t, v, f)
		unmet(t, v, "slot 2 without its device, as the guest let go of it")
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f, plug)
		unmet(t, v)
	})
	t.Run("a device with virtual functions goes the same way, and is back with the host's next start", func(t *testing.T) {
		const word = "slot 2 without its device until the host's next start, as it has virtual functions"
		r, v, f, _ := begun(t, in, 2, fakeConf{Keep: true})
		v.Do(partOrder(backend.Part, 1, out))
		wantAsked(t, v, f, asked)
		gone(f)
		f.GuestReset() // told after it
		r.wantTold(v, machine.GuestReset{Computer: "host", Start: 1})
		unmet(t, v)
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f)
		unmet(t, v, word)
		v.Do(partOrder(backend.Start, 2, back))
		if got := strings.Count(strings.Join(r.next().Args, " "), "vfio-user-pci"); got != 4 {
			t.Errorf("the next start has %d devices, want all 4", got)
		}
		unmet(t, v)
	})
	t.Run("a host that is lost has no slot named whose part is out", func(t *testing.T) {
		for _, held := range []bool{false, true} { // by the guest
			r, v, f, _ := begun(t, in, 0, fakeConf{Keep: held})
			v.Do(partOrder(backend.Part, 1, out))
			tended(t, v)
			must(t, os.Remove(filepath.Join(r.root, "card")))
			f.Die()
			r.wantTold(v, lost(1))
			wantUnmet(t, v)
		}
	})
	t.Run("a boot that finds nothing has no device to follow a part", func(t *testing.T) {
		r, v, _, _ := begun(t, in, 0, fakeConf{})
		o := partOrder(backend.Reset, 1, in)
		o.Resets, o.Boot = 1, backend.Boot{Nothing: true}
		v.Do(o)
		f := r.next()
		f.Sync()
		o = partOrder(backend.Reset, 1, out)
		o.Resets, o.Boot = 2, backend.Boot{Nothing: true}
		v.Do(o)
		if got := f.SyncFull(); !slices.Equal(got, []string{"system_reset"}) {
			t.Errorf("the program was asked %q", got)
		}
	})
	t.Run("orders that come while the guest lets go leave the device as the last has it", func(t *testing.T) {
		_, v, f, plug := begun(t, in, 0, fakeConf{})
		for n := 1; n <= 9; n++ {
			v.Do(partOrder(backend.Part, 1, out))
			v.Do(partOrder(backend.Part, 1, fmt.Sprintf(`{"c":%d}`, n)))
		}
		last := ""
		for there := false; !there; {
			v.mu.Lock()
			k := v.cur.fittings[0]
			there = k.there && !k.asked && k.gone == 9
			v.mu.Unlock()
			if !there {
				f.Await("device_add")
			}
			if got := f.SyncFull(); len(got) > 0 {
				last = got[len(got)-1]
			}
		}
		tended(t, v) // the last may be on its way to the program still
		if got := f.SyncFull(); len(got) > 0 {
			last = got[len(got)-1]
		}
		if last != plug {
			t.Errorf("the last command is %s", last)
		}
		unmet(t, v)
	})
}
