// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

func off(start uint64) machine.Act { return machine.GuestOff{Computer: "host", Start: start} }

func lost(start uint64) machine.Act {
	return machine.GuestOff{Computer: "host", Start: start, Lost: true}
}

// lostFor is lost where the cause is known.
func lostFor(start uint64, cause string) machine.Act {
	return machine.GuestOff{Computer: "host", Start: start, Lost: true, Cause: cause}
}

func guestReset(start uint64) machine.Act { return machine.GuestReset{Computer: "host", Start: start} }

func TestRefusals(t *testing.T) {
	refuse := func(constraint string) machine.Result {
		return machine.Result{Outcome: machine.Refused, Constraint: constraint}
	}
	// refuseFirst has the machine refuse the first word it is told, and take the rest.
	refuseFirst := func(r *rig, constraint string) {
		first := true
		r.verdict = func(machine.Act) machine.Result {
			if first {
				first = false
				return refuse(constraint)
			}
			return machine.Result{Outcome: machine.Applied}
		}
	}
	t.Run("an off refused for a transition is told again after the next order, once, if still off", func(t *testing.T) {
		r := newRig(t)
		refuseFirst(r, "transition")
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		v.Do(order(backend.NMI, 1))
		r.wantTold(v, off(1))
		v.Do(order(backend.NMI, 1))
		r.wantTold(v)
	})
	t.Run("and it is told again by whichever order comes", func(t *testing.T) {
		for _, op := range []backend.Op{backend.Press, backend.NMI} {
			r := newRig(t)
			refuseFirst(r, "transition")
			v := r.open()
			f := r.start(v, 1)
			f.GuestShutdown()
			r.wantTold(v, off(1))
			v.Do(order(op, 1))
			r.wantTold(v, off(1))
		}
	})
	t.Run("not after a reset, which starts the guest that is off, and not after an order that ends it", func(t *testing.T) {
		for _, c := range []struct {
			op    backend.Op
			start uint64
		}{{backend.Reset, 1}, {backend.Kill, 1}, {backend.Start, 2}} {
			t.Run(string(c.op), func(t *testing.T) {
				r := newRig(t)
				refuseFirst(r, "transition")
				v := r.open()
				f := r.start(v, 1)
				f.GuestShutdown()
				r.wantTold(v, off(1))
				v.Do(order(c.op, c.start))
				if c.op != backend.Kill {
					r.next()
				}
				v.settled(map[bool]int{true: liveNone, false: liveProcess}[c.op == backend.Kill])
				r.wantTold(v)
			})
		}
	})
	t.Run("an off refused as stale, or in any other way, is dropped", func(t *testing.T) {
		for _, constraint := range []string{"stale-start", "other"} {
			r := newRig(t)
			refuseFirst(r, constraint)
			v := r.open()
			f := r.start(v, 1)
			f.GuestShutdown()
			r.wantTold(v, off(1))
			v.Do(order(backend.NMI, 1))
			r.wantTold(v)
		}
	})
	t.Run("an order carried out while the off is being told does not leave it unheard", func(t *testing.T) {
		r := newRig(t)
		inTell, release := make(chan struct{}), make(chan struct{})
		calls := 0
		r.verdict = func(machine.Act) machine.Result {
			calls++
			if calls == 1 {
				inTell <- struct{}{}
				<-release
				return refuse("transition")
			}
			return machine.Result{Outcome: machine.Applied}
		}
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		<-inTell
		v.Do(order(backend.NMI, 1))
		close(release)
		r.wantTold(v, off(1), off(1))
	})
	t.Run("an order that ends the process while the off is being told leaves nothing to tell again", func(t *testing.T) {
		r := newRig(t)
		inTell, release := make(chan struct{}), make(chan struct{})
		calls := 0
		r.verdict = func(machine.Act) machine.Result {
			if calls++; calls == 1 {
				inTell <- struct{}{}
				<-release
				return refuse("transition")
			}
			return machine.Result{Outcome: machine.Applied}
		}
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		<-inTell
		v.Do(order(backend.Kill, 1))
		close(release)
		r.wantTold(v, off(1))
		v.Do(order(backend.Start, 2))
		r.next()
		v.settled(liveProcess)
		r.wantTold(v)
	})
	t.Run("a guest's reset the machine refused is not told again", func(t *testing.T) {
		r := newRig(t)
		refuseFirst(r, "transition")
		v := r.open()
		f := r.start(v, 1)
		f.GuestReset()
		r.wantTold(v, guestReset(1))
		v.Do(order(backend.NMI, 1))
		r.wantTold(v)
	})
	t.Run("a loss refused for a transition is told again", func(t *testing.T) {
		r := newRig(t)
		refuseFirst(r, "transition")
		v := r.open()
		f := r.start(v, 1)
		f.Die()
		r.wantTold(v, lost(1))
		v.Do(order(backend.Press, 1))
		r.wantTold(v, lost(1))
	})
}

