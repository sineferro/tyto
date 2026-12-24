// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
)

// broken is a machine, and a destination, in which each call is a bug.
type broken struct{ machine.Machine }

func (broken) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) { panic("a bug in the machine") }
func (broken) RoundTrip(*http.Request) (*http.Response, error)        { panic("a bug in the destination") }

// A panic in what the controller runs of itself comes to its guard, by when the controller holds none of its locks: whoever
// replaces it takes them to read its state.
func TestGuard(t *testing.T) {
	for name, run := range map[string]func(s *Sim){
		"what follows the machine": func(s *Sim) { s.Follow(t.Context()) },
		"the logs' wake":           func(s *Sim) { s.book.wakeAt(s.clk.Now().Add(time.Second)) },
		"the watch of an update": func(s *Sim) {
			f := &flight{run: 1}
			s.updates.begin(f, task{id: 1})
			s.goWatch(s.updates, f)
		},
		"a refused update's end": func(s *Sim) {
			f := &flight{run: 1, cfg: &Update{}, refusal: &TaskEnd{}}
			s.updates.begin(f, task{id: 1})
			s.refuseAfter(f, time.Second, false)
		},
		"a refused update's apply": func(s *Sim) {
			f := &flight{run: 1, cfg: &Update{Phases: &Phases{}}, refusal: &TaskEnd{}}
			s.updates.begin(f, task{id: 1})
			s.refuseAfter(f, time.Second, true)
		},
		"a push": func(s *Sim) {
			sub := &subscription{destination: "http://example.invalid/d", queue: make(chan []byte, 1)}
			sub.queue <- []byte(`{}`)
			s.book.mu.Lock()
			defer s.book.mu.Unlock()
			s.book.sent.start(t.Context(), true)
			s.book.sent.run(sub)
		},
	} {
		t.Run(name, func(t *testing.T) {
			caught := make(chan any, 1)
			guard := func(f func()) {
				defer func() { caught <- recover() }()
				f()
			}
			base := clock.NewDriven(time.Unix(0, 0))
			clk := nodeclock.Guarded(base, guard)
			svc := &Events{Interval: time.Minute, EventService: platform.EventService{Timeout: time.Second}}
			s := &Sim{m: broken{}, guard: guard, clk: clk, updates: newUpdating(), book: &logbook{m: broken{}, clk: clk,
				sent: &sender{svc: svc, clk: clk, guard: guard, client: &http.Client{Transport: broken{}}}}}
			run(s)
			base.Advance(time.Second)
			select {
			case p := <-caught:
				if p == nil {
					t.Error("the guard ran it with no panic")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no panic came to the guard")
			}
			if !s.updates.mu.TryLock() || !s.book.mu.TryLock() {
				t.Error("the controller holds a lock past the panic")
			}
		})
	}
}

// A panic in what a request or the node has the controller do leaves none of its locks held either.
func TestPanicLeavesNoLock(t *testing.T) {
	for name, run := range map[string]func(s *Sim){
		"a reset":                       func(s *Sim) { s.book.rebooted(s.clk.Now().Add(time.Second)) },
		"the memory of a stale surface": func(s *Sim) { s.Memory() },
	} {
		t.Run(name, func(t *testing.T) {
			clk := clock.NewDriven(time.Unix(0, 0))
			s := &Sim{m: broken{}, clk: clk, updates: newUpdating(), book: &logbook{m: broken{}, clk: clk}}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("it ran with no panic")
					}
				}()
				run(s)
			}()
			if !s.book.mu.TryLock() {
				t.Error("the logs' lock is held past the panic")
			}
		})
	}
}
