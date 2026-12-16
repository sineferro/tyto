// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/testkit"
	surf "github.com/sineferro/tyto/view/life"
)

func TestSurfaceStuckGate(t *testing.T) {
	rigs := surfaceRigs(t)
	t.Run("a stuck surface takes no connection from its socket, which waits in the kernel, and does once up", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		wantSet(t, r.n, "stuck", "")
		accepted, suited, takenStuck := make(chan struct{}, 8), make(chan struct{}, 8), atomic.Bool{}
		faulting(t, func(node int, unit string) {
			switch {
			case node != 1:
			case unit == "accepted":
				accepted <- struct{}{}
			case unit == "suiting":
				select {
				case suited <- struct{}{}:
				default:
				}
			case unit == "taken" && r.n.surfaceNow().Status().State == surf.Stuck:
				takenStuck.Store(true)
			}
		})
		hs := startedTLS(t, r.n)
		nodetest.Within(t, accepted) // the listener's goroutine has it, and offers it to the gate
		// Two turns of the gate once the offer is made: one that takes a connection from a stuck surface has done so by then.
		for range 2 {
			for len(suited) > 0 {
				<-suited
			}
			r.n.poke()
			nodetest.Within(t, suited)
		}
		if takenStuck.Load() {
			t.Fatal("the gate took a connection from its socket while the surface was stuck")
		}
		wantSet(t, r.n, "up", "")
		if err := <-hs; err != nil {
			t.Errorf("the connection held while stuck was refused its handshake once the surface was up: %v", err)
		}
	})
	t.Run("a connection the listener holds for a stuck surface is reset when it crashes, its client silent", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		wantSet(t, r.n, "stuck", "")
		accepted := make(chan struct{}, 8)
		faulting(t, func(node int, unit string) {
			if node == 1 && unit == "accepted" {
				accepted <- struct{}{}
			}
		})
		c, err := net.Dial("tcp", r.n.RedfishAddr().String())
		testkit.Must(t, err)
		t.Cleanup(func() { c.Close() })
		_ = c.SetDeadline(time.Now().Add(surfaceWait))
		nodetest.Within(t, accepted)
		wantSet(t, r.n, "crashed", "")
		_, err = c.Read(make([]byte, 1))
		wantReset(t, err, "a connection held for a stuck surface that crashed")
	})
	t.Run("a connection the gate took as the surface stuck is reset by a restart one advance crosses", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		var once sync.Once
		faulting(t, func(node int, unit string) {
			if node == 1 && unit == "taken" {
				once.Do(func() { testkit.Must(t, r.n.surfaceNow().Set(surf.Stuck, time.Minute)) })
			}
		})
		hs := startedTLS(t, r.n)
		awaitSurface(t, r.n, surf.Stuck)
		advancedBy(t, r.n, "1m45s")
		wantState(t, r.n, "up")
		wantReset(t, <-hs, "the handshake of a connection taken as the surface stuck, which then restarted")
	})
	t.Run("a connection on its way from the gate to the service as it restarts is reset", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		var once sync.Once
		handed, restarted := make(chan struct{}), make(chan struct{})
		t.Cleanup(sync.OnceFunc(func() { close(restarted) }))
		faulting(t, func(node int, unit string) {
			if node == 1 && unit == "handed" {
				once.Do(func() {
					close(handed)
					<-restarted
				})
			}
		})
		hs := startedTLS(t, r.n)
		nodetest.Within(t, handed)
		wantSet(t, r.n, "restarting", "")
		advancedBy(t, r.n, "1m45s")
		wantState(t, r.n, "up")
		restarted <- struct{}{}
		wantReset(t, <-hs, "the handshake of a connection handed over before the restart")
		testkit.Must(t, <-startedTLS(t, r.n))
	})
}

// A restore ends the surface's state within the exclusion it takes the state in, the one an operator's surface set
// takes too: a set that comes while the restore holds it lands after the end, so is the operator's last word.
func TestSurfaceSetAfterRestore(t *testing.T) {
	r := modelServed(t, surfaceRig(t, plainLife))
	snap := snapshotOf(t, r.n)
	wantSet(t, r.n, "stuck", "")
	var (
		once      sync.Once
		atRestore surf.State
		held      bool
	)
	set := make(chan error, 1)
	faulting(t, func(node int, unit string) {
		if node == 1 && unit == "restored" {
			once.Do(func() {
				atRestore, held = r.n.surfaceNow().Status().State, !r.n.opmu.TryLock()
				if !held {
					r.n.opmu.Unlock()
				}
				go func() { set <- (surfaces{r.n}).Set("bmc", redfishSurface, string(surf.Stuck), 0) }()
			})
		}
	})
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	if err := nodetest.Within(t, set); err != nil {
		t.Fatalf("the set that came during the restore = %v", err)
	}
	if atRestore != surf.Up || !held {
		t.Errorf("as the restore took the state the surface was %s, the operator's acts held off %v; want up, held",
			atRestore, held)
	}
	if got := r.n.surfaceNow().Status().State; got != surf.Stuck {
		t.Errorf("the surface set stuck during the restore is %s after it, want stuck", got)
	}
}