func TestClose(t *testing.T) {
	t.Run("ends the process, and no goroutine is left", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during a start that waits for the program's greeting", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, 1)); close(done) }()
		f := r.next()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		v.Close()
		<-done
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during an order that waits for an answer", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "inject-nmi"})
		f := r.start(v, 1)
		done := make(chan struct{})
		go func() { v.Do(order(backend.NMI, 1)); close(done) }()
		if err := r.clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		v.Close()
		<-done
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.wantTold(v)
	})
	t.Run("during a Tell that waits on the caller of Close: Close does not wait for it, and it ends after", func(t *testing.T) {
		r := newRig(t)
		inTell, release := make(chan struct{}), make(chan struct{})
		r.verdict = func(machine.Act) machine.Result {
			inTell <- struct{}{}
			<-release
			return machine.Result{Outcome: machine.Refused, Constraint: "transition"}
		}
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		f.GuestReset()
		<-inTell
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		close(release)
		v.Close() // a later Close, which need not wait for the Tell either
		noneLeft(t)
		r.wantTold(v, off(1))
		v.Do(order(backend.Press, 1))
		r.wantTold(v)
	})
	t.Run("takes away the socket the killed program listened at", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		r.start(v, 1)
		path := filepath.Join(v.cfg.Directory, ipmiSocket)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		v.Close()
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Close left the socket (%v)", err)
		}
	})
	t.Run("twice, and at once", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() { defer wg.Done(); v.Close() }()
		}
		wg.Wait()
		v.Close()
		if f.Alive() {
			t.Error("the process is left")
		}
		noneLeft(t)
		r.open()
	})
	t.Run("during a start, however early it comes", func(t *testing.T) {
		for i := range 20 {
			r := newRig(t)
			v := r.open()
			var wg sync.WaitGroup
			wg.Go(func() { v.Do(order(backend.Start, 1)) })
			time.Sleep(time.Duration(i) * 100 * time.Microsecond) // each Close comes at another moment of the start
			v.Close()
			wg.Wait()
			noneLeft(t)
			r.wantTold(v)
			for len(r.procs) > 0 {
				if p := <-r.procs; p.Alive() {
					t.Error("a process is left")
				}
			}
		}
	})
	t.Run("a Do after Close does nothing", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		v.Close()
		for _, op := range []backend.Op{backend.Start, backend.Reset, backend.Press, backend.NMI, backend.Kill} {
			v.Do(order(op, 1))
		}
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		noneLeft(t)
	})
}

// Events, orders and Close from many goroutines at once.
func TestConcurrent(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				f.GuestReset()
				f.Event("RESUME", `{}`)
			}
			f.GuestShutdown()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, o := range []backend.Order{order(backend.Press, 1), order(backend.NMI, 1), order(backend.Reset, 1),
			order(backend.Start, 2), order(backend.Reset, 2), order(backend.Press, 2), order(backend.Kill, 2),
			order(backend.Start, 3), order(backend.Press, 3)} {
			v.Do(o)
		}
	}()
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); v.Close() }()
	}
	wg.Wait()
	v.Close()
	noneLeft(t)
	for len(r.procs) > 0 {
		if p := <-r.procs; p.Alive() {
			t.Error("a process is left")
		}
	}
}
