// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/operator"
)

// A relayed controller that is down answers a write sent to it as the BMC's not-ready form, so nothing reaches it, and
// its reports stay halted however long the node runs, an AC cycle included, until a reset of it boots it again.
func TestRelayedHalt(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
		var armed atomic.Bool
		faulting(t, func(_ int, unit string) {
			if unit == relayed && armed.CompareAndSwap(true, false) {
				panic("the relayed controller, mid-request")
			}
		})
		clk := clock.NewDriven(epoch)
		r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
		rep, id := relayedEntry(t, r, relayed)
		_, held, _ := rep.Read(id)
		armed.Store(true)
		if got := r.Fetch(t, "GET", behind); got.Status != 503 {
			t.Fatalf("the request the relayed controller panicked in = %d, want 503", got.Status)
		}
		// A relayed controller has no manager reset of its own, so a write is the request that could reach it: one that got
		// through to a down controller would be answered by it, not in the BMC's not-ready form.
		want := m.NotReady(t)
		if got := r.Fetch(t, "POST", behind, `{"ResetType":"ForceRestart"}`); got.Status != 503 || !bytes.Equal(got.Body, want) {
			t.Errorf("a write sent to the down relayed controller = %d %.200s, want the not-ready form", got.Status, got.Body)
		}
		clk.Advance(10 * bootOf(t, m, m.RelayAnswerer(t)))
		if _, at, _ := rep.Read(id); !at.Equal(held) {
			t.Errorf("the down controller's report entry refreshed at %v, want it held at %v", at, held)
		}
		feed := feedBody(t, m)
		operated(t, r.n, "ac-loss", feed)
		operated(t, r.n, "ac-restore", feed)
		clk.Advance(10 * bootOf(t, m, m.RelayAnswerer(t)))
		if _, at, _ := rep.Read(id); !at.Equal(held) {
			t.Errorf("after an AC cycle the down controller's report entry refreshed at %v, want it held at %v", at, held)
		}
		reset := `{"controller":"` + relayed + `"}`
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", reset); code != 204 {
			t.Fatalf("reset of the relayed controller = %d %s", code, body)
		}
		clk.Advance(2 * bootOf(t, m, m.RelayAnswerer(t)))
		if _, at, _ := rep.Read(id); !at.After(held) {
			t.Errorf("after its reset and boot the report entry is still held at %v", at)
		}
	})
}

// A reset that follows the listed panic of a relayed controller leaves its reports refreshing once it has booted: the halt
// the panic makes lands before the panic is listed, never after the revive.
func TestHaltBeforeListed(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
		var armed atomic.Bool
		listed, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		free := func() { once.Do(func() { close(release) }) }
		faulting(t, func(_ int, unit string) {
			switch {
			case unit == relayed && armed.CompareAndSwap(true, false):
				panic("the relayed controller, mid-request")
			case unit == "listed":
				close(listed)
				<-release
			}
		})
		clk := clock.NewDriven(epoch)
		r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
		t.Cleanup(free) // after the node's own, so that it runs first
		rep, id := relayedEntry(t, r, relayed)
		_, held, _ := rep.Read(id)
		armed.Store(true)
		panicked := make(chan int, 1)
		go func() { panicked <- r.StatusOf("GET", behind) }()
		select {
		case <-listed:
		case <-time.After(failsafe):
			t.Fatal("the panic was never listed")
		}
		if fs := r.n.Validity().Failures; len(fs) != 1 {
			t.Fatalf("failures %+v, want the panic listed", fs)
		}
		reset := `{"controller":"` + relayed + `"}`
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", reset); code != 204 {
			t.Fatalf("reset of the relayed controller = %d %s", code, body)
		}
		free()
		select {
		case status := <-panicked:
			if status != 503 {
				t.Fatalf("the request the relayed controller panicked in = %d, want 503", status)
			}
		case <-time.After(failsafe):
			t.Fatal("the panicking request was never answered")
		}
		clk.Advance(2 * bootOf(t, m, m.RelayAnswerer(t)))
		if _, at, _ := rep.Read(id); !at.After(held) {
			t.Errorf("reset once its panic was listed, the relayed controller's report entry is still held at %v", at)
		}
	})
}

