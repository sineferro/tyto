// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
)

var snapshotUpdate = flag.Bool("snapshot.update", false, "rewrite testdata/snapshot.golden")

const snapshotGoldenPath = "testdata/snapshot.golden"

// TestSnapshotGolden pins the bytes of the node's snapshot and of the machine's, as each modelled start of the test
// roost writes them on a driven clock, so that neither writer's output moves unseen.
func TestSnapshotGolden(t *testing.T) {
	t.Parallel()
	starts, err := machines.Starts("")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, s := range starts {
		res, err := admitted.Resolved("", admission.For(s))
		if err != nil {
			continue
		}
		n, err := New(res, Config{RedfishAddr: "127.0.0.1:0", AdminAddr: "127.0.0.1:0", AdminToken: adminSecret,
			Accounts: []controller.Account{replayAccount}, Seed: []byte("start")}, clock.NewDriven(epoch))
		if err != nil {
			continue
		}
		if n.model == nil {
			n.Close()
			continue
		}
		var saved bytes.Buffer
		if err := n.model.m.Save(&saved, nil); err != nil {
			t.Fatal(err)
		}
		snap, err := n.snapshot()
		n.Close()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "== %s %s on %v\nmachine: %s\nnode: %s\n", s.Machine, s.Bundle, s.On, saved.Bytes(), snap)
	}
	if out.Len() == 0 {
		t.Fatal("no start of the test roost is modelled, so there is nothing to pin")
	}
	if *snapshotUpdate {
		if err := os.WriteFile(snapshotGoldenPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(snapshotGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Errorf("the snapshots differ from %s: run with -snapshot.update to see how with git diff", snapshotGoldenPath)
	}
}

func TestACActsBootRelayed(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-298", func(t *testing.T) {
		const wiring = `satellite: {power: host, flash: ["accel*", relayctl]}`
		ms, err := machines.Of(machines.Crafted(t, machines.Replace("platforms/relay/hardware.yaml", wiring,
			strings.TrimSuffix(wiring, "}")+", boot: 3m}")))
		if err != nil {
			t.Fatal(err)
		}
		var m *machines.M
		for _, c := range ms {
			if c.Name == "relay" {
				m = c
			}
		}
		relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
		bmcBoot, own := bootOf(t, m, answerer.BMC), bootOf(t, m, m.RelayAnswerer(t))
		if own <= bmcBoot {
			t.Fatalf("the relayed controller boots in %v, want longer than the BMC's %v", own, bmcBoot)
		}
		pl := m.PlatformAt(t, m.Bundles(t)[0])
		computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
		feed := feedBody(t, m)
		for _, c := range []struct {
			what string
			acts [][2]string
		}{
			{"AC restored", [][2]string{{"ac-loss", feed}, {"ac-restore", feed}, {"button", computer}}},
			{"AC cycled", [][2]string{{"ac-cycle", computer}}},
		} {
			t.Run("once "+c.what+" a relayed path answers not ready, and its reports pause, until its own boot ends",
				func(t *testing.T) {
					clk := clock.NewDriven(epoch)
					r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
					rep, id := relayedEntry(t, r, relayed)
					for _, a := range c.acts {
						operated(t, r.n, a[0], a[1])
					}
					_, held, _ := rep.Read(id)
					want := m.NotReady(t)
					clk.Advance(bmcBoot)
					for _, at := range []time.Duration{0, own - bmcBoot - time.Nanosecond} {
						clk.Advance(at)
						if got := r.fetch(t, "GET", behind); got.Status != 503 || !bytes.Equal(got.Body, want) {
							t.Errorf("a relayed read %v after the BMC booted = %d %.200s, want the not-ready form",
								clk.Now().Sub(epoch), got.Status, got.Body)
						}
						if _, refreshed, _ := rep.Read(id); !refreshed.Equal(held) {
							t.Errorf("the relayed report entry refreshed at %v as its controller boots", refreshed)
						}
					}
					clk.Advance(time.Nanosecond)
					r.n.mu.Lock()
					rc := r.n.life.relays[answerer.ID(relayed)].owner()
					r.n.mu.Unlock()
					if rc.Down() {
						t.Error("the relayed controller is down once its own boot has ended")
					}
					clk.Advance(own)
					if got := r.fetch(t, "GET", behind); got.Status != 200 {
						t.Errorf("a relayed read once its controller and host booted = %d, want 200", got.Status)
					}
					if _, refreshed, _ := rep.Read(id); !refreshed.After(held) {
						t.Errorf("the relayed report entry is held at %v after its controller booted", refreshed)
					}
				})
		}
	})
}

