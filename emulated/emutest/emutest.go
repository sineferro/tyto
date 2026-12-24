// SPDX-License-Identifier: BSD-3-Clause

// Package emutest holds what the tests of an emulated controller share: a driven clock that says which timers were armed,
// a small firmware image and an emulation file that runs it.
package emutest

import (
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// Spy is a driven clock that says what timers were armed, by their duration, so that a test advances it only once the
// code under test has armed the one it means to fire. An arm is counted only once its timer is pending: counted before,
// an Advance made on seeing the count could pass the timer's due time before it was pending.
type Spy struct {
	*clock.Driven
	mu   sync.Mutex
	arms map[time.Duration]int
	sig  chan struct{}
}

// NewSpy is a Spy that reads at.
func NewSpy(at time.Time) *Spy {
	return &Spy{Driven: clock.NewDriven(at), arms: map[time.Duration]int{}, sig: make(chan struct{})}
}

func (s *Spy) note(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arms[d]++
	close(s.sig)
	s.sig = make(chan struct{})
}

func (s *Spy) After(d time.Duration) <-chan time.Time { return s.NewTimer(d).C() }

func (s *Spy) NewTimer(d time.Duration) clock.Timer {
	t := s.Driven.NewTimer(d)
	s.note(d)
	return t
}

func (s *Spy) AfterFunc(d time.Duration, f func()) clock.Timer {
	t := s.Driven.AfterFunc(d, f)
	s.note(d)
	return t
}

// NewTimerAt and AfterFuncAt count as timers of the time left until their instant as they are armed.
func (s *Spy) NewTimerAt(at time.Time) clock.Timer {
	d := at.Sub(s.Now())
	t := s.Driven.NewTimerAt(at)
	s.note(d)
	return t
}

func (s *Spy) AfterFuncAt(at time.Time, f func()) clock.Timer {
	d := at.Sub(s.Now())
	t := s.Driven.AfterFuncAt(at, f)
	s.note(d)
	return t
}

// Seen is how many timers of duration d have been armed, and a channel closed at the next arming of any.
func (s *Spy) Seen(d time.Duration) (int, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.arms[d], s.sig
}

// Armed is how many timers of duration d have been armed.
func (s *Spy) Armed(d time.Duration) int {
	n, _ := s.Seen(d)
	return n
}

// AwaitArms returns once n timers of duration d have been armed in all.
func (s *Spy) AwaitArms(t testing.TB, d time.Duration, n int) {
	t.Helper()
	for {
		have, sig := s.Seen(d)
		if have >= n {
			return
		}
		select {
		case <-sig:
		case <-time.After(qemutest.Failsafe):
			t.Fatalf("%d timers of %v were armed, not %d", have, d, n)
		}
	}
}

// Image is a firmware image of 3 KiB with no blank byte in it.
func Image() []byte {
	b := make([]byte, 3<<10)
	for i := range b {
		b[i] = byte(i%250 + 1)
	}
	return b
}

// Recipe is an emulation file of a controller at the level L1 that lists the image of the SHA-256 listed: two flashes, the
// first with the environment in its middle, and two network ports, the environment taking the address of each.
func Recipe(listed string) string {
	return "apiVersion: roost/v1\nkind: Emulation\nrecipes:\n  - levels: [L1]\n    images: [{sha256: " + listed + "}]\n" +
		"    machine: {type: ast2600-evb}\n    storage:\n" +
		"      - {as: flash, size: 32KiB, pieces: [{at: 4KiB}, {at: 0, length: 1KiB}]}\n" +
		"      - {as: flash, index: 2, size: 8KiB}\n" +
		"    environment:\n      at: 16KiB\n      size: 4KiB\n" +
		"      set: {bootcmd: \"run x\", ethaddr: {mac: eth0}, eth1addr: {mac: eth1}}\n" +
		"    network: [{port: eth0, serves: true}, {port: eth1}]\n    ready: {within: 3m}\n"
}
