// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

const bootLine = "BdsDxe: starting Boot0001 \"UEFI disk\" from PciRoot(0x0)/Pci(0x4,0x0)/NVMe(0x1,00-00)\r\n"

func booted(start uint64, found bool) machine.Act {
	return machine.GuestBoot{Computer: "host", Start: start, Found: found}
}

// say has the fake write text to its console.
func say(f *fake, text string) { f.Tell(map[string]any{"console": text}) }

// heard waits for the machine to be told this much console text, and returns it.
func (r *rig) heard(n int) string {
	r.t.Helper()
	var got strings.Builder
	for got.Len() < n {
		select {
		case w := <-r.said:
			if w.Start != 1 || w.Computer != "host" {
				r.t.Fatalf("told text of %+v", w)
			}
			got.WriteString(w.Text)
		case <-time.After(failsafe):
			r.t.Fatalf("told only %d of %d bytes", got.Len(), n)
		}
	}
	return got.String()
}

// What a guest writes to its console is told to the machine in order, with its firmware's word on the boot among the guest's
// other words, and a guest that resets has the firmware's word looked for again.
func TestConsoleToMachine(t *testing.T) {
	t.Run("text is told in order, in pieces no larger than a word of it holds", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		text := strings.Repeat("0123456789", 900)
		say(f, text)
		if got := r.heard(len(text)); got != text {
			t.Errorf("heard %d bytes, not the %d written", len(got), len(text))
		}
		r.wantTold(v)
	})
	t.Run("the firmware's handover is told once, between the text before it and after", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		say(f, bootLine)
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, booted(1, true))
		r.heard(2 * len(bootLine))
	})
	t.Run("a guest's reset has the handover looked for again, and text before it is not the new boot's", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		say(f, "BdsDxe: starting Boot0001 \"x\" from Fv(")
		f.GuestReset()
		r.wantTold(v, guestReset(1))
		say(f, "7CB8BDC9-F8EB-4F34-AAEA-3EE4AF6516A1)\r\n"+bootLine)
		f.Sync()
		r.wantTold(v, booted(1, true))
	})
	t.Run("the VM's own reset does the same, and a new process starts afresh", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, booted(1, true))
		v.Do(order(backend.Reset, 1))
		f.Event("RESET", `{"guest": false, "reason": "host-qmp-system-reset"}`)
		v.Do(order(backend.NMI, 1)) // its answer follows the event on the monitor, so the event has been taken
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, booted(1, true))
		g := r.start(v, 2)
		<-f.Gone
		say(g, bootLine)
		g.Sync()
		r.wantTold(v, booted(2, true))
	})
	t.Run("the last words of a process that is killed are told", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		say(f, "last words")
		f.Sync()
		v.Do(order(backend.Kill, 1))
		<-f.Gone
		if got := r.heard(len("last words")); got != "last words" {
			t.Errorf("heard %q", got)
		}
	})
	t.Run("however much a guest writes, a machine that keeps up is told it all", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		for i := range 3 * maxText / (16 << 10) {
			text := strings.Repeat(string(rune('a'+i)), 16<<10)
			say(f, text)
			if got := r.heard(len(text)); got != text {
				t.Fatalf("piece %d came as %d other bytes", i, len(got))
			}
		}
	})
	t.Run("of the firmware's words that wait past the bound the last stays", func(t *testing.T) {
		r := newRig(t)
		gate, inTell := make(chan struct{}), make(chan struct{}, 1)
		r.verdict = func(machine.Act) machine.Result {
			select {
			case inTell <- struct{}{}:
			default:
			}
			<-gate
			return machine.Result{Outcome: machine.Applied}
		}
		v := r.open()
		f := r.start(v, 1)
		f.GuestReset()
		<-inTell
		say(f, none)
		want := []machine.Act{guestReset(1)}
		for range maxTold {
			f.GuestReset()
		}
		for range maxTold - 1 {
			want = append(want, guestReset(1))
		}
		v.mu.Lock()
		for v.words() < maxTold {
			v.cond.Wait()
		}
		v.mu.Unlock()
		v.Do(order(backend.NMI, 1)) // its answer follows the resets
		say(f, bootLine)
		f.Sync()
		within(t, "the last word", func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			for !slices.ContainsFunc(v.queue, func(w told) bool { return w.act == booted(1, true) }) {
				v.cond.Wait()
			}
		})
		close(gate)
		r.wantTold(v, append(want, booted(1, true))...)
	})
	t.Run("the text that waits for the machine is bounded and keeps the last of it", func(t *testing.T) {
		r := newRig(t)
		gate := make(chan struct{})
		defer close(gate) // deferred, so that a failure leaves no goroutine in Tell for the tests after it
		r.verdict = func(machine.Act) machine.Result { <-gate; return machine.Result{Outcome: machine.Applied} }
		v := r.open()
		f := r.start(v, 1)
		f.GuestReset()
		// Heard before there is text, or it may come after all the text. Tell is held, so nothing more is waited for.
		select {
		case a := <-r.told:
			if a != guestReset(1) {
				t.Fatalf("told %+v", a)
			}
		case <-time.After(failsafe):
			t.Fatal("the reset is not told")
		}
		for i := range 40 {
			say(f, strings.Repeat(string(rune('a'+i%26)), 4<<10))
		}
		say(f, "the end")
		f.Sync()
		most := 0
		within(t, "the last of the text", func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			for {
				most = max(most, v.waits)
				n := len(v.queue)
				if n > 0 && v.queue[n-1].act == nil && strings.HasSuffix(string(v.queue[n-1].text), "the end") {
					return
				}
				v.cond.Wait()
			}
		})
		if most > maxText {
			t.Fatalf("holds %d bytes", most)
		}
	})
}

