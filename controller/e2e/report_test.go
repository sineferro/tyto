// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	temp, out, rating = statekey.Quantity("gpu1.temp"), statekey.Quantity("psu1.out"), statekey.Quantity("psu1.rating")
	ticked            = machine.Command{From: machine.Source{Kind: machine.Scheduler}, Act: machine.Tick{}}
	powerCut          = machine.Command{From: machine.Source{Kind: machine.Operator},
		Act: machine.Power{Computer: "host", Op: machine.Button}}
)

// Epoch is 2 modulo 5 in epoch seconds, so the temperature entry (phase 3) refreshes at ticks 1, 6, 11, 16, the
// output entry (phase 1) at 4, 9, 14 and the rating entry (phase 4) at 2, 7, 12, 17.
func entries(t testing.TB) []controller.Entry {
	at := func(text string) time.Time {
		ts, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	return []controller.Entry{
		{ID: "rpt.temp", Of: "gpu1.temp", Every: 5 * time.Second, Captured: at("2026-01-01T00:00:03.250+02:00")},
		{ID: "rpt.out", Of: "psu1.out", Every: 5 * time.Second, Captured: at("2026-01-01T00:00:01Z")},
		{ID: "rpt.rating", Of: "psu1.rating", Every: 5 * time.Second, Captured: at("2025-12-31T22:00:04.999Z")},
	}
}

var (
	refreshAt = map[string][]int{"rpt.temp": {1, 6, 11, 16}, "rpt.out": {4, 9, 14}, "rpt.rating": {2, 7, 12, 17}}
	before    = map[string]int{"rpt.temp": -4, "rpt.out": -1, "rpt.rating": -3}
	sourceOf  = map[string]statekey.Key{"rpt.temp": temp, "rpt.out": out, "rpt.rating": rating}
)

func tickAt(n int) time.Time { return epoch.Add(time.Duration(n) * time.Second) }

func ok(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }

// feed is a scripted machine that ticks: the temperature moves every tick, the output on two ticks of three, and
// the rating never, so some ticks publish no batch for a quantity, or none at all.
type feed struct {
	m    *machinetest.Machine
	clk  *clock.Driven
	now  map[statekey.Key]machine.Value
	seen map[int]map[statekey.Key]machine.Value // the sources as of each tick
	hold bool                                   // the temperature stops moving
}

func newFeed() *feed {
	clk := clock.NewDriven(epoch)
	now := map[statekey.Key]machine.Value{temp: ok("40"), out: ok("12.00"), rating: ok("3000")}
	m := machinetest.New(clk, now)
	m.Script(func(machine.Command, machine.Instant) (machine.Result, []machine.Change) {
		return machine.Result{Outcome: machine.Applied}, nil
	})
	return &feed{m: m, clk: clk, now: maps.Clone(now),
		seen: map[int]map[statekey.Key]machine.Value{0: maps.Clone(now)}}
}

// tick advances to tick n and publishes what it changed.
func (f *feed) tick(n int) {
	f.clk.Advance(tickAt(n).Sub(f.clk.Now()))
	next := maps.Clone(f.now)
	if !f.hold {
		next[temp] = ok(strconv.Itoa(40 + n%4))
	}
	if n%3 != 0 {
		next[out] = ok(fmt.Sprintf("12.%02d", n))
	}
	var ch []machine.Change
	for _, k := range []statekey.Key{temp, out} {
		if next[k] != f.now[k] {
			ch = append(ch, machine.Change{Key: k, Value: next[k]})
		}
	}
	f.m.Publish(ticked, ch...)
	f.now, f.seen[n] = next, maps.Clone(next)
}

func (f *feed) reports(t testing.TB) *controller.Reports {
	t.Helper()
	r, err := controller.NewReports(f.m, f.clk, entries(t))
	if err != nil || r == nil {
		t.Fatalf("NewReports = %v, %v", r, err)
	}
	return r
}

type reading struct {
	v  machine.Value
	at time.Time
}

func readAll(t testing.TB, r *controller.Reports) map[string]reading {
	t.Helper()
	out := map[string]reading{}
	for id := range sourceOf {
		v, at, found := r.Read(id)
		if !found {
			t.Fatalf("entry %s is not held", id)
		}
		out[id] = reading{v, at}
	}
	return out
}

func TestReports(t *testing.T) {
	t.Run("T-MODEL-227", func(t *testing.T) {
		t.Run("each entry starts with its quantity's value as of its last refresh", func(t *testing.T) {
			f := newFeed()
			for id, got := range readAll(t, f.reports(t)) {
				if want := (reading{f.seen[0][sourceOf[id]], tickAt(before[id])}); got != want {
					t.Errorf("%s = %+v at the start, want %+v", id, got, want)
				}
			}
			if _, _, found := f.reports(t).Read("rpt.none"); found {
				t.Error("an entry no report holds was read")
			}
		})
		t.Run("each entry refreshes at the ticks of its own phase, and at no other changes value or Timestamp",
			func(t *testing.T) {
				f := newFeed()
				r := f.reports(t)
				prev := readAll(t, r)
				for n := 1; n <= 17; n++ {
					f.tick(n)
					now := readAll(t, r)
					for id, src := range sourceOf {
						due := false
						for _, at := range refreshAt[id] {
							due = due || at == n
						}
						if want := (reading{f.seen[n][src], tickAt(n)}); due && now[id] != want {
							t.Errorf("tick %d: %s = %+v, want its source's %+v", n, id, now[id], want)
						} else if !due && now[id] != prev[id] {
							t.Errorf("tick %d: %s moved from %+v to %+v off its phase", n, id, prev[id], now[id])
						}
					}
					prev = now
				}
			})
		t.Run("read once after a long step, each entry holds its own last refresh's value and instant",
			func(t *testing.T) {
				f := newFeed()
				r := f.reports(t)
				for n := 1; n <= 12; n++ {
					f.tick(n)
				}
				got := readAll(t, r)
				for id, n := range map[string]int{"rpt.temp": 11, "rpt.out": 9, "rpt.rating": 12} {
					if want := (reading{f.seen[n][sourceOf[id]], tickAt(n)}); got[id] != want {
						t.Errorf("%s = %+v after twelve ticks, want %+v from tick %d", id, got[id], want, n)
					}
				}
				if f.seen[11][temp] == f.seen[12][temp] || f.seen[9][out] == f.seen[12][out] {
					t.Fatal("the feed did not move between an entry's refresh and the read; the case proves nothing")
				}
			})
		t.Run("a change between refreshes reaches an entry only at its next refresh, validity and all",
			func(t *testing.T) {
				f := newFeed()
				r := f.reports(t)
				f.tick(1)
				held, _, _ := r.Read("rpt.temp")
				f.clk.Advance(400 * time.Millisecond)
				f.hold = true
				f.m.Publish(powerCut, machine.Change{Key: temp, Value: machine.Value{Text: "41",
					Validity: machine.Unpowered}})
				f.now[temp] = machine.Value{Text: "41", Validity: machine.Unpowered}
				for n := 2; n <= 5; n++ {
					f.tick(n)
					if v, at, _ := r.Read("rpt.temp"); v != held || !at.Equal(tickAt(1)) {
						t.Fatalf("tick %d: the entry reads %+v at %v; want tick 1's %+v held", n, v, at, held)
					}
				}
				f.tick(6)
				if v, at, _ := r.Read("rpt.temp"); v.Validity != machine.Unpowered || !at.Equal(tickAt(6)) {
					t.Errorf("at its refresh the entry reads %+v at %v; want its source's unpowered read at tick 6", v, at)
				}
			})
		t.Run("a halted controller's entries hold while the machine carries on", func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			start := readAll(t, r)
			f.clk.Advance(500 * time.Millisecond)
			r.Halt()
			for n := 1; n <= 7; n++ {
				f.tick(n)
				if got := readAll(t, r); !maps.Equal(got, start) {
					t.Fatalf("tick %d, controller halted: entries %+v, want %+v held", n, got, start)
				}
			}
		})
		t.Run("a halt takes the refreshes due before it", func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			f.tick(1)
			f.clk.Advance(500 * time.Millisecond)
			r.Halt()
			if v, at, _ := r.Read("rpt.temp"); v != f.seen[1][temp] || !at.Equal(tickAt(1)) {
				t.Errorf("halted after tick 1, the entry reads %+v at %v; want tick 1's %+v", v, at, f.seen[1][temp])
			}
		})
		t.Run("an entry whose quantity the machine drops holds", func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			f.tick(1)
			held, _, _ := r.Read("rpt.temp")
			f.clk.Advance(400 * time.Millisecond)
			f.m.Publish(powerCut, machine.Change{Key: temp, Gone: true})
			f.hold = true
			delete(f.now, temp)
			for n := 2; n <= 6; n++ {
				f.tick(n)
			}
			if v, at, _ := r.Read("rpt.temp"); v != held || !at.Equal(tickAt(1)) {
				t.Errorf("with its quantity gone the entry reads %+v at %v; want tick 1's %+v held", v, at, held)
			}
		})
		t.Run("history the machine dropped leaves the entries to refresh from the present", func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			f.tick(1)
			readAll(t, r)
			for n := 2; n <= 5; n++ {
				f.tick(n)
			}
			f.m.Forget(f.m.View().Seq())
			f.tick(6)
			if v, at, _ := r.Read("rpt.temp"); v != f.seen[6][temp] || !at.Equal(tickAt(6)) {
				t.Errorf("after dropped history the entry reads %+v at %v; want tick 6's %+v", v, at, f.seen[6][temp])
			}
		})
		t.Run("entries read while the machine ticks", func(t *testing.T) {
			f := newFeed()
			r := f.reports(t)
			var wg sync.WaitGroup
			done := make(chan struct{})
			wg.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
						r.Read("rpt.temp")
					}
				}
			})
			for n := 1; n <= 20; n++ {
				f.tick(n)
			}
			close(done)
			wg.Wait()
			if _, at, _ := r.Read("rpt.temp"); !at.Equal(tickAt(16)) {
				t.Errorf("after twenty ticks the entry was refreshed at %v, want %v", at, tickAt(16))
			}
		})
		t.Run("NewReports refuses an entry the controller cannot refresh", func(t *testing.T) {
			f := newFeed()
			f.m.Publish(powerCut, machine.Change{Key: statekey.Quantity("rpt.dup"), Value: ok("1")},
				machine.Change{Key: statekey.Quantity("gpu1.temp@"), Value: ok("1")})
			good := entries(t)[0]
			for name, mod := range map[string]func(e *controller.Entry){
				"no interval":                      func(e *controller.Entry) { e.Every = 0 },
				"a negative interval":              func(e *controller.Entry) { e.Every = -5 * time.Second },
				"an interval of part of a second":  func(e *controller.Entry) { e.Every = 1500 * time.Millisecond },
				"a quantity the machine lacks":     func(e *controller.Entry) { e.Of = "gpu9.temp" },
				"no id":                            func(e *controller.Entry) { e.ID = "" },
				"an id with the refresh separator": func(e *controller.Entry) { e.ID = "rpt.x@" },
				"a quantity with it":               func(e *controller.Entry) { e.Of = "gpu1.temp@" },
			} {
				t.Run(name, func(t *testing.T) {
					e := good
					mod(&e)
					if r, err := controller.NewReports(f.m, f.clk, []controller.Entry{e}); !errors.Is(err,
						controller.ErrEntry) || r != nil {
						t.Errorf("NewReports = %v, %v; want ErrEntry", r, err)
					}
				})
			}
			for name, list := range map[string][]controller.Entry{
				"the same id twice": {good, entries(t)[1], good},
				"a quantity that names an entry": {{ID: "rpt.dup", Of: "gpu1.temp", Every: 5 * time.Second},
					{ID: "rpt.of", Of: "rpt.dup", Every: 5 * time.Second}},
			} {
				t.Run(name, func(t *testing.T) {
					if r, err := controller.NewReports(f.m, f.clk, list); !errors.Is(err, controller.ErrEntry) || r != nil {
						t.Errorf("NewReports = %v, %v; want ErrEntry", r, err)
					}
				})
			}
		})
	})
}
