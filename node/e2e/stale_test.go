// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/belief"
)

const staleLife = "  surface-life: {redfish: {restart: 45s}}\n"

const staleRule = "  desync: {effects: [{effect: boot-order, outcome: dropped, reports: asked}]}\n"

const staleSerie = "SN-STALE-9"

// staleRig is m's first bundle modelled, with extra put at the head of the capabilities of its BMC's set and of its
// relayed controller's.
func staleRig(t *testing.T, m *machines.M, bmc, satellite string) rig {
	t.Helper()
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.Roost = m.EditedRoost(t, func(tree string) {
		for id, extra := range map[string]string{"bmc": bmc, m.RelayID(t): satellite} {
			if extra == "" {
				continue
			}
			at := filepath.Join(tree, "controllers", id, "L1.yaml")
			b, err := os.ReadFile(at)
			testkit.Must(t, err)
			edited := strings.Replace(string(b), "capabilities:\n", "capabilities:\n"+extra, 1)
			if edited == string(b) {
				t.Fatal("the edit did not apply")
			}
			testkit.Must(t, os.WriteFile(at, []byte(edited), 0o600))
		}
	})
	return cfg
}

// desyncRows are the rows of the node's status that list what a surface of controller shows apart from the truth.
func desyncRows(t *testing.T, n served, controller string) []belief.Differ {
	t.Helper()
	var doc struct {
		Desync struct{ Controllers []belief.Report }
	}
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "GET", "/admin/v1/status", "")), &doc))
	for _, c := range doc.Desync.Controllers {
		if c.Controller == controller {
			return c.Differs
		}
	}
	t.Fatalf("status lists no desync of %s: %+v", controller, doc.Desync.Controllers)
	return nil
}

func rowOf(rows []belief.Differ, key string) (belief.Differ, bool) {
	i := slices.IndexFunc(rows, func(d belief.Differ) bool { return d.Key == key })
	if i < 0 {
		return belief.Differ{}, false
	}
	return rows[i], true
}

// sameRows says whether a and b list the same rows, their values compared by what they hold.
func sameRows(a, b []belief.Differ) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func pressedOn(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/button", `{"computer":"host"}`)
	r.clk.Advance(time.Minute)
}

