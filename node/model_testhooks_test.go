// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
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
	return &replay{n: r.n, client: wireClient(t, addr), account: replayAccount}
}

func TestModelRestart(t *testing.T) {
	t.Run("T-MODEL-050", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			lone := identified(t, m)
			reps, err := replica.Draw(lone.Capture, "lab", 2)
			if err != nil {
				t.Fatal(err)
			}
			second := lone
			second.Index, second.view = 2, reps[1]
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
	t.Run("the unmodelled writes stay listed across a restart", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r, _ := stoppable(t, modelledCfg(t, m, m.Bundles(t)[0]), clock.NewDriven(epoch))
			if got := r.fetch(t, "PATCH", m.System(), `{"AssetTag":"t"}`); got.Status/100 == 2 {
				t.Fatalf("PATCH = %d", got.Status)
			}
			r = crashOnce(t, r)
			if got := r.fetch(t, "PATCH", m.System(), `{"AssetTag":"t"}`); got.Status/100 == 2 {
				t.Fatalf("PATCH = %d", got.Status)
			}
			if rows, _ := unmodelledOf(t, r.n); len(rows) != 1 || rows[0].Count != 2 {
				t.Errorf("after a restart status lists %+v, want the one write twice", rows)
			}
		})
	})
}

var deriveUpdate = flag.Bool("derive.update", false, "rewrite testdata/derive.golden")

const deriveGoldenPath = "testdata/derive.golden"

// TestDeriveGolden pins what a modelled start derives from its capture before the machine is built: the binding's rows,
// the machine values they start at, the systems and hosts, and the rows the defaults it ran on show.
func TestDeriveGolden(t *testing.T) {
	t.Parallel()
	starts, err := machines.Starts("")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, s := range starts {
		fmt.Fprintf(&out, "== %s %s on %v\n", s.Machine, s.Bundle, s.On)
		out.WriteString(derivedOn(t, admission.For(s)))
	}
	if *deriveUpdate {
		if err := os.WriteFile(deriveGoldenPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(deriveGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Errorf("what the starts derive differs from %s: run with -derive.update to see how with git diff", deriveGoldenPath)
	}
}

// derivedOn is what the start req derives, as text; a start that is not modelled or is refused derives nothing.
func derivedOn(t *testing.T, req admission.Request) string {
	t.Helper()
	res, err := admitted.Resolved("", req)
	if err != nil {
		return "refused\n"
	}
	n, err := start(res, Config{Accounts: []controller.Account{replayAccount}, Seed: []byte("derive")}, clock.NewDriven(epoch))
	if err != nil || n.model == nil {
		return "none\n"
	}
	d := derivation(t, n)
	var out strings.Builder
	for _, r := range d.Binding.Rows {
		fmt.Fprintf(&out, "row %+v\n", r)
	}
	for _, k := range slices.Sorted(maps.Keys(d.Values)) {
		fmt.Fprintf(&out, "value %s = %q\n", k, d.Values[k].Text)
	}
	for _, p := range slices.Sorted(maps.Keys(d.Systems)) {
		fmt.Fprintf(&out, "system %s = %s\n", p, d.Systems[p])
	}
	for _, c := range slices.Sorted(maps.Keys(d.Hosts)) {
		fmt.Fprintf(&out, "host %s = %+v\n", c, d.Hosts[c])
	}
	for _, r := range append(d.Rows, d.Boot) {
		fmt.Fprintf(&out, "default %q = %q from %s\n", r.Name, r.Value, r.From)
	}
	return out.String()
}

// derivation is what the node n's start derives its model from.
func derivation(t *testing.T, n *Node) generate.Derived {
	t.Helper()
	d, err := generate.Derive(inputsOf(n.res, n.tree))
	if err != nil {
		t.Fatal(err)
	}
	return d
}
