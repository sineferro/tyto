// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// orderer is a program that has orders for the computer: the last of them, which it gives to who asks for one after another.
type orderer struct {
	began     chan struct{} // closed as the first question is answered
	once      sync.Once     // of that
	mu        sync.Mutex
	changed   chan struct{}
	number    uint64
	order     string
	arguments string
	held      bool
	files     func(w http.ResponseWriter, r *http.Request) // that answers for the files; nil gives each, as its name
	raw       string                                       // what it answers with to every question, where that is set
	giveUp    chan struct{}                                // has it answer a question that waits with no order; nil never does
	asked     chan string                                  // each question as it comes
	outage    func(w http.ResponseWriter, r *http.Request) // that answers as the AC is lost; nil ends a hold by a reset
	outages   chan struct{}                                // told as one comes
	frozen    chan struct{}                                // that no question is answered before, where it is set
	server    *http.Server
	path      string
}

func (o *orderer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	files, outage, frozen := o.files, o.outage, o.frozen
	o.mu.Unlock()
	if r.Method == http.MethodPost && r.URL.Path == "/v0/card/power-cycle" {
		if outage == nil {
			outage = o.losesPower
		}
		o.outages <- struct{}{}
		outage(w, r)
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/v0/computer/boot/"); ok {
		if files != nil {
			files(w, r)
			return
		}
		fmt.Fprintf(w, "the %s of %s", name, r.URL.Query().Get("number"))
		return
	}
	select {
	case o.asked <- r.URL.String():
	case <-r.Context().Done():
		return
	}
	if frozen != nil {
		select {
		case <-frozen:
		case <-r.Context().Done():
			return
		}
	}
	for {
		o.mu.Lock()
		raw, number, held, changed := o.raw, o.number, o.held, o.changed
		o.once.Do(func() { close(o.began) })
		answer := map[string]any{"number": number, "order": o.order, "arguments": o.arguments}
		o.mu.Unlock()
		after := r.URL.Query().Get("after")
		switch {
		case raw != "":
			_, _ = w.Write([]byte(raw))
			return
		case after == "":
			first := map[string]any{"number": number}
			if held {
				first["held"] = true
			}
			_ = json.NewEncoder(w).Encode(first)
			return
		case after != fmt.Sprint(number):
			_ = json.NewEncoder(w).Encode(answer)
			return
		}
		select {
		case <-changed:
		case <-o.giveUp:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (o *orderer) change(f func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f()
	close(o.changed)
	o.changed = make(chan struct{})
}

// gives has the program order something, by the next number.
func (o *orderer) gives(order, arguments string) {
	o.change(func() { o.number, o.order, o.arguments = o.number+1, order, arguments })
}

func (o *orderer) losesPower(w http.ResponseWriter, _ *http.Request) {
	o.change(func() {
		if o.held {
			o.number, o.order, o.held = o.number+1, orderReset, false
		}
	})
	w.WriteHeader(http.StatusNoContent)
}

func (o *orderer) answersFiles(f func(w http.ResponseWriter, r *http.Request)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.files = f
}

// awaits returns once the program was asked for an order after n, which is once the one numbered n is over.
func (o *orderer) awaits(t *testing.T, n uint64) {
	t.Helper()
	want := fmt.Sprintf("/v0/computer/orders?after=%d&wait=30s", n)
	within(t, "the question after "+fmt.Sprint(n), func() {
		for got := range o.asked {
			if got == want {
				return
			}
		}
	})
}

func (o *orderer) listen(t *testing.T) {
	t.Helper()
	l, err := net.Listen("unix", o.path)
	must(t, err)
	s := &http.Server{Handler: o, ReadHeaderTimeout: failsafe}
	o.server = s
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { s.Close() })
}

// restful is a clock whose pause between two questions is over at once, or where the test holds them, once the test says.
type restful struct {
	*clock.Driven
	rests chan clock.Timer // nil has none held
}

func (c *restful) NewTimer(d time.Duration) clock.Timer {
	if d != defaultLimits.ordersPause {
		return c.Driven.NewTimer(d)
	}
	if c.rests == nil {
		return c.Driven.NewTimer(0)
	}
	t := c.Driven.NewTimer(d)
	c.rests <- t
	return t
}

// orderedRig is a rig whose machine carries out each reset that the computer's own program wants, as the machine core does.
type orderedRig struct {
	*rig
	*orderer
	v        *VM
	resets   uint64
	boot     backend.Boot     // what the machine's resets boot
	attached backend.Attached // and what is attached then
	served   chan struct{}    // told as a reset that was wanted is carried out
}

func (r *orderedRig) reset() { r.serve(0) } // a reset that a client asked for

// serve is the machine's reset for the asking numbered ask.
func (r *orderedRig) serve(ask uint64) {
	r.resets++
	r.v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: r.resets, Boot: r.boot, Attached: r.attached,
		Asked: ask})
}

// serves has the machine carry out each reset that is wanted, after what before does, if anything.
func (r *orderedRig) serves(before func()) {
	var wg sync.WaitGroup
	r.t.Cleanup(wg.Wait)
	r.verdict = func(a machine.Act) machine.Result {
		if w, ok := a.(machine.ResetWithin); ok {
			wg.Go(func() {
				if before != nil {
					before()
				}
				r.serve(w.Ask)
				r.served <- struct{}{}
			})
		}
		return machine.Result{Outcome: machine.Applied}
	}
}

// putsOff has the machine take each reset that is wanted, which it has yet to carry out.
func (r *orderedRig) putsOff() {
	r.verdict = func(machine.Act) machine.Result { return machine.Result{Outcome: machine.Applied} }
}

// start is the rig's, and returns once the program was asked for the first time too: an order that it has by then is over.
func (r *orderedRig) start(v *VM, n uint64) *fake {
	r.t.Helper()
	f := r.rig.start(v, n)
	within(r.t, "the first question", func() { <-r.began })
	return f
}

