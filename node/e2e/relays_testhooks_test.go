// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// intervalOf is the duration of an ISO 8601 recurrence interval of whole minutes or seconds, as a declared string.
func intervalOf(t *testing.T, declared string) time.Duration {
	t.Helper()
	var n int
	var unit string
	if _, err := fmt.Sscanf(strings.Trim(declared, `"`), "PT%d%1s", &n, &unit); err != nil || n <= 0 {
		t.Fatalf("the interval %s is not minutes or seconds: %v", declared, err)
	}
	if unit == "M" {
		return time.Duration(n) * time.Minute
	}
	return time.Duration(n) * time.Second
}

// relayedPanicRun checks m: a report held as captured refreshes at its interval, and one made when it is read
// stamps the clock of the read.
func relayedPanicRun(t *testing.T, m *machines.M) {
	relayed := m.RelayID(t)
	behind, report := m.Path("PortMetrics", 0), m.Behind("MetricReport", 0)
	var armed atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == relayed && armed.CompareAndSwap(true, false) {
			panic("the relayed controller, mid-request")
		}
	})
	var log guardedBuffer
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Log = &log
	clk := clock.NewDriven(epoch)
	r, _ := stoppable(t, cfg, clk)
	addr := r.n.RedfishAddr().String()
	token := loginAt(t, addr, replayAccount)
	stamp := servedLiteral(t, r, report, "/MetricValues/0/Timestamp")

	armed.Store(true)
	if got := r.fetch(t, "GET", behind); got.Status != 503 {
		t.Errorf("the request the relayed controller panicked in = %d %s, want 503", got.Status, got.Body)
	}
	if armed.Load() {
		t.Fatal("the relayed controller was never entered")
	}
	for _, path := range []string{behind, report} {
		if got := r.fetch(t, "GET", path); got.Status != 503 {
			t.Errorf("after the panic %s = %d, want it answered as down", path, got.Status)
		}
	}
	if status, _ := getWith(t, addr, m.System(), token); status != 200 {
		t.Errorf("after the relayed controller's panic the BMC answers its own session %d, want it serving on", status)
	}
	seq := r.n.Machine().View().Seq()
	clk.Advance(3 * time.Second)
	if r.n.Machine().View().Seq() == seq {
		t.Error("the machine stood still after the relayed controller's panic")
	}
	fs := r.n.Validity().Failures
	if len(fs) != 1 || fs[0].Kind != "panic" || fs[0].Unit != relayed || fs[0].Marker == "" ||
		!strings.Contains(log.String(), fs[0].Marker) {
		t.Errorf("failures %+v (log %q), want the relayed controller's panic under a crash marker the log names", fs,
			log.String())
	}
	if len(faultList(t, r.n)) != 0 {
		t.Errorf("protocol faults %+v after the panic, want none", faultList(t, r.n))
	}
	if _, ok := r.n.Machine().View().Value(machine.Faulted(relayed, machine.FaultAbsent)); ok {
		t.Error("the machine holds the relayed controller as absent after the panic")
	}

	reset := `{"controller":"` + relayed + `"}`
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", reset); code != 204 {
		t.Fatalf("reset of the relayed controller = %d %s", code, body)
	}
	if got := r.fetch(t, "GET", behind); got.Status != 503 || !bytes.Equal(got.Body, m.NotReady(t)) {
		t.Errorf("while the revived controller boots its counters = %d %.200s, want the not-ready form", got.Status,
			got.Body)
	}
	clk.Advance(bootOf(t, m, m.RelayAnswerer(t)))
	stamped := func(literal string) time.Time {
		at, err := time.Parse(time.RFC3339Nano, strings.Trim(literal, `"`))
		testkit.Must(t, err)
		return at
	}
	var def string
	testkit.Must(t, json.Unmarshal([]byte(m.Declared(t, report, "/MetricReportDefinition/@odata.id")), &def))
	kind := strings.Trim(m.Declared(t, def, "/MetricReportDefinitionType"), `"`)
	if kind == "OnRequest" {
		// A report made when it is read stamps its entry with the clock of the read.
		if got := servedLiteral(t, r, report, "/MetricValues/0/Timestamp"); !stamped(got).Equal(clk.Now()) {
			t.Errorf("the on-request report entry reads %s once the relayed controller booted, want the clock's %s", got,
				clk.Now().UTC().Format(time.RFC3339Nano))
		}
	} else {
		if got := servedLiteral(t, r, report, "/MetricValues/0/Timestamp"); got != stamp {
			t.Errorf("the report entry reads %s once the relayed controller booted, want %s: no refresh due", got, stamp)
		}
		// The entry refreshes at its captured stamp's phase, a whole number of intervals on from it.
		interval := intervalOf(t, m.Declared(t, def, "/Schedule/RecurrenceInterval"))
		first, now := stamped(stamp), clk.Now()
		if first.After(now) {
			t.Fatalf("the report entry was stamped %s, after the node's clock %s", first, now)
		}
		due := first.Add((now.Sub(first)/interval + 1) * interval)
		clk.Advance(due.Sub(now))
		got := servedLiteral(t, r, report, "/MetricValues/0/Timestamp")
		if !stamped(got).Equal(due) {
			t.Errorf("the report entry stamped %s at the first refresh due once the relayed controller booted, want %s",
				got, due.UTC().Format(time.RFC3339Nano))
		}
		clk.Advance(interval)
		if got := servedLiteral(t, r, report, "/MetricValues/0/Timestamp"); !stamped(got).Equal(due.Add(interval)) {
			t.Errorf("the report entry reads %s a refresh later, want %s", got,
				due.Add(interval).UTC().Format(time.RFC3339))
		}
	}
	if got := r.fetch(t, "GET", behind); got.Status != 200 {
		t.Errorf("the relayed counters answer %d once it is back, want 200", got.Status)
	}
}