// A relayed controller that panics, in a read under way, while it is held across an AC act stays down with its reports
// halted: the boot the act gives it does not resume them.
func TestACActsKeepPanicHalted(t *testing.T) {
	t.Run("T-MODEL-299", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
			inside, panics, listed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var armed atomic.Bool
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == relayed && armed.CompareAndSwap(true, false):
					close(inside)
					<-panics
					panic("the relayed controller, mid-read")
				case unit == "act":
					close(panics)
					<-listed
				case unit == "listed":
					close(listed)
				}
			})
			clk := clock.NewDriven(epoch)
			r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
			rep, id := relayedEntry(t, r, relayed)
			_, held, _ := rep.Read(id)
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
			armed.Store(true)
			read := make(chan int, 1)
			go func() { read <- r.statusOf("GET", behind) }()
			nodetest.Within(t, inside)
			operated(t, r.n, "ac-cycle", computer)
			if got := nodetest.Within(t, read); got != 503 {
				t.Errorf("the read the relayed controller panicked in = %d, want 503", got)
			}
			clk.Advance(10 * bootOf(t, m, m.RelayAnswerer(t)))
			if _, at, _ := rep.Read(id); !at.Equal(held) {
				t.Errorf("the controller that panicked while held has its report entry refreshed at %v, want it held at %v",
					at, held)
			}
		})
	})
}

// TestOperatorErrors holds each way the node refuses or fails an operator request to the status the operator answers
// it with, through the listener: a request naming nothing the node has is 400, the node's state refusing it 409, and
// the node unable to answer 500.
func TestOperatorErrors(t *testing.T) {
	t.Run("T-MODEL-090", func(t *testing.T) {
		s := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch)
		n := s.r.n
		pin := func(value string) string { return pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", value) }
		t.Run("a snapshot the node cannot take is a 500", func(t *testing.T) {
			if code, _ := adminSend(t, n, "GET", "/admin/v1/snapshot", ""); code != 200 {
				t.Fatalf("a snapshot = %d, want 200", code)
			}
			failSnapshots(true)
			t.Cleanup(func() { failSnapshots(false) })
			if code, body := adminSend(t, n, "GET", "/admin/v1/snapshot", ""); code != 500 || body != "" {
				t.Errorf("a snapshot that failed = %d %q, want a bare 500", code, body)
			}
		})
		t.Run("a pin the table has no room for is a 409, and one that fits is set", func(t *testing.T) {
			big := `"` + strings.Repeat("x", 3000) + `"`
			adminWant(t, n, 204, "POST", "/admin/v1/pins/set", pin(big))
			adminWant(t, n, 204, "POST", "/admin/v1/pins/clear", pinJSON("bmc", systemsAt, "/Members@odata.count", "", "", ""))
			filler := `"` + strings.Repeat("f", 8188) + `"`
			for i := range 8 {
				target := pins.Target{Controller: "bmc", Path: fmt.Sprintf("/filler/%d", i), Pointer: "/a"}
				if err := n.pins.Set([]byte(`{"a":1}`), pins.Pin{Target: target, Value: []byte(filler)}); err != nil {
					t.Fatalf("filling the table: %v", err)
				}
			}
			if code, body := adminSend(t, n, "POST", "/admin/v1/pins/set", pin(big)); code != 409 || body != "" {
				t.Errorf("a pin past the table's room = %d %q, want a bare 409", code, body)
			}
		})
		t.Run("a snapshot this node could not have taken is a 400", func(t *testing.T) {
			if code, body := adminSend(t, n, "POST", "/admin/v1/restore", `{"format":1}`); code != 400 || body != "" {
				t.Errorf("a restore of no snapshot of this node = %d %q, want a bare 400", code, body)
			}
		})
	})
}