func newOrderedRig(t *testing.T, more ...func(*Config)) *orderedRig {
	t.Helper()
	r := &orderedRig{rig: newRig(t), orderer: &orderer{changed: make(chan struct{}), began: make(chan struct{}),
		number: 6, order: orderHold, asked: make(chan string, 1024), outages: make(chan struct{}, 64)},
		served: make(chan struct{}, 64)}
	r.path = filepath.Join(r.root, "orders")
	r.listen(t)
	r.serves(nil)
	c := r.config()
	c.Orders, c.Clock = r.path, &restful{Driven: r.clk}
	for _, f := range more {
		f(&c)
	}
	r.v = r.openWith(c)
	if rests := c.Clock.(*restful).rests; rests != nil {
		t.Cleanup(func() { // the follower is let go before the VM closes
			go func() {
				for range rests { //nolint:revive // nobody waits for them
				}
			}()
		})
	}
	return r
}

// wanted is the word that asks the machine for a reset, for the time numbered ask.
func wanted(ask uint64) machine.Act {
	return machine.ResetWithin{Computer: "host", Start: 1, Ask: ask}
}

func handedOver(resets uint64) machine.GuestBoot {
	return machine.GuestBoot{Computer: "host", Start: 1, Resets: resets, Found: true}
}

// kernelOf are the arguments that a process has for a kernel, nil where it has none.
func kernelOf(f *fake) []string {
	i := slices.Index(f.Args, "-kernel")
	if i < 0 {
		return nil
	}
	return f.Args[i : slices.Index(f.Args, "reboot=shutdown")+1]
}

func (r *orderedRig) kernelArgs(arguments string) []string {
	return []string{"-kernel", r.dir + "/order-kernel", "-initrd", r.dir + "/order-initramfs", "-append", arguments,
		"-action", "reboot=shutdown"}
}

// booted has the program order a boot, and returns the process that it brings.
func (r *orderedRig) booted(arguments string) *fake {
	r.t.Helper()
	r.gives(orderBoot, arguments)
	f := r.next()
	if got, want := kernelOf(f), r.kernelArgs(arguments); !slices.Equal(got, want) {
		r.t.Fatalf("the process has %q, want %q", got, want)
	}
	<-r.served
	say(f, kernelText)
	return f
}

// kernelText is what the console has once the firmware has started a kernel, and refusalText once it has refused one.
const (
	kernelText  = wipe + "Linux version 6\r\n"
	refusalText = wipe + "BdsDxe: loading Boot0000 \"Menu\" from " + menu + "\r\n"
)

// logs returns once the log has text.
func (r *orderedRig) logs(text string) {
	r.t.Helper()
	within(r.t, "the log's "+text, func() {
		for !strings.Contains(r.log.String(), text) {
			runtime.Gosched()
		}
	})
}

func (r *orderedRig) wantFiles(want ...string) {
	r.t.Helper()
	got, err := filepath.Glob(filepath.Join(r.dir, "order-*"))
	must(r.t, err)
	for i := range got {
		got[i] = filepath.Base(got[i])
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("the directory has %q, want %q", got, want)
	}
}

// waitsIn returns true once the VM waits in the method of that name, and false where the program is asked for an order before.
func (r *orderedRig) waitsIn(method string) (waits bool) {
	r.t.Helper()
	within(r.t, "the wait in "+method, func() {
		for buf := make([]byte, 1<<20); !waits && len(r.asked) == 0; runtime.Gosched() {
			waits = strings.Contains(string(buf[:runtime.Stack(buf, true)]), "vm.(*VM)."+method+"(")
		}
	})
	return waits
}

func (r *orderedRig) wantHeld() {
	r.t.Helper()
	r.v.mu.Lock()
	defer r.v.mu.Unlock()
	if !r.v.held || r.v.cur != nil && !r.v.cur.off {
		r.t.Error("the computer is not held")
	}
}

