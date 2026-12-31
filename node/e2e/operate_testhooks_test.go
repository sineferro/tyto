// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
)

// onOneFeed runs on each modelled machine whose AC is lost with its one feed, and passes over the others. There has to be one.
func onOneFeed(t *testing.T, run func(t *testing.T, m *machines.M)) {
	t.Helper()
	var ran atomic.Int32
	t.Cleanup(func() {
		if ran.Load() == 0 {
			t.Error("no machine has one feed")
		}
	})
	machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
		if len(m.PlatformAt(t, m.Bundles(t)[0]).Hardware.Power.Sources) == 1 {
			ran.Add(1)
			run(t, m)
		}
	})
}

func TestACLossTakesControllersDark(t *testing.T) {
	t.Run("T-MODEL-293", func(t *testing.T) {
		onOneFeed(t, func(t *testing.T, m *machines.M) {
			r := modelServed(t, storedAt(t, m))
			feed, boot := feedBody(t, m), bootOf(t, m, answerer.BMC)
			token := tokenOf(t, r)
			operated(t, r.n, "ac-loss", feed)
			wantDark(t, r, m)
			r.clk.Advance(boot + time.Minute)
			wantDark(t, r, m)
			operated(t, r.n, "ac-restore", feed)
			r.wantWriteNotReady(t, "PATCH", m.System(), `{"AssetTag":"booting"}`)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(boot - time.Nanosecond)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(time.Nanosecond)
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("the session made before the AC loss = %d once booted, want 401: it went with the power", got)
			}
			if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("a read once booted after the AC restore = %d, want 200", got.Status)
			}
		})
	})
}

func TestACLossRestored(t *testing.T) {
	t.Run("T-MODEL-294", func(t *testing.T) {
		onOneFeed(t, func(t *testing.T, m *machines.M) {
			restore := func(t *testing.T, r *replay, snap string) {
				t.Helper()
				if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
					t.Fatalf("restore = %d %s", code, body)
				}
			}
			r := modelServed(t, storedAt(t, m))
			feed, boot := feedBody(t, m), bootOf(t, m, answerer.BMC)
			lit := snapshotOf(t, r.n)
			token := tokenOf(t, r)
			operated(t, r.n, "ac-loss", feed)
			dark := snapshotOf(t, r.n)
			restore(t, r, lit)
			if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("a snapshot taken with AC restored onto a node without it: a read = %d, want 200 at once",
					got.Status)
			}
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("a session made before the AC loss = %d after a restore, want 401: it went with the power", got)
			}
			token = tokenOf(t, r)
			restore(t, r, dark)
			wantDark(t, r, m)
			restore(t, r, lit)
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("a session made before a restore that took the AC = %d once a restore brought it back, want 401", got)
			}
			token = tokenOf(t, r)
			restore(t, r, dark)
			restore(t, r, dark)
			wantDark(t, r, m)
			operated(t, r.n, "ac-restore", feed)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(boot)
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("a session made before a restore that took the AC = %d once booted, want 401", got)
			}
			if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("a read once booted after the AC restore = %d, want 200", got.Status)
			}
		})
	})
}