// toldLog is every word and all text that the machine was told, the text of words that follow each other as one.
type toldLog struct {
	mu   sync.Mutex
	said []string
}

func (l *toldLog) take(a machine.Act) machine.Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, text := a.(machine.GuestWrote)
	switch n := len(l.said); {
	case !text:
		l.said = append(l.said, fmt.Sprintf("%T", a))
	case n > 0 && strings.HasPrefix(l.said[n-1], "text:"):
		l.said[n-1] += w.Text
	default:
		l.said = append(l.said, "text:"+w.Text)
	}
	return machine.Result{Outcome: machine.Applied}
}

func (l *toldLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.said)
}

// The last text of a process is read to its end before the process is given up, whoever ended it.
func TestLastWords(t *testing.T) {
	text := strings.Repeat("last words ", 4<<10)
	for name, c := range map[string]struct {
		end  func(v *VM, f *fake)
		want []string
	}{
		"killed by an order": {func(v *VM, _ *fake) { v.Do(order(backend.Kill, 1)) }, []string{"text:" + text}},
		"lost":               {func(_ *VM, f *fake) { f.Die() }, []string{"text:" + text, "machine.GuestOff"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			var l toldLog
			r.verdict = l.take
			v := r.open()
			f := r.start(v, 1)
			p := v.cur
			p.reading.Lock() // the console is not read until the process has gone and its last words are waited for
			say(f, text)
			f.Sync()
			done := make(chan struct{})
			go func() { c.end(v, f); close(done) }()
			err := r.clk.BlockUntil(1, failsafe)
			p.reading.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			<-done
			v.settled(liveNone)
			r.drained(v)
			if got := l.all(); !slices.Equal(got, c.want) {
				t.Errorf("told %d words, %.40q", len(got), got)
			}
		})
	}
}

// stranded is a process with a console that nothing reads or writes but the test, at its other end.
func stranded(t *testing.T) (*proc, *os.File) {
	t.Helper()
	conn, theirs, err := child.Pair()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := conn.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); theirs.Close() })
	return &proc{Process: &child.Process{Console: conn, Theirs: theirs}, start: 1, rc: rc,
		typed: newTyping(theirs, func(string) {})}, theirs
}