func TestOrderHold(t *testing.T) {
	t.Run("the last order that there is at first is not carried out", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		if !f.Alive() {
			t.Error("the host was ended")
		}
		r.wantTold(r.v)
	})
	t.Run("a hold that stands at first is carried out, once the computer is on, and no more after it", func(t *testing.T) {
		r := newOrderedRig(t)
		r.change(func() { r.held = true })
		f := r.start(r.v, 1)
		<-f.Gone
		r.awaits(t, 6)
		r.wantHeld()
		r.wantTold(r.v)
		r.gives(orderReset, "")
		g := r.next()
		r.awaits(t, 7)
		if kernelOf(g) != nil || !g.Alive() {
			t.Errorf("the host has %q and lives: %v", kernelOf(g), g.Alive())
		}
	})
	t.Run("an order in the first answer is over, and none is carried out", func(t *testing.T) {
		r := newOrderedRig(t)
		r.change(func() { r.raw = `{"number":6,"order":"reset"}` })
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		r.wantTold(r.v)
		if !f.Alive() {
			t.Error("the host was ended")
		}
	})
	t.Run("the process ends untold, and the program's reset starts the host from its disk", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		r.wantHeld()
		r.wantTold(r.v)
		r.gives(orderReset, "")
		<-r.served
		g := r.next()
		if got := g.Sync(); kernelOf(g) != nil || !slices.Equal(got, []string{"qmp_capabilities", "cont"}) {
			t.Errorf("the process was asked %v and has %q", got, kernelOf(g))
		}
		r.wantTold(r.v, wanted(1))
		g.GuestShutdown()
		r.wantTold(r.v, machine.GuestOff{Computer: "host", Start: 1, Resets: 1})
		r.gives(orderReset, "")
		r.awaits(t, 9)
		r.wantTold(r.v)
	})
	t.Run("one that comes as a booted guest resets itself is carried out, and leaves no guest", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		g := r.booted("a")
		r.awaits(t, 7)
		r.wantTold(r.v, wanted(1), handedOver(1))
		r.v.ord <- struct{}{}
		g.Event("SHUTDOWN", `{"guest": true, "reason": "guest-reset"}`)
		r.wantTold(r.v, machine.GuestReset{Computer: "host", Start: 1, Resets: 1})
		r.v.mu.Lock()
		up := r.v.hostUp()
		r.v.mu.Unlock()
		if !up {
			t.Error("the computer is taken to be off")
		}
		r.gives(orderHold, "")
		<-r.v.ord
		r.awaits(t, 8)
		<-g.Gone
		r.wantHeld()
		if strings.Contains(r.log.String(), "passed over") {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("one that comes while another order replaces the process waits, and ends the new one", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		r.v.ord <- struct{}{}
		r.v.mu.Lock()
		cur := r.v.cur
		r.v.cur = nil
		r.v.mu.Unlock()
		r.gives(orderHold, "")
		r.waitsIn("ordered")
		r.v.mu.Lock()
		r.v.cur = cur
		r.v.mu.Unlock()
		<-r.v.ord
		r.awaits(t, 7)
		within(t, "the hold", func() { <-f.Gone })
		r.wantHeld()
	})
	t.Run("a held computer takes what a guest would be asked, and starts no process", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		for _, op := range []backend.Op{backend.Press, backend.NMI, backend.Pause, backend.Resume} {
			r.v.Do(order(op, 1))
		}
		r.wantHeld()
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
	})
	const still = "orders: the host is held still, which was started or reset by another than the program\n"
	t.Run("it outlasts the machine's resets and a power cycle, until the program's boot", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		for n := 1; n <= 2; n++ {
			r.reset()
			r.wantHeld()
			if got := strings.Count(r.log.String(), still); got != n {
				t.Errorf("after %d resets the log holds %q", n, r.log.String())
			}
		}
		r.v.Do(order(backend.Kill, 1))
		if r.v.isHeld() {
			t.Error("a computer that is off is held")
		}
		r.v.Do(order(backend.Start, 2))
		r.wantHeld()
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		r.wantTold(r.v)
		r.verdict = func(a machine.Act) machine.Result {
			if w, ok := a.(machine.ResetWithin); ok {
				go r.v.Do(backend.Order{Op: backend.Reset, Start: 2, Resets: 1, Asked: w.Ask})
			}
			return machine.Result{Outcome: machine.Applied}
		}
		r.gives(orderBoot, "a")
		if g := r.next(); kernelOf(g) == nil {
			t.Error("the boot has no kernel")
		}
		r.awaits(t, 8)
	})
	t.Run("a reset of the machine's that comes ahead of it leaves no guest either", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		n := uint64(7)
		on, _ := r.v.overtake(r.v.era, programOrder{Number: &n, Order: orderHold}) // the process is yet to be ended
		r.reset()
		<-f.Gone
		r.wantHeld()
		r.v.holdDown(on)
		r.wantHeld()
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
	})
	t.Run("an order that is not known, or that comes to nothing, ends it as the program has it", func(t *testing.T) {
		for _, c := range []struct {
			order, arguments string
			held             bool
		}{{"explode", "", true}, {orderBoot, "a\nb", false}} {
			r := newOrderedRig(t)
			f := r.start(r.v, 1)
			r.gives(orderHold, "")
			<-f.Gone
			r.gives(c.order, c.arguments)
			r.awaits(t, 8)
			r.wantHeld() // there is no guest until somebody resets the computer
			r.reset()
			if held := len(r.procs) == 0; held != c.held {
				t.Errorf("after %q a client's reset leaves the computer held: %v", c.order, held)
			}
		}
	})
}

// A program that begins anew has another number and no order. It knows of no hold, and nobody else would end one.
func TestProgramBeginsAnew(t *testing.T) {
	const reset = "orders: the host is reset, as the program that it is held for has begun anew\n"
	held := func(t *testing.T) *orderedRig {
		t.Helper()
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		return r
	}
	anew := func(r *orderedRig) { r.change(func() { r.number, r.order = 3, "" }) }
	t.Run("the computer that is held for it is reset, once", func(t *testing.T) {
		r := held(t)
		anew(r)
		if g := r.next(); kernelOf(g) != nil {
			t.Errorf("the process has %q", kernelOf(g))
		}
		r.awaits(t, 3)
		r.wantTold(r.v, wanted(1))
		if got := strings.Count(r.log.String(), reset); got != 1 {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("one that has a guest is not", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		anew(r)
		r.awaits(t, 3)
		r.wantTold(r.v)
		if !f.Alive() {
			t.Error("the host was ended")
		}
	})
	t.Run("one that is off is not, and is held no more at its next start", func(t *testing.T) {
		r := held(t)
		r.v.Do(order(backend.Kill, 1))
		anew(r)
		r.awaits(t, 3)
		r.wantTold(r.v)
		r.start(r.v, 2)
	})
	t.Run("one whose boot came to nothing is, as it has no guest either", func(t *testing.T) {
		r := held(t)
		r.gives(orderBoot, "a\nb")
		r.awaits(t, 8)
		anew(r)
		r.next()
		r.awaits(t, 3)
		r.wantTold(r.v, wanted(1))
	})
	t.Run("a hold of its own takes the place of the one before", func(t *testing.T) {
		r := held(t)
		r.change(func() { r.number, r.order = 3, orderHold })
		r.awaits(t, 3)
		r.wantHeld()
		r.wantTold(r.v)
	})
	t.Run("a program that was away and is the same as before changes nothing", func(t *testing.T) {
		r := held(t)
		r.server.Close()
		r.logs("orders: no program answers\n")
		r.reset()
		r.wantHeld()
		for len(r.asked) != 0 {
			<-r.asked
		}
		r.listen(t)
		r.awaits(t, 7)
		r.wantHeld()
		r.wantTold(r.v)
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
	})
}

func TestOrderReset(t *testing.T) {
	t.Run("the machine is asked for the reset, and the process that runs has it", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderReset, "")
		f.Await("system_reset")
		r.awaits(t, 7)
		r.wantTold(r.v, wanted(1))
	})
	t.Run("a held host starts from its disk", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		r.gives(orderReset, "")
		if g := r.next(); kernelOf(g) != nil {
			t.Errorf("the process has %q", kernelOf(g))
		}
		r.awaits(t, 8)
		r.wantTold(r.v, wanted(1))
	})
	t.Run("a reset of a client's that comes before the asking is another", func(t *testing.T) {
		r := newOrderedRig(t)
		release := make(chan struct{})
		serves := r.verdict
		r.verdict = func(a machine.Act) machine.Result {
			<-release
			return serves(a)
		}
		f := r.start(r.v, 1)
		f.GuestReset()
		if got := <-r.told; got != guestReset(1) { // the machine is at this word until it is released
			t.Fatalf("told %+v", got)
		}
		r.gives(orderReset, "")
		r.awaits(t, 7)
		r.reset()
		f.AwaitN("system_reset", 1)
		close(release)
		<-r.served
		f.AwaitN("system_reset", 2)
		r.wantTold(r.v, wanted(1))
	})
	applied := func(why string) machine.Result { return machine.Result{Outcome: machine.Applied, Constraint: why} }
	for what, c := range map[string]struct {
		machine.Result
		over bool
	}{
		"refuses is over":                              {machine.Result{Outcome: machine.Refused}, true},
		"has no use for, as it is off, is over":        {applied("power-off"), true},
		"has a reset under way for is that one's":      {applied(machine.InTransition), false},
		"takes is wanted until the machine's reset of": {applied(""), false},
	} {
		t.Run("one that the machine "+what, func(t *testing.T) {
			r := newOrderedRig(t)
			r.verdict = func(machine.Act) machine.Result { return c.Result }
			r.start(r.v, 1)
			r.gives(orderBoot, "a")
			r.awaits(t, 7)
			r.wantTold(r.v, wanted(1))
			if !c.over {
				r.wantFiles("order-initramfs", "order-kernel")
				r.serve(1)
				if g := r.next(); kernelOf(g) == nil {
					t.Error("the reset did not start the kernel")
				}
				r.wantFiles()
				return
			}
			r.wantFiles()
			r.logs("orders: order 7: the machine did not reset the computer\n")
		})
	}
}

