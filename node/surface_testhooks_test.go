// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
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
	t.Run("a wait for the socket ends though the surface changes while the wait looks at it", func(t *testing.T) {
		r := modelServed(t, rigs(plainLife))
		wantSet(t, r.n, "up", "") // answered once the node has started, so that the gate has seen its surface up
		s := r.n.surfaceNow()
		var changed atomic.Bool
		faulting(t, func(node int, unit string) {
			if node == 1 && unit == "comparing" && changed.CompareAndSwap(false, true) {
				testkit.Must(t, s.Set(surf.Stuck, 0))
				r.n.suit(s) // returns once the gate has seen it stuck
			}
		})
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			r.n.suit(s)
		}()
		nodetest.Within(t, settled)
		if !changed.Load() {
			t.Fatal("the surface never changed while the wait looked at it")
		}
	})
}

// The sessions are gone by the time the crash returns, with no request to meet it.
func TestSurfaceLossAtOnce(t *testing.T) {
	t.Parallel()
	cfg := rig{Rig: nodetest.SurfaceRig(t, plainLife)}
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	r := modelServed(t, cfg)
	ctl, s := r.n.Sim(), r.n.surfaceNow()
	for range 20 { // since an end that another goroutine makes may come in time once
		loginToken(t, r.n)
		if got := ctl.Sessions(); got != 1 {
			t.Fatalf("%d sessions after a login, want one", got)
		}
		err := s.Set(surf.Crashed, 0)
		got := ctl.Sessions()
		testkit.Must(t, err)
		if got != 0 {
			t.Fatalf("%d sessions as the crash returns, want none", got)
		}
		wantSet(t, r.n, "up", "")
	}
}

// A login that was under way as its process crashed leaves no session that nobody has the token of.
func TestSurfaceLoginCrossed(t *testing.T) {
	r := modelServed(t, rig{Rig: nodetest.SurfaceRig(t, plainLife)})
	var once sync.Once
	faulting(t, func(node int, unit string) {
		if node == 1 && unit == "redfish" {
			once.Do(func() {
				s := r.n.surfaceNow()
				testkit.Must(t, s.Set(surf.Crashed, 0))
				testkit.Must(t, s.Set(surf.Up, 0))
			})
		}
	})
	login := r.Request("POST", nodetest.SessionsAt, nil, nodetest.LoginJSON(r.Account))
	resp, _, err := r.Client.Do(context.Background(), login, func(*wire.Response, io.Reader) error { return nil })
	if err == nil {
		t.Errorf("the login = %d, want its connection reset with its process", resp.Status)
	}
	if got := r.n.Sim().Sessions(); got != 0 {
		t.Errorf("%d sessions after the crash, want none", got)
	}
}

// A restore ends the surface's state within the exclusion it takes the state in, the one an operator's surface set
// takes too: a set that comes while the restore holds it lands after the end, so is the operator's last word.
func TestSurfaceSetAfterRestore(t *testing.T) {
	r := modelServed(t, rig{Rig: nodetest.SurfaceRig(t, plainLife)})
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