// A shutdown or reset is told after the text that the console holds then, as far as a bound.
func TestTextBeforeEvent(t *testing.T) {
	own := []byte(`{"guest":true}`)
	t.Run("a shutdown after the text before it", func(t *testing.T) {
		r := newRig(t)
		var l toldLog
		r.verdict = l.take
		v := r.open()
		p, theirs := stranded(t)
		if _, err := theirs.WriteString("goodbye"); err != nil {
			t.Fatal(err)
		}
		v.event(p, qmp.Event{Name: "SHUTDOWN", Data: own})
		r.drained(v)
		if got := l.all(); !slices.Equal(got, []string{"text:goodbye", "machine.GuestOff"}) {
			t.Errorf("told %q", got)
		}
	})
	t.Run("a guest that writes without end holds no event up", func(t *testing.T) {
		p, theirs := stranded(t)
		more := []byte("without end")
		_, _ = theirs.Write(more)
		taken, over := 0, false
		within(t, "the event", func() {
			p.settle(make([]byte, readBuffer), func(b []byte) {
				if taken += len(b); taken < 2*maxSettle {
					_, _ = theirs.Write(more)
				}
			}, func() { over = true })
		})
		if !over || taken < maxSettle || taken >= 2*maxSettle {
			t.Errorf("settled %v, having taken %d bytes", over, taken)
		}
	})
	t.Run("text that a read has taken in hand is taken before the rest", func(t *testing.T) {
		p, theirs := stranded(t)
		var got []byte
		settled := make(chan struct{})
		take := func(b []byte) { got = append(got, b...) }
		_, _ = theirs.WriteString("one ")
		p.pull(make([]byte, 16), func(b []byte) {
			_, _ = theirs.WriteString("two")
			go func() { p.settle(make([]byte, 16), take, func() {}); close(settled) }()
			for range 1000 {
				runtime.Gosched()
			}
			take(b)
		})
		<-settled
		if string(got) != "one two" {
			t.Errorf("took %q", got)
		}
	})
}

// A guest the machine stops is stopped by the monitor, and let go by it, and a stopped guest that is reset goes on.
func TestPauseOfGuest(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	v.Do(order(backend.Pause, 2))
	v.Do(order(backend.Resume, 1))
	v.Do(order(backend.Pause, 1))
	v.Do(order(backend.Pause, 1))
	v.Do(order(backend.Resume, 1))
	v.Do(order(backend.Pause, 1))
	v.Do(order(backend.Reset, 1))
	if got, want := f.Sync(), []string{"stop", "cont", "stop", "system_reset", "cont"}; !slices.Equal(got, want) {
		t.Errorf("the process was asked %v, want %v", got, want)
	}
	v.Do(order(backend.Reset, 1))
	if got, want := f.Sync(), []string{"system_reset"}; !slices.Equal(got, want) {
		t.Errorf("a reset of a guest that goes on asked %v, want %v", got, want)
	}
}

// A guest that the program stopped by itself, as it does where KVM gives up, is logged and goes on at the next reset. The stop
// that the machine asked for is neither, nor the one that follows the guest's turning itself off.
func TestStopOfItsOwn(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	resets := func(want ...string) {
		t.Helper()
		v.Do(order(backend.Reset, 1))
		if got := f.Sync(); !slices.Equal(got, want) {
			t.Errorf("the process was asked %v, want %v", got, want)
		}
	}
	tells := func(event string) {
		f.Event(event, "{}")
		f.Heard()
	}
	const said = "stopped the guest by itself"
	logged := func(want int) {
		t.Helper()
		if log := r.log.String(); strings.Count(log, said) != want {
			t.Errorf("the log has not %d stops: %q", want, log)
		}
	}
	stopsItself := func() {
		t.Helper()
		f.Event("STOP", "{}")
		r.log.Next(t, said)
	}
	v.Do(order(backend.Pause, 1))
	tells("STOP")
	v.Do(order(backend.Resume, 1))
	tells("RESUME")
	resets("stop", "cont", "system_reset")
	if log := r.log.String(); log != "" {
		t.Errorf("the log says %q", log)
	}
	stopsItself()
	resets("system_reset", "cont")
	tells("RESUME")
	resets("system_reset")

	stopsItself()
	v.Do(order(backend.Pause, 1)) // of which the program tells nothing, as the guest does not run
	v.Do(order(backend.Resume, 1))
	tells("RESUME")
	resets("stop", "cont", "system_reset")
	stopsItself()
	resets("system_reset", "cont")
	tells("RESUME")

	f.GuestShutdown()
	tells("STOP")
	f.Die()
	v.settled(1) // its events have all been taken
	logged(3)
}