// What is wanted holds nothing up: the program is asked on, and its next order takes the place of the one before.
func TestOrderWhileOneIsWanted(t *testing.T) {
	const kernel, initramfs = "order-kernel", "order-initramfs"
	pending := func(t *testing.T) (*orderedRig, *fake) {
		r := newOrderedRig(t)
		r.putsOff()
		f := r.start(r.v, 1)
		r.gives(orderBoot, "a")
		r.awaits(t, 7)
		r.wantFiles(initramfs, kernel)
		return r, f
	}
	t.Run("a client's reset whose order was on its way starts no kernel, and the boot comes after it", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.serves(func() {
			r.reset()
			if got := f.Sync(); !f.Alive() || !slices.Equal(got, []string{"system_reset"}) {
				t.Errorf("at the client's reset the host lives: %v, and was asked %v", f.Alive(), got)
			}
		})
		g := r.booted("a")
		r.wantFiles()
		r.wantTold(r.v, wanted(1), handedOver(2))
		if !g.Alive() || len(r.procs) != 0 {
			t.Error("the boot was ended")
		}
	})
	t.Run("a hold ends it, and stands as the machine's reset for it comes, and at a client's", func(t *testing.T) {
		r, f := pending(t)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 8)
		r.wantFiles()
		r.serve(1)
		r.wantHeld()
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		r.reset()
		r.wantHeld()
	})
	t.Run("another boot takes its place, and starts at its own reset", func(t *testing.T) {
		r, f := pending(t)
		r.gives(orderBoot, "b")
		r.awaits(t, 8)
		r.serve(1)
		if got := f.Sync(); !f.Alive() || !slices.Equal(got, []string{"system_reset"}) {
			t.Errorf("at the reset of the first the host lives: %v, and was asked %v", f.Alive(), got)
		}
		b, err := os.ReadFile(filepath.Join(r.dir, kernel))
		if must(t, err); string(b) != "the kernel of 8" {
			t.Errorf("the kernel is %q", b)
		}
		r.serve(2)
		if g := r.next(); !slices.Equal(kernelOf(g), r.kernelArgs("b")) {
			t.Errorf("the process has %q", kernelOf(g))
		}
		r.wantTold(r.v, wanted(1), wanted(2))
	})
	t.Run("one that is overtaken before the machine heard of it is never told", func(t *testing.T) {
		r := newOrderedRig(t)
		release := make(chan struct{})
		r.verdict = func(machine.Act) machine.Result {
			<-release
			return machine.Result{Outcome: machine.Applied}
		}
		f := r.start(r.v, 1)
		f.GuestReset()
		if got := <-r.told; got != guestReset(1) { // the machine is at this word until it is released
			t.Fatalf("told %+v", got)
		}
		r.gives(orderReset, "")
		r.awaits(t, 7)
		r.gives(orderReset, "")
		r.awaits(t, 8)
		close(release)
		r.wantTold(r.v, wanted(2))
	})
	t.Run("one that lapses is over, and a later reset is from the disk", func(t *testing.T) {
		r, f := pending(t)
		lapse := func(ask uint64) { r.v.Do(backend.Order{Op: backend.Lapse, Start: 1, Asked: ask}) }
		lapse(2)
		r.wantFiles(initramfs, kernel)
		lapse(1)
		r.wantFiles()
		r.logs("orders: order 7: the machine did not reset the computer\n")
		r.reset()
		if got := f.Sync(); !f.Alive() || !slices.Equal(got, []string{"system_reset"}) {
			t.Errorf("the host lives: %v, and was asked %v", f.Alive(), got)
		}
	})
	for name, end := range map[string]func(r *orderedRig){
		"a kill":        func(r *orderedRig) { r.v.Do(order(backend.Kill, 1)) },
		"a newer start": func(r *orderedRig) { r.start(r.v, 2) },
		"Close":         func(r *orderedRig) { r.v.Close() },
	} {
		t.Run(name+" ends it", func(t *testing.T) {
			r, _ := pending(t)
			end(r)
			r.wantFiles()
			if r.v.want != nil {
				t.Error("it is wanted still")
			}
		})
	}
}

