// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/null"
)

// broken is a machine, and a destination, in which each call is a bug.
type broken struct{ machine.Machine }

func (broken) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) { panic("a bug in the machine") }
func (broken) RoundTrip(*http.Request) (*http.Response, error)        { panic("a bug in the destination") }

// A panic in what the controller runs of itself comes to its guard, by when the controller holds none of its locks: whoever
// replaces it takes them to read its state.
func TestGuard(t *testing.T) {
	for name, run := range map[string]func(s *Sim){
		"what follows the machine":         func(s *Sim) { s.Follow(t.Context()) },
		"the logs on the machine's writer": func(s *Sim) { s.LogHook().Shown() },
		"the logs' wake":                   func(s *Sim) { s.book.wakeAt(s.clk.Now().Add(time.Second)) },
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
			clk := clock.Guarded(base, guard)
			svc := &Events{Interval: time.Minute, EventService: platform.EventService{Timeout: time.Second}}
			s := &Sim{m: broken{}, guard: guard, clk: clk, book: &logbook{m: broken{}, clk: clk,
				sent: &sender{svc: svc, clk: clk, guard: guard, client: &http.Client{Transport: broken{}}}}}
			run(s)
			base.Advance(time.Second)
			if await.Within(t, caught, "a panic to come to the guard") == nil {
				t.Error("the guard ran it with no panic")
			}
			if !s.book.mu.TryLock() {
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
			s := &Sim{m: broken{}, clk: clk, updates: update.New(update.Controller{}, nil), book: &logbook{m: broken{}, clk: clk}}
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

// unreadable is a capture of which one resource cannot be read without a panic.
type unreadable struct{ ticking }

func (u unreadable) Captured(path string) (Resource, bool) {
	if path == "/redfish/v1/Broken" {
		panic("a bug in the capture")
	}
	return u.ticking.Captured(path)
}

// The request that had the controller panic is in its log, as one that got no answer.
func TestPanicIsLogged(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	s, err := New(unreadable{ticking{clk}}, testErrs, null.New(clk), clk, WithSessions(Sessions{Seed: []byte("seed"),
		Profile: logRules, Accounts: []Account{{UserName: "lock-admin", Password: "lock-pw-1", RoleID: administrator}}}))
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the read did not panic")
			}
		}()
		s.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/redfish/v1/Broken",
			Header: []wire.Header{{Name: "Authorization", Value: basicValue("lock-admin:lock-pw-1")}}})
	}()
	if log := s.Log(); len(log) != 1 || log[0].Path != "/redfish/v1/Broken" || log[0].Status != 0 {
		t.Errorf("the log has %+v, want the request with no status", log)
	}
}