func TestStaleDesync(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-424", func(t *testing.T) {
		staleRowsOwn(t)
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			r := modelServed(t, staleRig(t, m, staleLife+staleRule, ""))
			held := servedLiteral(t, r, m.System(), "/Boot/BootOrder")
			var order []string
			testkit.Must(t, json.Unmarshal([]byte(held), &order))
			slices.Reverse(order)
			b, _ := json.Marshal(order)
			other := string(b)
			adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"boot-order"}`)
			if got := r.Fetch(t, "PATCH", m.System(), `{"Boot":{"BootOrder":`+other+`}}`); got.Status/100 != 2 {
				t.Fatalf("PATCH of the boot order = %d %s", got.Status, got.Body)
			}
			rows := desyncRows(t, r.n, "bmc")
			if len(rows) != 1 || rows[0].Cause.By == "stale" || rows[0].Surface != "redfish" {
				t.Fatalf("an up surface lists %+v, want the overlay's one row", rows)
			}
			overlay := rows[0]
			pressedOn(t, r)
			if rows := desyncRows(t, r.n, "bmc"); !sameRows(rows, []belief.Differ{overlay}) {
				t.Errorf("an up surface lists %+v after a change of the truth, want the overlay's row alone", rows)
			}
			since := r.clk.Now()
			wantSet(t, r.n, "stale", "10m")
			pressedOn(t, r)
			if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
				t.Errorf("a stale surface reads %s, want the Off it went stale at", got)
			}
			if got := servedLiteral(t, r, m.System(), "/Boot/BootOrder"); got != other {
				t.Errorf("a stale surface reads the order %s, want the overlay's %s kept in its copy", got, other)
			}
			rows = desyncRows(t, r.n, "bmc")
			if got, ok := rowOf(rows, overlay.Key); !ok || !sameRows([]belief.Differ{got}, []belief.Differ{overlay}) {
				t.Errorf("a stale surface lists %+v for the overlay's key, want its row %+v, the copy holding it",
					got, overlay)
			}
			power, ok := rowOf(rows, "host.power")
			if !ok || power.Cause.By != "stale" || !power.Cause.At.Equal(since) || power.Cause.Effect != "" ||
				power.Cause.Outcome != "" || power.Surface != "redfish" || power.Belief == nil || *power.Belief != "off" ||
				power.Truth == nil || *power.Truth != "on" {
				t.Errorf("a stale surface lists %+v for the power, want off shown, on held, by stale from the instant",
					power)
			}
			for _, d := range rows {
				if d.Key != overlay.Key && d.Cause.By != "stale" {
					t.Errorf("a stale surface lists %+v, want every row but the overlay's to be by stale", d)
				}
			}
			r.clk.Advance(10 * time.Minute)
			if rows := desyncRows(t, r.n, "bmc"); !sameRows(rows, []belief.Differ{overlay}) {
				t.Errorf("a surface caught up lists %+v, want the overlay's row alone", rows)
			}
		})
	})
}

func TestStaleRelays(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-426", func(t *testing.T) {
		staleRowsRelayed(t)
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			const board = "/redfish/v1/Systems/Board_0"
			accel := machines.QryAccel(1)
			t.Run("a plain relay answers from the truth the copy holds, not the exposing BMC's belief", func(t *testing.T) {
				r := modelServed(t, staleRig(t, m, staleLife+staleRule, ""))
				believeOff(t, r, "bmc")
				if got := servedLiteral(t, r, board, "/PowerState"); got != `"On"` {
					t.Fatalf("the relayed controller reads %s, want the truth", got)
				}
				wantSet(t, r.n, "stale", "10m")
				pressedOn(t, r)
				if got := servedLiteral(t, r, board, "/PowerState"); got != `"On"` {
					t.Errorf("a stale relay reads %s after the host went off, want the On the copy holds", got)
				}
				if got := r.StatusOf("HEAD", board); got != 405 {
					t.Errorf("a HEAD through a stale surface = %d, want the relay's 405, open as the copy holds the host", got)
				}
				if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
					t.Errorf("the BMC reads %s, want the Off it believes, kept by its copy", got)
				}
				r.clk.Advance(10 * time.Minute)
				if got := r.Fetch(t, "GET", board); got.Status == 200 {
					t.Errorf("a relay caught up answers %d with the host off, want it shut", got.Status)
				}
			})
			t.Run("a plain relay shows the machine it held, until the surface is up", func(t *testing.T) {
				r := modelServed(t, staleRig(t, m, staleLife, ""))
				was := servedLiteral(t, r, accel, "/SerialNumber")
				wantSet(t, r.n, "stale", "")
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"accel1","serial":"`+staleSerie+`"}`)
				if got := servedLiteral(t, r, accel, "/SerialNumber"); got != was {
					t.Errorf("a stale relay reads the serial %s after a replace, want the %s it held", got, was)
				}
				wantSet(t, r.n, "up", "")
				if got := servedLiteral(t, r, accel, "/SerialNumber"); got != `"`+staleSerie+`"` {
					t.Errorf("the relay of a surface set up reads %s, want the replaced part's", got)
				}
			})
			t.Run("a relayed controller that desyncs answers from the view it held, overlay and all", func(t *testing.T) {
				r := modelServed(t, staleRig(t, m, staleLife, staleRule))
				believeOff(t, r, m.RelayID(t))
				was := servedLiteral(t, r, accel, "/SerialNumber")
				if got := servedLiteral(t, r, board, "/PowerState"); got != `"Off"` {
					t.Fatalf("the relayed controller reads %s, want the Off it believes", got)
				}
				wantSet(t, r.n, "stale", "10m")
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"accel1","serial":"`+staleSerie+`"}`)
				if got := servedLiteral(t, r, accel, "/SerialNumber"); got != was {
					t.Errorf("a stale desyncing relay reads the serial %s after a replace, want the %s it held", got, was)
				}
				if got := servedLiteral(t, r, board, "/PowerState"); got != `"Off"` {
					t.Errorf("a stale desyncing relay reads %s, want the Off its copy holds", got)
				}
				r.clk.Advance(10 * time.Minute)
				if got := servedLiteral(t, r, accel, "/SerialNumber"); got != `"`+staleSerie+`"` {
					t.Errorf("a relay caught up reads %s, want the replaced part's", got)
				}
			})
		})
	})
}

func TestStaleReports(t *testing.T) {
	t.Parallel()
	for relay, rule := range map[string]string{"plain": "", "desyncing": staleRule} {
		t.Run("a stale surface shows a "+relay+" relay's report entries as they stood, and the refreshes once it is up",
			func(t *testing.T) { staleReports(t, rule) })
	}
}

func staleReports(t *testing.T, rule string) {
	t.Helper()
	machines.Each(t, []string{"relay", "metric-report"}, func(t *testing.T, m *machines.M) {
		r := modelServed(t, staleRig(t, m, staleLife, rule))
		report := m.Behind("MetricReport", 0)
		const stamp = "/MetricValues/0/Timestamp"
		was := servedLiteral(t, r, report, stamp)
		r.clk.Advance(time.Hour)
		live := servedLiteral(t, r, report, stamp)
		if live == was {
			t.Fatalf("the entry reads %s an hour on, want it refreshed", live)
		}
		wantSet(t, r.n, "stale", "3h")
		r.clk.Advance(time.Hour)
		if got := servedLiteral(t, r, report, stamp); got != live {
			t.Errorf("a stale surface reads the entry stamped %s, want the %s it held", got, live)
		}
		wantSet(t, r.n, "up", "")
		if got := servedLiteral(t, r, report, stamp); got == live {
			t.Errorf("a surface set up reads the entry stamped %s, want it refreshed", got)
		}
	})
}

// reportOf is the report of controller in the node's status, and whether status lists one.
func reportOf(t *testing.T, n served, controller string) (belief.Report, bool) {
	t.Helper()
	var doc struct {
		Desync struct{ Controllers []belief.Report }
	}
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "GET", "/admin/v1/status", "")), &doc))
	for _, c := range doc.Desync.Controllers {
		if c.Controller == controller {
			return c, true
		}
	}
	return belief.Report{}, false
}

// rowShowing is the row of rows whose belief is shown and truth is real.
func rowShowing(rows []belief.Differ, shown, real string) (belief.Differ, bool) {
	i := slices.IndexFunc(rows, func(d belief.Differ) bool {
		return d.Belief != nil && *d.Belief == shown && d.Truth != nil && *d.Truth == real
	})
	if i < 0 {
		return belief.Differ{}, false
	}
	return rows[i], true
}

// staleRowsOwn pins the rows of a stale surface of a BMC that does not desync.
func staleRowsOwn(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		t.Run("a BMC that does not desync reports nothing while up, and stale rows dated by its copy", func(t *testing.T) {
			r := modelServed(t, staleRig(t, m, staleLife, ""))
			rep, ok := reportOf(t, r.n, "bmc")
			if !ok || len(rep.Differs) != 0 || rep.Armed == nil || rep.Deferred == nil || rep.Refused == nil ||
				rep.Unlisted != 0 {
				t.Fatalf("an up surface's BMC reports %+v (listed %v), want an empty report", rep, ok)
			}
			taken := r.clk.Now()
			wantSet(t, r.n, "stale", "")
			pressedOn(t, r)
			power, ok := rowOf(desyncRows(t, r.n, "bmc"), "host.power")
			if !ok || power.Cause.By != belief.ByStale || !power.Cause.At.Equal(taken) || power.Belief == nil ||
				*power.Belief != "on" || power.Truth == nil || *power.Truth != "off" {
				t.Fatalf("a stale surface lists %+v for the power, want on shown and off held, by stale at %s", power, taken)
			}
			r.clk.Advance(time.Hour)
			wantSet(t, r.n, "stale", "")
			if p, _ := rowOf(desyncRows(t, r.n, "bmc"), "host.power"); !p.Cause.At.Equal(taken) {
				t.Errorf("a surface set stale again lists the power at %s, want the %s its kept copy was taken at",
					p.Cause.At, taken)
			}
			wantSet(t, r.n, "up", "")
			if rows := desyncRows(t, r.n, "bmc"); len(rows) != 0 {
				t.Errorf("a surface set up lists %+v, want none", rows)
			}
		})
	})
}

// staleRowsRelayed pins the rows of the controllers a stale surface relays.
func staleRowsRelayed(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		const board = "/redfish/v1/Systems/Board_0"
		relay := m.RelayID(t)
		t.Run("a plain relay's rows are what it shows from the copy, under its own report", func(t *testing.T) {
			r := modelServed(t, staleRig(t, m, staleLife+staleRule, ""))
			believeOff(t, r, "bmc")
			wantSet(t, r.n, "stale", "10m")
			pressedOn(t, r)
			if got := servedLiteral(t, r, board, "/PowerState"); got != `"On"` {
				t.Fatalf("the relayed controller reads %s, want the On its copy holds", got)
			}
			power, ok := rowOf(desyncRows(t, r.n, relay), "host.power")
			if !ok || power.Cause.By != belief.ByStale || power.Belief == nil || *power.Belief != "on" {
				t.Errorf("the relay lists %+v for the power it shows from the copy, want on by stale", power)
			}
			if _, ok := rowOf(desyncRows(t, r.n, "bmc"), "host.power"); ok {
				t.Error("the BMC lists the power, which its copy shows as the machine holds it")
			}
			r.clk.Advance(10 * time.Minute)
			if _, ok := reportOf(t, r.n, relay); ok {
				t.Error("a relay that does not desync has a report once the surface has caught up")
			}
		})
		t.Run("a desyncing relay's rows are what its own copy shows, though its belief has moved on", func(t *testing.T) {
			r := modelServed(t, staleRig(t, m, staleLife, staleRule))
			was := servedLiteral(t, r, machines.QryAccel(1), "/SerialNumber")
			wantSet(t, r.n, "stale", "10m")
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"accel1","serial":"`+staleSerie+`"}`)
			shown := strings.Trim(was, `"`)
			if _, ok := rowShowing(desyncRows(t, r.n, relay), shown, staleSerie); !ok {
				t.Errorf("the relay lists %+v, want the serial it shows from its copy by stale", desyncRows(t, r.n, relay))
			}
			if _, ok := rowShowing(desyncRows(t, r.n, "bmc"), shown, staleSerie); ok {
				t.Error("the BMC lists the serial its relay shows")
			}
		})
	})
}