func TestOrderBoot(t *testing.T) {
	t.Run("the guest starts from the files, whose names are gone once it has", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		var held []string
		r.serves(func() {
			for _, name := range []string{"order-kernel", "order-initramfs"} {
				b, _ := os.ReadFile(filepath.Join(r.dir, name))
				held = append(held, string(b))
			}
		})
		g := r.booted("console=ttyS0 a=\"b c\",d")
		<-f.Gone
		r.awaits(t, 7)
		r.wantTold(r.v, wanted(1), handedOver(1))
		if want := []string{"the kernel of 7", "the initramfs of 7"}; !slices.Equal(held, want) {
			t.Errorf("the files are %q, want %q", held, want)
		}
		r.wantFiles()
		disk := slices.DeleteFunc(slices.Clone(g.Args), func(a string) bool { return slices.Contains(kernelOf(g), a) })
		if !reflect.DeepEqual(disk, f.Args) {
			t.Errorf("the rest of its arguments is\n%q, want those of the disk's\n%q", disk, f.Args)
		}
	})
	t.Run("a held computer starts so", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 7)
		r.booted("a")
		r.awaits(t, 8)
		r.wantTold(r.v, wanted(1), handedOver(1))
	})
	t.Run("the guest's own reset starts it from its disk, in a new process", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		g := r.booted("a")
		r.awaits(t, 7)
		g.Event("SHUTDOWN", `{"guest": true, "reason": "guest-reset"}`)
		h := r.next()
		<-g.Gone
		if kernelOf(h) != nil {
			t.Errorf("the process has %q", kernelOf(h))
		}
		h.Await("cont")
		h.GuestReset()
		r.wantTold(r.v, wanted(1), handedOver(1), machine.GuestReset{Computer: "host", Start: 1, Resets: 1},
			machine.GuestReset{Computer: "host", Start: 1, Resets: 1})
		if len(r.procs) != 0 {
			t.Error("the guest's next reset has a new process")
		}
	})
	t.Run("a reset by the machine starts it from its disk, in a new process", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		g := r.booted("a")
		r.awaits(t, 7)
		r.reset()
		<-g.Gone
		if h := r.next(); kernelOf(h) != nil {
			t.Errorf("the process has %q", kernelOf(h))
		}
	})
	t.Run("the guest that turns itself off is off", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		g := r.booted("a")
		r.awaits(t, 7)
		g.GuestShutdown()
		r.wantTold(r.v, wanted(1), handedOver(1), machine.GuestOff{Computer: "host", Start: 1, Resets: 1})
	})
	t.Run("a request and an order that the boot was owed stay for the next", func(t *testing.T) {
		for _, target := range []string{"Pxe", setupTarget} {
			r := newOrderedRig(t)
			r.boot = backend.Boot{Target: target}
			r.start(r.v, 1)
			r.booted("a")
			want := handedOver(1)
			want.Ungiven = true
			r.wantTold(r.v, wanted(1), want)
		}
	})
	t.Run("a boot that finds nothing finds no kernel either", func(t *testing.T) {
		r := newOrderedRig(t)
		r.boot = backend.Boot{Nothing: true}
		r.start(r.v, 1)
		r.gives(orderBoot, "a")
		if g := r.next(); kernelOf(g) != nil {
			t.Errorf("the process has %q", kernelOf(g))
		}
		r.awaits(t, 7)
		r.wantTold(r.v, wanted(1))
	})
	t.Run("a program that ends with the files leaves the computer held", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.configure(fakeConf{Die: "no kernel"})
		r.gives(orderBoot, "a")
		<-f.Gone
		<-r.served
		r.wantTold(r.v, wanted(1))
		r.wantHeld()
		r.wantFiles()
		r.configure(fakeConf{})
		r.reset()
		if g := r.next(); kernelOf(g) != nil {
			t.Errorf("the process has %q", kernelOf(g))
		}
	})
	t.Run("a program that is lost once the guest was let go is a loss, whether its kernel started or not", func(t *testing.T) {
		for _, text := range []string{"", kernelText} {
			r := newOrderedRig(t)
			r.start(r.v, 1)
			r.gives(orderBoot, "a")
			g := r.next()
			<-r.served
			want := []machine.Act{wanted(1)}
			if text != "" {
				say(g, text)
				want = append(want, handedOver(1))
			}
			r.wantTold(r.v, want...)
			g.Die()
			r.wantTold(r.v, machine.GuestOff{Computer: "host", Start: 1, Resets: 1, Lost: true})
		}
	})
	t.Run("a computer whose boot waits for an image starts from the files at once", func(t *testing.T) {
		r := newOrderedRig(t)
		s := slow(t, isoImage())
		r.boot, r.attached = backend.Boot{Target: "Cd"}, slots("cd", s.URL)
		r.start(r.v, 1)
		r.booted("a")
	})
	t.Run("a kernel that is empty is given to the program like any", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.answersFiles(empty("kernel"))
		size := int64(-1)
		r.serves(func() {
			if st, err := os.Stat(filepath.Join(r.dir, "order-kernel")); err == nil {
				size = st.Size()
			}
		})
		r.booted("a")
		if size != 0 {
			t.Errorf("the file has %d bytes", size)
		}
	})
	t.Run("an initramfs that is empty is none", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.answersFiles(empty("initramfs"))
		r.gives(orderBoot, "a")
		want := []string{"-kernel", r.dir + "/order-kernel", "-append", "a", "-action", "reboot=shutdown"}
		if got := kernelOf(r.next()); !slices.Equal(got, want) {
			t.Errorf("the process has %q, want %q", got, want)
		}
		<-r.served
		r.wantFiles()
	})
}

// empty answers for the files of a boot, the one named with no byte.
func empty(name string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) != name {
			_, _ = w.Write([]byte("a file"))
		}
	}
}

