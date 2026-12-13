// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"fmt"
	"time"
)

// The log assertions check a snapshot from Server.Log or Server.Events, and return nil when they hold, else an error
// naming the offending request or connection. A test that asserts after sending must WaitLog first.

// Exactly holds when log is exactly want, in order, comparing methods and raw targets and nothing else.
func Exactly(log []Entry, want []Req) error {
	for i := 0; i < len(log) || i < len(want); i++ {
		switch {
		case i >= len(log):
			return fmt.Errorf("request %d missing: want %s %s", i+1, want[i].Method, want[i].Target)
		case i >= len(want):
			return fmt.Errorf("request %d unexpected: %s %s", i+1, log[i].Method, log[i].Target)
		case log[i].Method != want[i].Method || log[i].Target != want[i].Target:
			return fmt.Errorf("request %d: got %s %s, want %s %s",
				i+1, log[i].Method, log[i].Target, want[i].Method, want[i].Target)
		}
	}
	return nil
}

// NoneMatched holds when no request matches m.
func NoneMatched(log []Entry, m Match) error {
	if err := m.valid(); err != nil {
		return err
	}
	for _, e := range log {
		if m.matchesRequest(e.Method, e.Target, e.Headers) {
			return fmt.Errorf("unexpected request %s %s", e.Method, e.Target)
		}
	}
	return nil
}

// AtMostOne holds when at most one request matches m.
func AtMostOne(log []Entry, m Match) error {
	if err := m.valid(); err != nil {
		return err
	}
	var first *Entry
	for i, e := range log {
		if !m.matchesRequest(e.Method, e.Target, e.Headers) {
			continue
		}
		if first != nil {
			return fmt.Errorf("second matching request %s %s (first was %s %s)", e.Method, e.Target, first.Method, first.Target)
		}
		first = &log[i]
	}
	return nil
}

// MinGap holds when consecutive requests matching m arrived at least gap apart, by the injected clock.
func MinGap(log []Entry, m Match, gap time.Duration) error {
	if err := m.valid(); err != nil {
		return err
	}
	var prev *Entry
	for i, e := range log {
		if !m.matchesRequest(e.Method, e.Target, e.Headers) {
			continue
		}
		if prev != nil {
			if d := e.Arrived.Sub(prev.Arrived); d < gap {
				return fmt.Errorf("request %s %s arrived %v after %s %s, want at least %v",
					e.Method, e.Target, d, prev.Method, prev.Target, gap)
			}
		}
		prev = &log[i]
	}
	return nil
}

// MaxConcurrent holds when no more than n connections are open at any point of events, which must be in the order
// Server.Events gives.
func MaxConcurrent(events []ConnEvent, n int) error {
	open := 0
	for _, e := range events {
		switch e.Kind {
		case EventOpen:
			if open++; open > n {
				return fmt.Errorf("connection %d made %d open at once, want at most %d", e.ConnID, open, n)
			}
		case EventClose:
			open--
		}
	}
	return nil
}

// ClosedWithin holds when connection conn closed at from or after it, up to and including
// from+within, by the injected clock. A connection that has not closed fails it.
func ClosedWithin(events []ConnEvent, conn int, from time.Time, within time.Duration) error {
	for _, e := range events {
		if e.ConnID != conn || e.Kind != EventClose {
			continue
		}
		if e.At.Before(from) || e.At.After(from.Add(within)) {
			return fmt.Errorf("connection %d closed at %v, want from %v to %v", conn, e.At, from, from.Add(within))
		}
		return nil
	}
	return fmt.Errorf("connection %d did not close", conn)
}