func TestACCycleTakesControllersDark(t *testing.T) {
	t.Run("T-MODEL-296", func(t *testing.T) {
		onOneFeed(t, func(t *testing.T, m *machines.M) {
			r := modelServed(t, storedAt(t, m))
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
			boot := bootOf(t, m, answerer.BMC)
			token := tokenOf(t, r)
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"nothing"}`); code != 400 {
				t.Errorf("an AC cycle of no computer = %d, want 400", code)
			}
			if got := readWith(t, r, m.System(), token); got != 200 {
				t.Errorf("the session after a refused AC cycle = %d, want 200: nothing lost power", got)
			}
			operated(t, r.n, "ac-cycle", computer)
			r.wantWriteNotReady(t, "PATCH", m.System(), `{"AssetTag":"booting"}`)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(boot - time.Nanosecond)
			r.wantDropped(t, "GET", "/redfish/v1")
			r.clk.Advance(time.Nanosecond)
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("the session made before the AC cycle = %d once booted, want 401: it went with the power", got)
			}
			if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
				t.Errorf("a read once booted after the AC cycle = %d, want 200", got.Status)
			}
			feed := feedBody(t, m)
			operated(t, r.n, "ac-loss", feed)
			r.clk.Advance(boot)
			operated(t, r.n, "ac-cycle", computer)
			r.clk.Advance(boot)
			wantDark(t, r, m)
		})
	})
}

func TestACActsHoldControllers(t *testing.T) {
	t.Run("T-MODEL-297", func(t *testing.T) {
		onOneFeed(t, func(t *testing.T, m *machines.M) {
			r := modelServed(t, storedAt(t, m))
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			computer := fmt.Sprintf(`{"computer":%q}`, nodetest.OnlyKey(t, "computers", pl.Hardware.Computers))
			feed, boot := feedBody(t, m), bootOf(t, m, answerer.BMC)
			var acts, holds atomic.Int32
			var before atomic.Uint64
			faulting(t, func(_ int, unit string) {
				switch unit {
				case "hold":
					holds.Add(1)
					if got := r.n.Machine().View().Seq(); got != before.Load() {
						t.Errorf("the machine moved to %d before the controllers were held, want it at %d", got, before.Load())
					}
					wantDark(t, r, m)
				case "act":
					acts.Add(1)
					wantDark(t, r, m)
				}
			})
			act := func(name, body string) {
				before.Store(r.n.Machine().View().Seq())
				operated(t, r.n, name, body)
			}
			token := tokenOf(t, r)
			act("ac-cycle", computer)
			r.clk.Advance(boot)
			if got := readWith(t, r, m.System(), token); got != 401 {
				t.Errorf("the session made before the AC cycle = %d once booted, want 401", got)
			}
			act("ac-loss", feed)
			act("ac-restore", feed)
			if got, held := acts.Load(), holds.Load(); got != 3 || held != 3 {
				t.Errorf("the hooks saw %d AC acts and %d holds, want 3 of each", got, held)
			}
		})
	})
}

func TestReviveCarries(t *testing.T) {
	t.Run("the writes a revived relayed controller listed as unmodelled stay listed", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay", "stored-settings"}, func(t *testing.T, m *machines.M) {
			relayed, board := m.RelayID(t), m.Relayed(0)
			r := modelServed(t, modelledCfg(t, m, m.Bundles(t)[0]))
			if got := r.Fetch(t, "PATCH", board, `{"HostName":"x"}`); got.Status/100 == 2 {
				t.Fatalf("an unclassed relayed PATCH = %d, want refused", got.Status)
			}
			want := controller.UnmodelledWrite{Method: "PATCH", Path: board, Property: "HostName", Count: 1}
			if rows, _ := unmodelledOf(t, r.n); !slices.Contains(rows, want) {
				t.Fatalf("unmodelled %+v before the panic, want %+v", rows, want)
			}
			faulting(t, func(_ int, unit string) {
				if unit == relayed {
					panic("the relayed controller")
				}
			})
			r.Fetch(t, "GET", m.Path("PortMetrics", 0))
			faulting(t, nil)
			reset := `{"controller":"` + relayed + `"}`
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", reset); code != 204 {
				t.Fatalf("reset of the relayed controller = %d %s", code, body)
			}
			if rows, _ := unmodelledOf(t, r.n); !slices.Contains(rows, want) {
				t.Errorf("unmodelled %+v after the revive, want %+v kept", rows, want)
			}
		})
	})
}

// A crash restarts the controllers as their reset does, not as a loss of power: what each keeps across a reset, its store,
// lockdown and accounts, is the next life's.
func TestCrashKeepsDurable(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		sys, account := m.System(), path.Dir(m.Path("ManagerAccount", 0))+"/1"
		cfg := storedAt(t, m)
		var log guardedBuffer
		cfg.Log = &log
		r := modelServed(t, cfg)
		if got := r.Fetch(t, "PATCH", sys, `{"AssetTag":"kept-tag"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		if got := r.Fetch(t, "PATCH", account, `{"Password":"changed-pw-4567"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH the password = %d %s", got.Status, got.Body)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
		before := controllersOf(t, snapshotOf(t, r.n))
		var armed atomic.Bool
		armed.Store(true)
		faulting(t, func(_ int, unit string) {
			if unit == "redfish" && armed.CompareAndSwap(true, false) {
				panic("a view, mid-request")
			}
		})
		addr := r.n.RedfishAddr().String()
		if status := tried(t, addr, "/redfish/v1"); status != 0 {
			t.Fatalf("the panicking request was answered %d", status)
		}
		servingAgain(t, addr)
		if got := controllersOf(t, snapshotOf(t, r.n)); got != before {
			t.Errorf("after the crash the controllers hold %s, want %s", got, before)
		}
		changed := *r
		changed.Client, changed.Account.Password = wireClient(t, addr), "changed-pw-4567"
		if got := servedLiteral(t, &changed, sys, "/AssetTag"); got != `"kept-tag"` {
			t.Errorf("after the crash AssetTag reads %s, want the stored value", got)
		}
		if got := changed.Fetch(t, "PATCH", sys, `{"AssetTag":"other"}`); got.Status != 403 {
			t.Errorf("a write after the crash = %d, want the lockdown refusal", got.Status)
		}
		old := changed
		old.Account.Password = replayAccount.Password
		if got := old.Fetch(t, "GET", sys); got.Status != 401 {
			t.Errorf("the password from before the change reads %d after the crash, want 401", got.Status)
		}
		if !strings.Contains(log.String(), "with what they keep across one") {
			t.Errorf("the log %q, want the crash named a reset that keeps what a reset keeps", log.String())
		}
	})
}