// A kernel that the firmware will not start leaves the computer held, on every architecture, and the disk is never started.
func TestOrderKernelRefused(t *testing.T) {
	stored := func(c *Config) {
		must(t, os.MkdirAll(c.Directory, 0o700))
		must(t, os.WriteFile(filepath.Join(c.Directory, varsFile), firmwareStore(), 0o600))
	}
	setup := func(r *orderedRig) bool {
		b, err := os.ReadFile(filepath.Join(r.dir, varsFile))
		must(t, err)
		word := qemutest.NVStanding(b, "OsIndications")
		return len(word) == 8 && word[0]&1 != 0
	}
	t.Run("the computer is held, untold, and a reset starts it from its disk", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.gives(orderBoot, "a")
		g := r.next()
		<-r.served
		say(g, refusalText)
		<-g.Gone
		r.logs("orders: the host is held, as its firmware could not start the kernel that it was given\n")
		r.wantHeld()
		r.wantTold(r.v, wanted(1))
		r.reset()
		if h := r.next(); kernelOf(h) != nil {
			t.Errorf("the process has %q", kernelOf(h))
		}
	})
	t.Run("the machine is not told that a kernel started which has said nothing", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.gives(orderBoot, "a")
		g := r.next()
		<-r.served
		say(g, wipe)
		g.Heard()
		r.heard(len(wipe))
		r.wantTold(r.v, wanted(1))
	})
	t.Run("the firmware is asked for its setup, where it stays in place of the disk, for that boot alone", func(t *testing.T) {
		r := newOrderedRig(t, stored)
		r.start(r.v, 1)
		if setup(r) {
			t.Error("a boot from the disk is asked for the setup")
		}
		g := r.booted("a")
		if !setup(r) {
			t.Error("the boot from the files is not asked for the setup")
		}
		r.wantTold(r.v, wanted(1), handedOver(1))
		g.Event("SHUTDOWN", `{"guest": true, "reason": "guest-reset"}`)
		r.next().Await("cont")
		if setup(r) {
			t.Error("the boot after it is asked for the setup")
		}
	})
	t.Run("variables that take no asking are no request that the boot lacks", func(t *testing.T) {
		r := newOrderedRig(t, stored)
		r.start(r.v, 1)
		must(t, os.WriteFile(filepath.Join(r.dir, varsFile), []byte("none"), 0o600))
		r.booted("a")
		r.wantTold(r.v, wanted(1), handedOver(1))
	})
}

// What an order's process ends with is followed up in its turn, and has no say once another order has gone before.
func TestOrderFollowUpOvertaken(t *testing.T) {
	for name, do := range map[string]func(r *orderedRig){
		"a kill":  func(r *orderedRig) { r.v.Do(order(backend.Kill, 1)) },
		"a hold":  func(r *orderedRig) { r.v.holdDown(r.v.powered) },
		"a reset": func(r *orderedRig) { r.reset(); r.next().Await("cont") },
	} {
		for what, follow := range map[string]func(*VM, *proc){"reset": (*VM).again, "refusal": (*VM).refused} {
			t.Run("its guest's "+what+" by "+name, func(t *testing.T) {
				r := newOrderedRig(t)
				r.start(r.v, 1)
				g := r.booted("a")
				r.v.mu.Lock()
				p := r.v.cur
				r.v.mu.Unlock()
				do(r)
				<-g.Gone
				r.v.mu.Lock()
				cur, held := r.v.cur, r.v.held
				r.v.mu.Unlock()
				follow(r.v, p)
				r.v.mu.Lock()
				defer r.v.mu.Unlock()
				if r.v.cur != cur || r.v.held != held || len(r.procs) != 0 {
					t.Error("it had its say")
				}
			})
		}
	}
	t.Run("the end of its program by a reset", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.awaits(t, 6)
		r.v.lose(&proc{start: 1, direct: true, out: true}, "")
		r.v.mu.Lock()
		defer r.v.mu.Unlock()
		if r.v.held {
			t.Error("the computer is held beside its host")
		}
	})
}

