// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/node/nodetest"
)

// crashOnce has the node's next request panic in its view, and waits for the node to serve again.
func crashOnce(t *testing.T, r *replay) *replay {
	t.Helper()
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
	return &replay{Replay: nodetest.ReplayAt(t, addr), n: r.n}
}

func TestModelRestart(t *testing.T) {
	t.Run("T-MODEL-050", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			lone := identified(t, m)
			reps, err := replica.Draw(lone.Capture, replica.Nodes{Deployment: "lab", Drawn: true, First: 1, Count: 2})
			if err != nil {
				t.Fatal(err)
			}
			second := lone
			second.Index, second.view = 2, reps[1].Store
			accel, card := machines.Replaceable(t, m.PlatformAt(t, m.Bundles(t)[0]))
			for name, cfg := range map[string]rig{"a lone node": lone, "a replica": second} {
				var log guardedBuffer
				cfg.Log = &log
				a, stop := stoppable(t, cfg, clock.NewDriven(epoch))
				captured := identityOf(t, m, a)
				operated(t, a.n, "replace", fmt.Sprintf(`{"component":%q,"serial":"SYN-ACC-7003"}`, accel))
				was := identityOf(t, m, a)
				if was[card] != `"SYN-ACC-7003"` {
					t.Fatalf("%s: the replaced serial reads %s", name, was[card])
				}
				a = crashOnce(t, a)
				if got := identityOf(t, m, a); !maps.Equal(got, was) {
					t.Errorf("%s: after its controllers restart the node serves %v, want %v", name, got, was)
				}
				if !strings.Contains(log.String(), "the machine carries on") {
					t.Errorf("%s: the log %q, want the restart named one of the controllers alone", name, log.String())
				}
				snap := snapshotOf(t, a.n)
				stop()

				b, _ := stoppable(t, cfg, clock.NewDriven(epoch))
				if got := identityOf(t, m, b); !maps.Equal(got, captured) {
					t.Fatalf("%s: a new node serves %v before its restore, want %v", name, got, captured)
				}
				if code, body := adminSend(t, b.n, "POST", "/admin/v1/restore", snap); code != 204 {
					t.Fatalf("%s: restore = %d %s", name, code, body)
				}
				if got := identityOf(t, m, b); !maps.Equal(got, was) {
					t.Errorf("%s: the node restarted from its snapshot serves %v, want %v", name, got, was)
				}
			}
		})
	})
	t.Run("a relayed controller's store outlives a restart, as its reset keeps it", func(t *testing.T) {
		m, dimm := pointedRelay(t)
		r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clock.NewDriven(epoch))
		if got := r.Fetch(t, "PATCH", dimm, `{"CapacityMiB":2048}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		r = crashOnce(t, r)
		if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "2048" {
			t.Errorf("CapacityMiB is %s after a restart, want the 2048 written before it", got)
		}
	})
	t.Run("a restart refused the state a controller kept goes on with it as composed, and says so", func(t *testing.T) {
		m, dimm := pointedRelay(t)
		cfg := modelledCfg(t, m, m.Bundles(t)[0])
		var log guardedBuffer
		cfg.Log = &log
		r, _ := stoppable(t, cfg, clock.NewDriven(epoch))
		if got := r.Fetch(t, "PATCH", dimm, `{"CapacityMiB":2048}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		refuseKept(true)
		t.Cleanup(func() { refuseKept(false) })
		r = crashOnce(t, r)
		if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "1024" {
			t.Errorf("CapacityMiB is %s after a restart refused what was kept, want the captured 1024", got)
		}
		if !strings.Contains(log.String(), "starts as composed") {
			t.Errorf("the log %q, want the refusal named", log.String())
		}
	})
	t.Run("a restart leaves out a value that its controller cannot hold, names its place and keeps the rest", func(t *testing.T) {
		m := machines.Named(t, "relay")
		cfg := modelledCfg(t, m, m.Bundles(t)[0])
		var log guardedBuffer
		cfg.Log = &log
		classes := map[controller.Place]controller.WriteRule{{Path: m.System(), Pointer: "/AssetTag"}: {
			Class: controller.WriteStored}}
		withClasses(t, classes)
		r, _ := stoppable(t, cfg, clock.NewDriven(epoch))
		was := servedLiteral(t, r, m.System(), "/AssetTag")
		if got := r.Fetch(t, "PATCH", m.System(), `{"AssetTag":"rack-7"}`); got.Status/100 != 2 {
			t.Fatalf("PATCH = %d %s", got.Status, got.Body)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/lockdown", `{"controller":"bmc"}`)
		clear(classes) // which the controller of the next life is made by
		r = crashOnce(t, r)
		if got := servedLiteral(t, r, m.System(), "/AssetTag"); got != was {
			t.Errorf("AssetTag is %s after the restart, want the captured %s", got, was)
		}
		if !r.n.current().Save().Lockdown {
			t.Error("the lockdown is lost with the value left out")
		}
		if got := log.String(); !strings.Contains(got, m.System()+"#/AssetTag") || strings.Contains(got, "rack-7") ||
			strings.Contains(got, "starts as composed") {
			t.Errorf("the log %q, want the place of the value left out named, and not the value", got)
		}
	})
	t.Run("a restart that panics taking what a controller hands on goes on with it composed, and lists it", func(t *testing.T) {
		// keeping is taking its durable state; handing, the writes and log entries it hands on.
		for _, at := range []string{"keeping", "handing"} {
			m, dimm := pointedRelay(t)
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			var log guardedBuffer
			cfg.Log = &log
			r, stop := stoppable(t, cfg, clock.NewDriven(epoch))
			if got := r.Fetch(t, "PATCH", dimm, `{"CapacityMiB":2048}`); got.Status/100 != 2 {
				t.Fatalf("%s: PATCH = %d %s", at, got.Status, got.Body)
			}
			var armed atomic.Bool
			armed.Store(true)
			faulting(t, func(_ int, unit string) {
				switch {
				case unit == "redfish" && armed.CompareAndSwap(true, false):
					panic("a view, mid-request")
				case unit == at:
					panic("a controller torn by the crash")
				}
			})
			addr := r.n.RedfishAddr().String()
			if status := tried(t, addr, "/redfish/v1"); status != 0 {
				t.Fatalf("%s: the panicking request was answered %d", at, status)
			}
			servingAgain(t, addr)
			r = &replay{Replay: nodetest.ReplayAt(t, addr), n: r.n}
			if got := servedLiteral(t, r, dimm, "/CapacityMiB"); got != "1024" {
				t.Errorf("%s: CapacityMiB is %s after a restart that could not take what was kept, want the captured 1024",
					at, got)
			}
			if !strings.Contains(log.String(), "starts as composed") || strings.Contains(log.String(), "serves no more") {
				t.Errorf("%s: the log %q, want the state named lost and the node serving", at, log.String())
			}
			var units []string
			for _, f := range r.n.Validity().Failures {
				units = append(units, f.Unit)
			}
			if slices.Sort(units); !slices.Equal(units, []string{"bmc", "redfish", m.RelayID(t)}) {
				t.Errorf("%s: failures in %v, want the view's panic and each controller's lost state", at, units)
			}
			stop()
		}
	})
	t.Run("the unmodelled writes stay listed across a restart", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clock.NewDriven(epoch))
			if got := r.Fetch(t, "PATCH", m.System(), `{"AssetTag":"t"}`); got.Status/100 == 2 {
				t.Fatalf("PATCH = %d", got.Status)
			}
			r = crashOnce(t, r)
			if got := r.Fetch(t, "PATCH", m.System(), `{"AssetTag":"t"}`); got.Status/100 == 2 {
				t.Fatalf("PATCH = %d", got.Status)
			}
			if rows, _ := unmodelledOf(t, r.n); len(rows) != 1 || rows[0].Count != 2 {
				t.Errorf("after a restart status lists %+v, want the one write twice", rows)
			}
		})
	})
}