// A panic in the relayed controller of any id is listed under that id, and the operator's reset brings it back.
func TestRelayedPanicID(t *testing.T) {
	for _, id := range relayIDs {
		t.Run(id, func(t *testing.T) { relayedPanicRun(t, relayedAt(t, id)) })
	}
}

func TestRelayedPanic(t *testing.T) {
	t.Run("T-MODEL-218", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			relayedPanicRun(t, m)
		})
	})
	t.Run("a panic of a relayed controller already replaced is listed and leaves the new one serving", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			behindPath, relayed := m.Path("PortMetrics", 0), m.RelayID(t)
			var calls atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			free := func() { once.Do(func() { close(release) }) }
			faulting(t, func(_ int, unit string) {
				if unit != relayed {
					return
				}
				switch calls.Add(1) {
				case 1:
					close(entered)
					<-release
					panic("the old relayed controller, late")
				case 2:
					panic("the old relayed controller, mid-request")
				}
			})
			var log guardedBuffer
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			cfg.Log = &log
			clk := clock.NewDriven(epoch)
			r, _ := stoppable(t, cfg, clk)
			t.Cleanup(free) // after the node's own, so that it runs first
			late := make(chan int, 1)
			slow := &replay{n: r.n, client: wireClient(t, r.n.RedfishAddr().String()), account: replayAccount}
			go func() { late <- slow.statusOf("GET", behindPath) }()
			select {
			case <-entered:
			case <-time.After(failsafe):
				t.Fatal("the slow request never reached the relayed controller")
			}
			panicked := make(chan int, 1)
			go func() { panicked <- r.statusOf("GET", behindPath) }()
			select {
			case status := <-panicked:
				if status != 503 {
					t.Fatalf("the panicking request = %d", status)
				}
			case <-time.After(failsafe):
				t.Fatal("the panicking request was never answered")
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"`+relayed+`"}`); code != 204 {
				t.Fatal(code)
			}
			free()
			select {
			case status := <-late:
				if status != 503 {
					t.Errorf("the late request = %d, want 503", status)
				}
			case <-time.After(failsafe):
				t.Fatal("the late request was never answered")
			}
			clk.Advance(bootOf(t, m, m.RelayAnswerer(t)))
			if got := r.fetch(t, "GET", behindPath); got.Status != 200 {
				t.Errorf("after the old controller's late panic the new one answers %d once booted, want it serving", got.Status)
			}
			fs := r.n.Validity().Failures
			if len(fs) != 2 {
				t.Fatalf("failures %+v, want both panics listed", fs)
			}
			for _, f := range fs {
				if !strings.Contains(log.String(), f.Marker+":") {
					t.Errorf("the log %q does not name %s", log.String(), f.Marker)
				}
			}
		})
	})
}

// A relay that always answers is open whatever the host does, but while the relayed controller panics or is down, the BMC
// still answers for it in the family's not-ready form.
func TestAlwaysRelayShutForm(t *testing.T) {
	ms, err := machines.Of(machines.Crafted(t,
		machines.Replace("platforms/relay/topology.yaml", "readiness: host-boot-complete", "readiness: always")))
	if err != nil {
		t.Fatal(err)
	}
	m := ms[slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "relay" })]
	relayed, behind := m.RelayID(t), m.Path("PortMetrics", 0)
	var armed atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == relayed && armed.CompareAndSwap(true, false) {
			panic("the relayed controller, mid-request")
		}
	})
	clk := clock.NewDriven(epoch)
	r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clk)
	shut := func(why string) {
		t.Helper()
		if got := r.fetch(t, "GET", behind); got.Status != 503 || !bytes.Equal(got.Body, m.NotReady(t)) {
			t.Errorf("%s: the relayed counters = %d %.120s, want 503 in the not-ready form", why, got.Status, got.Body)
		}
	}
	if got := r.fetch(t, "GET", behind); got.Status != 200 {
		t.Fatalf("with the host off the relayed counters = %d, want them relayed", got.Status)
	}
	armed.Store(true)
	shut("the request it panics in")
	shut("down after the panic")
}

// A relayed controller composed again after its panic draws its seeded tags under a seed of its own: the body a reset
// serves is tagged once, the same for the same seed, and the one its revival serves another way.
func TestRevivedTagSeed(t *testing.T) {
	m := machines.Named(t, "relay")
	id, path := m.RelayID(t), m.Path("PortMetrics", 0)
	var armed atomic.Bool
	faulting(t, func(_ int, unit string) {
		if unit == id && armed.CompareAndSwap(true, false) {
			panic("the relayed controller, mid-request")
		}
	})
	booted := func(crash bool) (string, []byte) {
		cfg := modelledCfg(t, m, m.Bundles(t)[0])
		cfg.Profiles = profiledAs(cfg.Profiles, m.Machine.Family, func(p *profile.Profile) {
			p.Relays = maps.Clone(p.Relays)
			r := p.Relays[id]
			r.Bodies.ETag = manual(profile.ETag{Digits: 12, Seeded: true})
			p.Relays[id] = r
		})
		cfg.Seed = []byte("seed-a")
		r := modelServed(t, cfg)
		if crash {
			armed.Store(true)
			if got := r.fetch(t, "GET", path); got.Status != 503 || armed.Load() {
				t.Fatalf("the request the relayed controller was to panic in = %d", got.Status)
			}
		}
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"`+id+`"}`); code != 204 {
			t.Fatalf("reset of %s = %d %s", id, code, body)
		}
		r.clk.Advance(bootOf(t, m, answerer.ID(id)))
		got := r.fetch(t, "GET", path)
		return strings.Join(wire.Values(got.Headers, "ETag"), ","), got.Body
	}
	reset, body := booted(false)
	again, _ := booted(false)
	revived, revivedBody := booted(true)
	if !bytes.Equal(body, revivedBody) {
		t.Fatalf("the reset and the revived controller serve %s and %s, want one body to tell their tags apart", body,
			revivedBody)
	}
	if reset == "" || reset != again || revived == reset {
		t.Errorf("tags after a reset %q, then %q; after a revival %q; want one tag per seed, and another revived", reset,
			again, revived)
	}
}