func TestOrderFiles(t *testing.T) {
	refuse := func(code int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	t.Run("files that another order has overtaken are dropped, and that order is carried out", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.answersFiles(func(w http.ResponseWriter, _ *http.Request) {
			r.gives(orderHold, "")
			w.WriteHeader(http.StatusConflict)
		})
		r.gives(orderBoot, "a")
		<-f.Gone
		r.awaits(t, 8)
		r.wantHeld()
		r.wantTold(r.v)
		r.wantFiles()
	})
	t.Run("a transfer that a newer order cuts has the program asked for its order at once", func(t *testing.T) {
		rests := make(chan clock.Timer)
		r := newOrderedRig(t, func(c *Config) { c.Clock.(*restful).rests = rests })
		f := r.start(r.v, 1)
		<-rests
		transfers := 0
		r.answersFiles(func(w http.ResponseWriter, _ *http.Request) {
			transfers++
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("cut"))
			w.(http.Flusher).Flush()
			r.gives(orderHold, "")
			panic(http.ErrAbortHandler)
		})
		r.gives(orderBoot, "a")
		r.clk.Advance(defaultLimits.ordersPause)
		within(t, "the hold", func() { <-f.Gone }) // a pause before it would wait for the test
		if transfers != 1 {
			t.Errorf("the file was asked for %d times", transfers)
		}
		<-rests
	})
	t.Run("files that did not come are asked for after a pause, if there is no newer order", func(t *testing.T) {
		rests, tries := make(chan clock.Timer), make(chan struct{}, 16)
		r := newOrderedRig(t, func(c *Config) { c.Clock.(*restful).rests = rests })
		r.start(r.v, 1)
		<-rests
		r.answersFiles(func(w http.ResponseWriter, _ *http.Request) {
			tries <- struct{}{}
			w.WriteHeader(http.StatusInternalServerError)
		})
		r.gives(orderBoot, "a")
		for n := range 3 {
			r.clk.Advance(defaultLimits.ordersPause)
			<-rests
			if len(tries) != n+1 {
				t.Errorf("the file was asked for %d times by the pause %d", len(tries), n+1)
			}
		}
	})
	t.Run("files that did not come are asked for again", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		tries := 0
		r.answersFiles(func(w http.ResponseWriter, _ *http.Request) {
			if tries++; tries == 2 {
				r.answersFiles(nil)
			}
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("cut"))
		})
		r.booted("a")
		r.awaits(t, 7)
		if n := strings.Count(r.log.String(), "its kernel did not come"); tries != 2 || n != 1 {
			t.Errorf("tried %d times before, of which the log says %d", tries, n)
		}
	})
	for name, bad := range map[string]struct {
		arguments string
		files     func(http.ResponseWriter, *http.Request)
		says      string
	}{
		"arguments with a line end": {"a\nb", nil, "arguments that no kernel takes"},
		"arguments with a NUL":      {"a\x00b", nil, "arguments that no kernel takes"},
		"arguments that are too long": {strings.Repeat("a", maxArguments+1), nil,
			"arguments that no kernel takes"},
		"a kernel that is too large": {"a", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(maxKernel+1))
		}, "its kernel is too large"},
		"an initramfs that is too large": {"a", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "initramfs") {
				w.Header().Set("Content-Length", fmt.Sprint(maxInitramfs+1))
				return
			}
			_, _ = w.Write([]byte("a kernel"))
		}, "its initramfs is too large"},
	} {
		t.Run("a boot with "+name+" is over, and leaves the host as it is", func(t *testing.T) {
			r := newOrderedRig(t)
			f := r.start(r.v, 1)
			r.answersFiles(bad.files)
			r.gives(orderBoot, bad.arguments)
			r.awaits(t, 7)
			r.wantTold(r.v)
			r.wantFiles()
			if !f.Alive() || !strings.Contains(r.log.String(), bad.says) {
				t.Errorf("the host lives: %v, and the log holds %q", f.Alive(), r.log.String())
			}
		})
	}
	t.Run("a computer that goes off forgets the boot whose files are on their way", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		asked := make(chan struct{})
		r.answersFiles(func(_ http.ResponseWriter, q *http.Request) { close(asked); <-q.Context().Done() })
		r.gives(orderBoot, "a")
		<-asked
		r.v.Do(order(backend.Kill, 1))
		r.awaits(t, 7)
		r.logs("orders: order 7: over, as the computer went off\n")
		r.start(r.v, 2)
		r.wantTold(r.v)
		r.wantFiles()
	})
	t.Run("one that went off and on between two tries does too", func(t *testing.T) {
		rests := make(chan clock.Timer)
		r := newOrderedRig(t, func(c *Config) { c.Clock.(*restful).rests = rests })
		r.start(r.v, 1)
		<-rests // after the first number
		r.clk.Advance(defaultLimits.ordersPause)
		r.answersFiles(refuse(http.StatusInternalServerError))
		r.gives(orderBoot, "a")
		<-rests
		r.answersFiles(nil)
		r.v.Do(order(backend.Kill, 1))
		r.start(r.v, 2)
		r.clk.Advance(defaultLimits.ordersPause)
		<-rests
		r.wantTold(r.v)
		if !strings.Contains(r.log.String(), "orders: order 7: passed over") || len(r.procs) != 0 {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("the VM closes while files are on their way", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		asked := make(chan struct{})
		r.answersFiles(func(_ http.ResponseWriter, q *http.Request) { close(asked); <-q.Context().Done() })
		r.gives(orderBoot, "a")
		<-asked
		within(t, "Close", r.v.Close)
		noneLeft(t)
		r.wantFiles()
	})
}

func TestOrdersOfAnOffComputer(t *testing.T) {
	for _, what := range []string{orderReset, orderBoot} {
		t.Run(what+" is passed over, and the next start is from the disk", func(t *testing.T) {
			r := newOrderedRig(t)
			r.start(r.v, 1)
			r.awaits(t, 6)
			r.v.Do(order(backend.Kill, 1))
			r.gives(what, "a")
			r.awaits(t, 7)
			if f := r.start(r.v, 2); kernelOf(f) != nil {
				t.Errorf("the process has %q", kernelOf(f))
			}
			r.wantTold(r.v)
		})
	}
	t.Run("a hold is of the next start", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.awaits(t, 6)
		r.v.Do(order(backend.Kill, 1))
		r.gives(orderHold, "")
		r.awaits(t, 7)
		r.logs("orders: order 7: the host is held from its next start, as the computer is off\n")
		r.v.Do(order(backend.Start, 2))
		r.wantHeld()
	})
	for _, what := range []string{orderReset, orderBoot} {
		t.Run(what+" ends a hold all the same", func(t *testing.T) {
			r := newOrderedRig(t)
			f := r.start(r.v, 1)
			r.gives(orderHold, "")
			<-f.Gone
			r.awaits(t, 7)
			r.v.Do(order(backend.Kill, 1))
			r.gives(what, "a")
			r.awaits(t, 8)
			r.start(r.v, 2)
		})
	}
	t.Run("nobody is asked before the first start, whose order is the last that is not carried out", func(t *testing.T) {
		r := newOrderedRig(t)
		r.gives(orderHold, "")
		if !r.waitsIn("awaitPower") {
			t.Error("the program was asked")
		}
		f := r.start(r.v, 1)
		r.awaits(t, 7)
		if !f.Alive() {
			t.Error("the host was ended")
		}
	})
	t.Run("one of a time that is over does nothing in the next", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.awaits(t, 6)
		on, _ := r.v.overtake(r.v.era, programOrder{})
		r.v.Do(order(backend.Kill, 1))
		f := r.start(r.v, 2)
		r.v.holdDown(on)
		r.v.wantReset(on, nil, func(string) {})
		if got := f.Sync(); !f.Alive() || len(got) != 0 {
			t.Errorf("the host lives: %v, and was asked %v", f.Alive(), got)
		}
		r.wantTold(r.v)
	})
	t.Run("a hold that stands at first is of the next start too", func(t *testing.T) {
		r := newOrderedRig(t)
		r.change(func() { r.held, r.raw = true, "nonsense" })
		r.start(r.v, 1)
		<-r.asked
		r.v.Do(order(backend.Kill, 1))
		r.change(func() { r.raw = "" })
		r.awaits(t, 6)
		r.logs("orders: the host is held from its next start, as the computer is off\n")
		r.v.Do(order(backend.Start, 2))
		r.wantHeld()
	})
	t.Run("a computer whose launch waits for an image is on", func(t *testing.T) {
		r := newOrderedRig(t)
		s := slow(t, isoImage())
		r.v.Do(startOrder(1, "Cd", slots("cd", s.URL)))
		r.awaits(t, 6)
		r.gives(orderHold, "")
		r.awaits(t, 7)
		r.wantHeld()
	})
	t.Run("so is one that comes as the guest has turned itself off", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		f.GuestShutdown()
		r.wantTold(r.v, off(1))
		r.gives(orderReset, "")
		r.awaits(t, 7)
		r.wantTold(r.v)
	})
}