// A relayed controller that panics has its updates ended before its panic is listed, as a crash of the node ends those
// of the controllers it replaces; and its reset ends them for the one it replaces again, whatever that one held since.
func TestRelayedPanicEndsUpdates(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
		var armed atomic.Bool
		var mu sync.Mutex
		var seen []string
		faulting(t, func(_ int, unit string) {
			switch {
			case unit == relayed && armed.CompareAndSwap(true, false):
				panic("the relayed controller, mid-request")
			case unit == "ending" || unit == "listed":
				mu.Lock()
				seen = append(seen, unit)
				mu.Unlock()
			}
		})
		seenNow := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(seen)
		}
		clk := clock.NewDriven(epoch)
		r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
		if got := r.Fetch(t, "GET", behind); got.Status != 200 || len(seenNow()) != 0 {
			t.Fatalf("a relayed read = %d, ending %v, want 200 and nothing ended", got.Status, seenNow())
		}
		armed.Store(true)
		if got := r.Fetch(t, "GET", behind); got.Status != 503 {
			t.Fatalf("the request the relayed controller panicked in = %d, want 503", got.Status)
		}
		if got, want := seenNow(), []string{"ending", "listed"}; !slices.Equal(got, want) {
			t.Errorf("after the panic %v, want its updates ended before it is listed: %v", got, want)
		}
		reset := `{"controller":"` + relayed + `"}`
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", reset); code != 204 {
			t.Fatalf("reset of the relayed controller = %d %s", code, body)
		}
		if got, want := seenNow(), []string{"ending", "listed", "ending"}; !slices.Equal(got, want) {
			t.Errorf("after the reset %v, want the updates of the one replaced ended: %v", got, want)
		}
	})
}

// A relayed controller's own crash and reset keep its durable state, as a crash of the node does; where taking that state
// panics, the reset brings the controller back as composed, and so does a reset to factory, which gives the state up.
func TestRelayedResetKeeps(t *testing.T) {
	for _, c := range []struct {
		name, call, at string // at is where taking what the controller hands on panics, if anywhere
		want           string
		failures       int
	}{{"kept", "reset", "", "2048", 1}, {"to factory", "factory-default", "", "1024", 1},
		{"torn state", "reset", "keeping", "1024", 2}, {"torn writes and log", "reset", "handing", "1024", 2}} {
		t.Run(c.name, func(t *testing.T) {
			m, dimm := pointedRelay(t)
			relayed := m.RelayID(t)
			var armed atomic.Bool
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == relayed && armed.CompareAndSwap(true, false):
					panic("the relayed controller, mid-request")
				case c.at != "" && unit == c.at:
					panic("a controller torn by the crash")
				}
			})
			clk := clock.NewDriven(epoch)
			r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
			if got := r.Fetch(t, "PATCH", dimm, `{"CapacityMiB":2048}`); got.Status/100 != 2 {
				t.Fatalf("PATCH = %d %s", got.Status, got.Body)
			}
			armed.Store(true)
			if got := r.Fetch(t, "GET", dimm); got.Status != 503 {
				t.Fatalf("the request the relayed controller panicked in = %d, want 503", got.Status)
			}
			reset := `{"controller":"` + relayed + `"}`
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/"+c.call, reset); code != 204 {
				t.Fatalf("reset of the relayed controller = %d %s", code, body)
			}
			clk.Advance(2 * bootOf(t, m, m.RelayAnswerer(t)))
			if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != c.want {
				t.Errorf("CapacityMiB is %s after the relayed controller's crash and reset, want %s", got, c.want)
			}
			if fs := r.n.Validity().Failures; len(fs) != c.failures || slices.ContainsFunc(fs, func(f operator.Failure) bool {
				return f.Unit != relayed
			}) {
				t.Errorf("failures %+v, want %d, each the relayed controller's", fs, c.failures)
			}
		})
	}
}
