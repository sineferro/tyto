// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/ipmiclient"
)

// What waits is lost at once as the process that held it ends, with no datagram to tell of that, and at the end of its wait
// where its surface is stuck then.
func TestIPMIDelayedLost(t *testing.T) {
	cfg := levelRig(t, "surface", append(ipmiSwitchable("true"), ipmiWithLife)...)
	cfg.Accounts = append(cfg.Accounts, nodeAdmin)
	const delay = `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"3s"}`
	for what, c := range map[string]struct {
		act  func(t *testing.T, r *replay)
		late time.Duration
	}{
		"a surface stuck": {func(t *testing.T, r *replay) {
			ipmiSet(t, r.n, "stuck", 204)
			clockAdvanced(t, r.n, "3s")
		}, 3 * time.Second},
		"a surface that crashes":  {func(t *testing.T, r *replay) { ipmiSet(t, r.n, "crashed", 204) }, 0},
		"a surface that restarts": {func(t *testing.T, r *replay) { ipmiSet(t, r.n, "restarting", 204) }, 0},
		"a controller that boots": {func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		}, 0},
		"a controller whose IPMI is turned off, once a datagram comes": {func(t *testing.T, r *replay) {
			got := r.Fetch(t, "PATCH", protocolsPath, `{"IPMI":{"ProtocolEnabled":false}}`)
			if got.Status/100 != 2 {
				t.Fatalf("turning IPMI off = %d", got.Status)
			}
			next := dialled(t, r.n)
			defer next.Close()
			_, err := next.Write([]byte("next"))
			testkit.Must(t, err)
		}, 0},
	} {
		t.Run(what, func(t *testing.T) {
			r := modelServed(t, cfg)
			l, p := lanOf(t, r), patientOf(t, r)
			faultArmed(t, r.n, delay)
			done := p.asks(l, sessionLevel, 4)
			dropped := make(chan struct{}, 8)
			faulting(t, func(_ int, unit string) {
				if unit == "ipmi-dropped" {
					dropped <- struct{}{}
				}
			})
			c.act(t, r)
			nodetest.Within(t, dropped)
			if row := lastOf(t, r.n, what, "ipmi-latency", sessionLevel, nil); !row.At.Equal(epoch.Add(c.late)) {
				t.Errorf("%s: logged at %v, want %v after it came", what, row.At, c.late)
			}
			p.clk.Advance(p.c.Wait)
			if err := nodetest.Within(t, done); !errors.Is(err, ipmiclient.ErrSilent) {
				t.Errorf("the command: %v, want no answer", err)
			}
		})
	}
}

// What is due goes before a datagram that was taken first, so that no flood of them holds it up.
func TestIPMIDueFirst(t *testing.T) {
	r := modelServed(t, levelRig(t, "surface"))
	l, p := lanOf(t, r), patientOf(t, r)
	s := l.in(replayAccount)
	faultArmed(t, r.n, `{"kind":"ipmi-latency","netFn":6,"command":59,"delay":"3s"}`)
	late := p.asks(l, sessionLevel, 4)
	taken, free := make(chan struct{}, 1), make(chan struct{})
	var first atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == "ipmi-handed" && first.CompareAndSwap(false, true) {
			taken <- struct{}{}
			<-free
		}
	})
	release := sync.OnceFunc(func() { close(free) })
	defer release()
	done := make(chan error, 1)
	go func() { _, err := s.Command(l.ctx, 6, sessionInfo, 0); done <- err }()
	nodetest.Within(t, taken)
	clockAdvanced(t, r.n, "3s")
	release()
	testkit.Must(t, errors.Join(nodetest.Within(t, late), nodetest.Within(t, done)))
	if rows := r.n.ipmiLog(); len(rows) != 2 || rows[0].Command != sessionLevel {
		t.Errorf("the log holds %+v, want the request that waited and then the one that was taken", rows)
	}
}