func TestOrderersThatFail(t *testing.T) {
	t.Run("one that is not there, or goes away, is asked again after each pause, and its next order is carried out",
		func(t *testing.T) {
			rests := make(chan clock.Timer)
			r := newOrderedRig(t, func(c *Config) { c.Clock.(*restful).rests = rests })
			f := r.start(r.v, 1)
			on := func() { r.clk.Advance(defaultLimits.ordersPause) }
			<-rests
			r.server.Close()
			on()
			<-rests
			for len(r.asked) != 0 {
				<-r.asked
			}
			on()
			<-rests
			r.listen(t)
			r.clk.Advance(defaultLimits.ordersPause - 1)
			if len(r.asked) != 0 {
				t.Error("the program was asked before the pause was over")
			}
			r.gives(orderHold, "")
			r.clk.Advance(1)
			<-f.Gone
			if n := strings.Count(r.log.String(), "orders: no program answers\n"); n != 1 {
				t.Errorf("the log holds %q", r.log.String())
			}
		})
	t.Run("one that has no new order in time is asked again, after a pause only if it did not wait", func(t *testing.T) {
		rests := make(chan clock.Timer)
		r := newOrderedRig(t, func(c *Config) { c.Clock.(*restful).rests = rests })
		r.giveUp = make(chan struct{})
		r.start(r.v, 1)
		<-rests
		r.clk.Advance(defaultLimits.ordersPause)
		r.awaits(t, 6)
		r.clk.Advance(ordersWait)
		r.giveUp <- struct{}{}
		r.awaits(t, 6)
		r.giveUp <- struct{}{}
		<-rests
		if r.log.String() != "" {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("one that has begun anew has other numbers, and a smaller one is as new as a larger", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		r.change(func() { r.number, r.order = 3, orderHold })
		<-f.Gone
		r.awaits(t, 3)
		r.wantHeld()
	})
	t.Run("one that has begun anew has no order", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.awaits(t, 6)
		r.change(func() { r.number, r.order = 0, "" })
		r.awaits(t, 0)
		if !f.Alive() {
			t.Error("the host was ended")
		}
		r.gives(orderHold, "")
		<-f.Gone
	})
	t.Run("an order that is not known is passed over", func(t *testing.T) {
		r := newOrderedRig(t)
		f := r.start(r.v, 1)
		r.gives("explode", "")
		r.awaits(t, 7)
		if !f.Alive() || !strings.Contains(r.log.String(), "orders: order 7: one that is not known\n") ||
			strings.Contains(r.log.String(), "explode") {
			t.Errorf("the host lives: %v, and the log holds %q", f.Alive(), r.log.String())
		}
	})
	t.Run("one that answers nonsense, or without end, is asked again", func(t *testing.T) {
		for _, raw := range []string{`{"order":"hold"}`,
			`{"number":7,"order":"hold","more":"` + strings.Repeat("a", maxAnswer) + `"}`} {
			r := newOrderedRig(t)
			f := r.start(r.v, 1)
			r.awaits(t, 6)
			r.change(func() { r.raw = raw })
			r.awaits(t, 6)
			r.awaits(t, 6)
			if !f.Alive() {
				t.Error("the host was ended")
			}
			r.change(func() { r.raw = "" })
			r.gives(orderHold, "")
			<-f.Gone
			if n := strings.Count(r.log.String(), errNonsense.Error()); n != 1 {
				t.Errorf("the log holds %q", r.log.String())
			}
		}
	})
	t.Run("one that holds its answer past what it was asked is given up", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.awaits(t, 6)
		r.clk.Advance(ordersWait + defaultLimits.ordersAnswer)
		r.awaits(t, 6)
	})
	t.Run("the VM closes while it waits for the first start", func(t *testing.T) {
		r := newOrderedRig(t)
		within(t, "Close", r.v.Close)
		noneLeft(t)
	})
	t.Run("the VM closes while it waits for one", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.awaits(t, 6)
		within(t, "Close", r.v.Close)
		noneLeft(t)
	})
}

func TestParseProgramOrder(t *testing.T) {
	n := func(n uint64) *uint64 { return &n }
	for text, want := range map[string]programOrder{
		`{"number":7}`:             {Number: n(7)},
		`{"number":0}`:             {Number: n(0)},
		`{"number":7,"held":true}`: {Number: n(7), Held: true},
		`{"number":7,"order":"boot","arguments":"a b","more":[1]}`: {Number: n(7), Order: "boot", Arguments: "a b"},
	} {
		if got, err := parseProgramOrder([]byte(text)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s is %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "{}", "null", "[]", `{"order":"boot"}`, `{"number":-1}`, `{"number":1.5}`, `{"number":"7"}`,
		`{"number":7,"order":1}`, `{"number":7,"held":1}`, `{"number":7,"arguments":["a"]}`, `{"number":7} x`,
		`{"number":7,"more":"` + strings.Repeat("a", maxAnswer) + `"}`} {
		if got, err := parseProgramOrder([]byte(text)); err == nil {
			t.Errorf("%.60s is %+v, want no order", text, got)
		}
	}
}

func FuzzParseProgramOrder(f *testing.F) {
	for _, s := range []string{`{"number":7}`, `{"number":7,"order":"boot","arguments":"a b"}`, `{"order":"boot"}`, "null",
		`{"number":-1}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		o, err := parseProgramOrder(b)
		if (err == nil) != (o.Number != nil) {
			t.Fatalf("%q is %+v, %v", b, o, err)
		}
		if err == nil && bootable(o.Arguments) && strings.ContainsAny(o.Arguments, "\x00\n") {
			t.Fatalf("%q is bootable", o.Arguments)
		}
	})
}
