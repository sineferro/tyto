// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

type caps struct{ requests, requestBytes, events, conns, createBody int }

var roomy = caps{requests: 1 << 10, requestBytes: 1 << 20, events: 1 << 10, conns: 1 << 10, createBody: 1 << 10}

// startCapped serves sc with the bounds c.
func startCapped(t *testing.T, sc *stubbmc.Script, c caps) *stubbmc.Server {
	t.Helper()
	s := stubbmc.New(sc, clock.NewDriven(epoch))
	stubbmc.LowerBounds(s, c.requests, c.requestBytes, c.events, c.conns, c.createBody)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// entryBytes is what one logged request counts against the log's byte bound.
func entryBytes(e stubbmc.Entry) int {
	n := len(e.Method) + len(e.Target)
	for _, h := range e.Headers {
		n += len(h.Name) + len(h.Value)
	}
	return n
}

func TestBounds(t *testing.T) {
	chassis := get("/redfish/v1/Chassis/1")
	// sendN sends n requests and wants each answered 200.
	sendN := func(t *testing.T, s *stubbmc.Server, n int) {
		t.Helper()
		for i := range n {
			if code, _ := exchange(t, s.Addr(), chassis); code != 200 {
				t.Fatalf("request %d: %d, want 200", i+1, code)
			}
		}
	}
	t.Run("the log holds its bound of requests; the next is answered 503, unlogged, and Close reports it", func(t *testing.T) {
		at := roomy
		at.requests = 3
		s := startCapped(t, headersScript(), at)
		sendN(t, s, 3)
		if err := s.Close(); err != nil {
			t.Fatalf("Close at the bound: %v", err)
		}
		s = startCapped(t, headersScript(), at)
		sendN(t, s, 3)
		if code, _ := exchange(t, s.Addr(), chassis); code != 503 {
			t.Errorf("the request past the bound: %d, want 503", code)
		}
		if n := len(s.Log()); n != 3 {
			t.Errorf("%d requests logged, want 3", n)
		}
		if err := s.Close(); err == nil {
			t.Error("Close passed over a request past the bound")
		}
	})
	t.Run("the log holds its bound of bytes; the request that would pass it is answered 503", func(t *testing.T) {
		s := startCapped(t, headersScript(), roomy)
		sendN(t, s, 1)
		size := entryBytes(s.Log()[0])
		for _, c := range []struct {
			bytes, logged int
		}{{2 * size, 2}, {2*size - 1, 1}} {
			capped := roomy
			capped.requestBytes = c.bytes
			s := startCapped(t, headersScript(), capped)
			sendN(t, s, c.logged)
			if code, _ := exchange(t, s.Addr(), chassis); code != 503 {
				t.Errorf("a bound of %d bytes, request %d: %d, want 503", c.bytes, c.logged+1, code)
			}
			if n := len(s.Log()); n != c.logged {
				t.Errorf("a bound of %d bytes: %d requests logged, want %d", c.bytes, n, c.logged)
			}
			if err := s.Close(); err == nil {
				t.Errorf("a bound of %d bytes: Close passed over a request past it", c.bytes)
			}
		}
	})
	t.Run("the connection events hold their bound; a connection past it is closed unserved", func(t *testing.T) {
		// Each connection logs three events: open, handshake and close.
		at := roomy
		at.events = 6
		s := startCapped(t, headersScript(), at)
		sendN(t, s, 2)
		if err := s.WaitEvents(func(ev []stubbmc.ConnEvent) bool { return len(ev) == 6 }, failsafe); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close at the bound: %v", err)
		}
		s = startCapped(t, headersScript(), at)
		sendN(t, s, 2)
		if err := s.WaitEvents(func(ev []stubbmc.ConnEvent) bool { return len(ev) == 6 }, failsafe); err != nil {
			t.Fatal(err)
		}
		if dialErr(s.Addr(), failsafe) == nil {
			t.Error("a connection past the events bound was served")
		}
		if n := len(s.Events()); n != 6 {
			t.Errorf("%d events, want 6", n)
		}
		if err := s.Close(); err == nil {
			t.Error("Close passed over a connection past the events bound")
		}
	})
	t.Run("open connections hold their bound; one past it is closed unserved, one after a close served", func(t *testing.T) {
		one := roomy
		one.conns = 1
		closedN := func(n int) func([]stubbmc.ConnEvent) bool {
			return func(ev []stubbmc.ConnEvent) bool {
				open := func(e stubbmc.ConnEvent) bool { return e.Kind != stubbmc.EventClose }
				return len(slices.DeleteFunc(slices.Clone(ev), open)) == n
			}
		}
		s := startCapped(t, headersScript(), one)
		// One after the other, each closed as the stub counts it before the next: never two open.
		for i := range 2 {
			sendN(t, s, 1)
			if err := s.WaitEvents(closedN(i+1), failsafe); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close with one connection open at a time: %v", err)
		}
		s = startCapped(t, headersScript(), one)
		held := dial(t, s.Addr())
		if err := held.Handshake(); err != nil {
			t.Fatal(err)
		}
		if dialErr(s.Addr(), failsafe) == nil {
			t.Error("a second open connection was served")
		}
		held.Close()
		closed := func(ev []stubbmc.ConnEvent) bool {
			return len(ev) > 0 && ev[len(ev)-1].Kind == stubbmc.EventClose
		}
		if err := s.WaitEvents(closed, failsafe); err != nil {
			t.Fatal(err)
		}
		if dialErr(s.Addr(), failsafe) != nil {
			t.Error("a connection after the first closed was not served")
		}
		if err := s.Close(); err == nil {
			t.Error("Close passed over a connection past the bound")
		}
	})
	t.Run("a session-create body over its bound is refused as unauthorised, and is no overflow", func(t *testing.T) {
		body := `{"UserName":"admin","Password":"fake-pass"}`
		capped := roomy
		capped.createBody = len(body) + 2
		for pad, want := range map[int]int{2: 201, 3: 401} {
			s := startCapped(t, sessionsScript(), capped)
			if code, _ := exchange(t, s.Addr(), createBody(body+strings.Repeat(" ", pad))); code != want {
				t.Errorf("a body %d bytes past the credentials, under a bound 2 past: %d, want %d", pad, code, want)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		}
	})
}