// A stop that the program refused is not one that it will tell of: the guest is not paused, and a stop that the program makes
// later is its own.
func TestRefusedPause(t *testing.T) {
	r := newRig(t)
	v := r.open()
	r.configure(fakeConf{Refuse: "stop"})
	f := r.start(v, 1)
	v.Do(order(backend.Pause, 1))
	v.Do(order(backend.Resume, 1))
	if got, want := f.Sync(), []string{"stop"}; !slices.Equal(got, want) {
		t.Errorf("the process was asked %v, want %v", got, want)
	}
	f.Event("STOP", "{}")
	r.log.Await(t, "stopped the guest by itself")
	v.Do(order(backend.Reset, 1))
	if got, want := f.Sync(), []string{"system_reset", "cont"}; !slices.Equal(got, want) {
		t.Errorf("the process was asked %v, want %v", got, want)
	}
}

// What is attached to the computer is no business of the guest yet: its orders ask the process for nothing.
func TestAttachedOrders(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	attached := backend.Attached{Media: `{"Slot":"//share.example/a.iso"}`, Cables: `["eth0"]`}
	v.Do(backend.Order{Op: backend.Media, Start: 1, Attached: attached})
	v.Do(backend.Order{Op: backend.Cable, Start: 1, Attached: attached})
	v.Do(order(backend.NMI, 1))
	if got, want := f.Sync(), []string{"inject-nmi"}; !slices.Equal(got, want) {
		t.Errorf("the process was asked %v, want %v", got, want)
	}
}

// What the machine has typed reaches the console of the guest that runs, and only that.
func TestTypedOrder(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	v.Do(backend.Order{Op: backend.Type, Start: 2, Data: "wrong"})
	v.Do(backend.Order{Op: backend.Type, Start: 1, Data: "right"})
	if got := f.Typed(5); got != "right" {
		t.Errorf("typed %q", got)
	}
	v.Do(order(backend.Kill, 1))
	<-f.Gone
	v.Do(backend.Order{Op: backend.Type, Start: 1, Data: "late"})
}

// What a guest has not read of what was typed is held to a bound, and is gone with a reset.
func TestTypedUnread(t *testing.T) {
	// deaf is a guest at which each byte of text was typed by itself, and which has read none.
	deaf := func(t *testing.T, text string) (*rig, *VM, *fake) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Deaf: true})
		f := r.start(v, 1)
		for _, c := range text {
			v.Do(backend.Order{Op: backend.Type, Start: 1, Data: string(c)})
		}
		return r, v, f
	}
	long := strings.Repeat("0123456789abcdef", maxTyped/16)
	t.Run("past the bound a typing is lost, until the guest has read", func(t *testing.T) {
		_, v, f := deaf(t, long+"lost")
		f.Listen()
		if got := f.Typed(maxTyped); got != long {
			t.Errorf("the guest read %d bytes, not the %d it was to", len(got), len(long))
		}
		v.Do(backend.Order{Op: backend.Type, Start: 1, Data: "more"})
		if got := f.Typed(maxTyped + 4); got != long+"more" {
			t.Errorf("the guest read %q after", got[maxTyped:])
		}
	})
	for name, reset := range map[string]func(r *rig, v *VM, f *fake){
		"that the machine orders": func(_ *rig, v *VM, _ *fake) {
			v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1})
		},
		"of the guest's own": func(r *rig, v *VM, f *fake) {
			f.GuestReset()
			r.wantTold(v, guestReset(1))
		},
	} {
		t.Run("a reset "+name+" drops it all", func(t *testing.T) {
			r, v, f := deaf(t, long)
			reset(r, v, f)
			v.Do(backend.Order{Op: backend.Type, Start: 1, Data: "new"})
			f.Listen()
			if got := f.Typed(3); got != "new" {
				t.Errorf("the guest of the boot after it read %.20q", got)
			}
		})
	}
}
