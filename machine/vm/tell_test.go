// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qmp"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

func TestHostLost(t *testing.T) {
	t.Run("a process that is lost is told so, and the next start runs a new one", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.GuestReset()
		f.GuestReset()
		f.Sync()
		f.Die()
		r.wantTold(v, guestReset(1), guestReset(1), lost(1))
		v.Do(order(backend.Kill, 1))
		v.Do(order(backend.Start, 2))
		g := r.next()
		if g.PID == f.PID || len(g.Sync()) != 2 {
			t.Error("the next start did not run a new process")
		}
		r.wantTold(v)
	})
	t.Run("a kill of ours is no loss, with or without the guest's shutdown before it", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		v.Do(order(backend.Kill, 1))
		<-f.Gone
		v.settled(liveNone)
		r.wantTold(v)

		g := r.start(v, 2)
		g.GuestShutdown()
		r.wantTold(v, off(2))
		v.Do(order(backend.Kill, 2))
		v.settled(liveNone)
		r.wantTold(v)
	})
	t.Run("the process going after the guest's shutdown is one off", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		f.Die()
		v.settled(liveNone)
		r.wantTold(v)
	})
	t.Run("an event of the guest's own only, and only while it runs", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.Event("SHUTDOWN", `{"guest": false, "reason": "host-qmp-quit"}`)
		f.Event("RESET", `{"guest": false, "reason": "host-qmp-system-reset"}`)
		f.Event("RESET", `{"reason": "no guest word"}`)
		f.Event("RESUME", `{"guest": true}`)
		f.Event("RESET", `[1]`)
		f.GuestReset()
		f.GuestShutdown()
		f.GuestShutdown()
		f.GuestReset()
		f.Sync()
		r.wantTold(v, guestReset(1), off(1))
	})
	t.Run("a stale start's events and losses are not told", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		g := r.start(v, 2)
		<-f.Gone
		g.Die()
		r.wantTold(v, lost(2))
	})
}

func TestBoundedTelling(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	inTell := make(chan struct{}, 1)
	first := true
	r.verdict = func(machine.Act) machine.Result {
		if first {
			first = false
			inTell <- struct{}{}
			<-release
		}
		return machine.Result{Outcome: machine.Applied}
	}
	v := r.open()
	f := r.start(v, 1)
	f.GuestReset()
	<-inTell
	for range 3 * maxTold {
		f.GuestReset()
	}
	f.GuestShutdown()
	v.mu.Lock()
	for len(v.queue) < maxTold+1 {
		v.cond.Wait()
	}
	v.mu.Unlock()
	close(release)
	n, offs := 0, 0
	for offs == 0 {
		select {
		case a := <-r.told:
			n++
			if a == off(1) {
				offs++
			}
		case <-time.After(failsafe):
			t.Fatal("the off was not told")
		}
	}
	if n != maxTold+2 {
		t.Errorf("told %d words, want the bound %d and the one in Tell and the off", n, maxTold+2)
	}
}

// An event of a process that has been ended is not the guest's of the start that runs, even where a reset gives both the same
// number. The event is held at the handler's door until the order has ended the process.
func TestEventOfAnEndedProcess(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	v.mu.Lock()
	f.GuestShutdown()
	f.Sync()
	v.cur.ours = true
	v.mu.Unlock()
	v.Do(order(backend.Kill, 1))
	v.settled(liveNone)
	r.wantTold(v)
}

// The run that proves the settings is held stopped, so whatever its monitor says happened to a guest is a malfunction, and
// none of it is the machine's to hear.
func TestEventOfTheProof(t *testing.T) {
	r := newRig(t)
	v := r.clocked(&reading{})
	for _, e := range []qmp.Event{
		{Name: "RESET", Data: json.RawMessage(`{"guest": true, "reason": "guest-reset"}`)},
		{Name: "SHUTDOWN", Data: json.RawMessage(`{"guest": true, "reason": "guest-shutdown"}`)},
		{Name: "RTC_CHANGE", Data: json.RawMessage(`{"offset": 60}`)},
	} {
		v.event(&proc{start: proofStart}, e)
	}
	r.wantTold(v)
}
