// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine/backend"
)

// The devices of slots that name one part are of one card: they go and come together.
func TestSlotsShareAPart(t *testing.T) {
	const (
		in, back = `{"c":20}`, `{"c":21}`
		out      = `{}`
		with1    = "slot 1 without its device, as it comes with that of slot 2"
		with3    = "slot 3 without its device, as it comes with that of slot 2"
	)
	asked := []string{`device_del {"id":"slotdev1"}`, `device_del {"id":"slotdev2"}`, `device_del {"id":"slotdev3"}`}
	// set is a VM whose slots 1 to 3 have the part c, the second with a control socket where that is asked for. The programs are
	// there but for those of absent.
	set := func(t *testing.T, control bool, absent ...string) (*rig, *VM, *cardProgram, []string) {
		t.Helper()
		r := newRig(t)
		c := r.config()
		c.Slots = Slots{}
		var plug []string
		for n, name := range []string{"", "a", "b", "c"} {
			if n == 0 {
				continue
			}
			path := filepath.Join(r.root, name)
			if !slices.Contains(absent, name) {
				r.listens(name)
			}
			c.Slots[n] = Slot{Socket: path, Part: "c"}
			id := string(rune('0' + n))
			plug = append(plug, `device_add {"driver":"vfio-user-pci","id":"slotdev`+id+`","bus":"slot`+id+
				`","socket":{"type":"unix","path":"`+path+`"}}`)
		}
		var program *cardProgram
		if control {
			if !slices.Contains(absent, "control") {
				program = r.controls("control")
			}
			s := c.Slots[2]
			s.Control = filepath.Join(r.root, "control")
			c.Slots[2] = s
			c.PartIdentity = (&numbered{id: PartIdentity{Serial: "S-1"}}).read
		}
		v := r.openWith(c)
		if got := v.Parts(); !slices.Equal(got, []string{"c"}) {
			t.Errorf("the parts are %q", got)
		}
		return r, v, program, plug
	}
	started := func(t *testing.T, r *rig, v *VM, parts string, conf fakeConf) *fake {
		t.Helper()
		r.configure(conf)
		v.Do(partOrder(backend.Start, 1, parts))
		f := r.next()
		f.Sync()
		r.clk.Advance(defaultLimits.run)
		return f
	}
	devices := func(f *fake) int { return strings.Count(strings.Join(f.Args, " "), "vfio-user-pci") }
	wantAsked := func(t *testing.T, v *VM, f *fake, want ...string) {
		t.Helper()
		tended(t, v)
		if got := f.SyncFull(); !slices.Equal(got, want) {
			t.Errorf("the program was asked\n%q, want\n%q", got, want)
		}
	}
	unmet := func(t *testing.T, v *VM, want ...string) {
		t.Helper()
		tended(t, v)
		if got := v.Unmet(); !slices.Equal(got, want) {
			t.Errorf("unmet %q, want %q", got, want)
		}
	}
	// gone has the guest let go of a slot's device that is not the last, and returns once the VM has taken that.
	gone := func(t *testing.T, v *VM, f *fake, slot int) {
		t.Helper()
		v.mu.Lock()
		k := v.cur.fittings[slot-1]
		v.mu.Unlock()
		f.Event("DEVICE_DELETED", fmt.Sprintf(`{"device": "slotdev%d"}`, slot))
		within(t, "the end of the device", func() {
			for there := true; there; runtime.Gosched() {
				v.mu.Lock()
				there = k.there
				v.mu.Unlock()
			}
		})
	}

	t.Run("T-HOST-121", func(t *testing.T) {
		r, v, _, plug := set(t, false)
		f := started(t, r, v, in, fakeConf{Keep: true})
		if devices(f) != 3 {
			t.Errorf("the host has %q", f.Args)
		}
		v.Do(partOrder(backend.Part, 1, back))
		wantAsked(t, v, f, asked...)
		gone(t, v, f, 1)
		gone(t, v, f, 3)
		wantAsked(t, v, f)
		unmet(t, v)
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(defaultLimits.eject)
		f.Await("device_del")
		wantAsked(t, v, f, asked[1])
		unmet(t, v, with1, "slot 2 with its old device still, as the guest has not let go of it", with3)
		f.Event("DEVICE_DELETED", `{"device": "slotdev2"}`)
		f.AwaitN("device_add", 3)
		wantAsked(t, v, f, plug...)
		unmet(t, v)
	})
	t.Run("a program that is not there keeps all of them out while the host runs", func(t *testing.T) {
		r, v, _, plug := set(t, false, "b")
		f := started(t, r, v, out, fakeConf{})
		v.Do(partOrder(backend.Part, 1, in))
		wantAsked(t, v, f)
		unmet(t, v, with1, "slot 2 with no program at its socket", with3)
		r.listens("b")
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(defaultLimits.eject)
		f.AwaitN("device_add", 3)
		wantAsked(t, v, f, plug...)
		unmet(t, v)
	})
	t.Run("each start of the host has all of them or none, as the part is by then", func(t *testing.T) {
		r, v, _, _ := set(t, false)
		for i, c := range []struct {
			parts string
			want  int
		}{{in, 3}, {out, 0}, {back, 3}} {
			v.Do(partOrder(backend.Start, uint64(i+1), c.parts))
			if f := r.next(); devices(f) != c.want {
				t.Errorf("with the parts %s the host has %q", c.parts, f.Args)
			}
			unmet(t, v)
		}
	})
	t.Run("a device that the program refuses keeps no other out", func(t *testing.T) {
		r, v, _, plug := set(t, false)
		f := started(t, r, v, out, fakeConf{Refuse: "device_add"})
		v.Do(partOrder(backend.Part, 1, in))
		wantAsked(t, v, f, plug...)
		const word = " with a device that the program of the host did not take"
		unmet(t, v, "slot 1"+word, "slot 2"+word, "slot 3"+word)
	})
	t.Run("the program is told which part it is once, before any of them comes", func(t *testing.T) {
		r, v, p, plug := set(t, true)
		f := started(t, r, v, in, fakeConf{})
		if got := p.took(); devices(f) != 3 || !slices.Equal(got, []string{`{"serialNumber":"S-1"}`}) {
			t.Errorf("the host has %q, and the program was told %q", f.Args, got)
		}
		p.answers(status(http.StatusBadRequest))
		p.called(t)
		v.Do(partOrder(backend.Part, 1, back))
		p.called(t)
		wantAsked(t, v, f, asked...)
		unmet(t, v, with1, "slot 2 without its device, as its program did not take the identity of the part", with3)
		p.answers(nil)
		must(t, r.clk.BlockUntil(1, failsafe))
		r.clk.Advance(defaultLimits.eject)
		f.AwaitN("device_add", 3)
		wantAsked(t, v, f, plug...)
		if got := p.took(); len(got) != 2 {
			t.Errorf("the program was told %q", got)
		}
		unmet(t, v)
	})
	t.Run("the host starts without all of them where one cannot come and the part has a control socket", func(t *testing.T) {
		for absent, words := range map[string][]string{
			"control": {with1, "slot 2 without its device, as no program answers at its control socket", with3},
			"c": {"slot 1 without its device, as it comes with that of slot 3",
				"slot 2 without its device, as it comes with that of slot 3", "slot 3 with no program at its socket"}} {
			r, v, p, _ := set(t, true, absent)
			f := started(t, r, v, in, fakeConf{})
			if devices(f) != 0 {
				t.Errorf("without %s the host has %q", absent, f.Args)
			}
			unmet(t, v, words...)
			if p != nil && len(p.took()) != 0 {
				t.Errorf("without %s the program was told which part it is", absent)
			}
			if absent == "c" {
				r.listens("c")
			} else {
				r.controls("control")
			}
			must(t, r.clk.BlockUntil(1, failsafe))
			r.clk.Advance(defaultLimits.eject)
			f.AwaitN("device_add", 3)
			unmet(t, v)
		}
	})
	t.Run("without one the host does not start, and the slot is named", func(t *testing.T) {
		r, v, _, _ := set(t, false, "c")
		v.Do(partOrder(backend.Start, 1, in))
		r.wantTold(v, lostFor(1, `slot 3: no program listens at "`+filepath.Join(r.root, "c")+`"`))
		if got := v.Unmet(); !slices.Equal(got, []string{"slot 3 with no program at its socket"}) {
			t.Errorf("unmet %q", got)
		}
	})
	t.Run("all wait for the host's next start with one that has virtual functions", func(t *testing.T) {
		const until = "slot 2 without its device until the host's next start, as it has virtual functions"
		for _, control := range []bool{false, true} {
			r := newRig(t)
			c := r.config()
			c.Slots = Slots{1: {Socket: r.listens("a").Addr().String(), Part: "c"}, 2: {Socket: r.listens("b").Addr().String(),
				Part: "c", Functions: Functions{1, r.listens("f").Addr().String()}}}
			c.PartIdentity = (&numbered{}).read
			var p *cardProgram
			if control {
				p = r.controls("control")
				s := c.Slots[1]
				s.Control = filepath.Join(r.root, "control")
				c.Slots[1] = s
			}
			v := r.openWith(c)
			f := started(t, r, v, out, fakeConf{})
			v.Do(partOrder(backend.Part, 1, in))
			wantAsked(t, v, f)
			unmet(t, v, with1, until)
			if !control {
				continue
			}
			p.answers(status(http.StatusBadRequest))
			v.Do(partOrder(backend.Start, 2, in))
			if f = r.next(); devices(f) != 0 {
				t.Errorf("the host has %q", f.Args)
			}
			f.Sync()
			unmet(t, v, "slot 1 without its device, as its program did not take the identity of the part, "+
				"until the host's next start",
				"slot 2 without its device, as it comes with that of slot 1")
		}
	})
}
