// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// desyncEdited is m's first bundle modelled on its platform tree with from replaced by to in controller's set.
func desyncEdited(t *testing.T, m *machines.M, controller, from, to string) rig {
	t.Helper()
	cfg := modelledCfg(t, m, m.Bundles(t)[0])
	cfg.roost = m.EditedRoost(t, func(tree string) {
		at := filepath.Join(tree, "controllers", controller, "L1.yaml")
		b, err := os.ReadFile(at)
		testkit.Must(t, err)
		edited := strings.Replace(string(b), from, to, 1)
		if edited == string(b) {
			t.Fatal("the edit did not apply")
		}
		testkit.Must(t, os.WriteFile(at, []byte(edited), 0o600))
	})
	return cfg
}

// halfDropped is m with the BMC's boot-order writes dropped by a draw of one in two.
func halfDropped(t *testing.T, m *machines.M) rig {
	t.Helper()
	return desyncEdited(t, m, "bmc", "{effect: boot-order, outcome: deferred, until: dc-cycle}",
		"{effect: boot-order, outcome: dropped, pattern: {probability: 0.5}}")
}

// drops writes the two orders in turn 24 times and marks each write the node dropped d, and each it took a dot.
func drops(t *testing.T, r *replay, m *machines.M) string {
	t.Helper()
	held, other := swapped(t, r, m)
	var dropped strings.Builder
	for i := range 24 {
		want := other
		if i%2 == 1 {
			want = held
		}
		reordered(t, r, m, want)
		if orderOf(t, r, m) == want {
			dropped.WriteByte('.')
		} else {
			dropped.WriteByte('d')
		}
	}
	return dropped.String()
}

// bootOf is how long m's controller c boots, as its platform states it or by default.
func bootOf(t *testing.T, m *machines.M, c answerer.ID) time.Duration {
	t.Helper()
	return generate.BootTime(&m.PlatformAt(t, m.Bundles(t)[0]).Hardware, string(c))
}

// desyncOf is the desync block of the node's status, none where status has no such member.
func desyncOf(t *testing.T, n *node.Node) []belief.Report {
	t.Helper()
	code, b := adminGet(t, n, "/admin/v1/status", adminSecret)
	var got struct {
		Desync *struct {
			Controllers []belief.Report `json:"controllers"`
		} `json:"desync"`
	}
	if err := json.Unmarshal(b, &got); code != 200 || err != nil {
		t.Fatalf("status = %d %q (%v), want 200 and a JSON body", code, b, err)
	}
	if got.Desync == nil {
		return nil
	}
	if len(got.Desync.Controllers) == 0 {
		t.Fatal("status holds a desync block of no controller")
	}
	return got.Desync.Controllers
}

// armDesync arms effect of the BMC through the operator API and returns the status it answered.
func armDesync(t *testing.T, r *replay, effect string, extra ...string) int {
	t.Helper()
	body := `{"controller":"bmc","effect":"` + effect + `"` + strings.Join(extra, "") + `}`
	code, answer := adminSend(t, r.n, "POST", "/admin/v1/desync/arm", body)
	if code == 200 {
		var id struct{ ID int }
		if json.Unmarshal([]byte(answer), &id) != nil || id.ID == 0 {
			t.Fatalf("arm answered %s, want an id", answer)
		}
	}
	return code
}

// orderOf is the boot order the node serves for m's system.
func orderOf(t *testing.T, r *replay, m *machines.M) string {
	t.Helper()
	return servedLiteral(t, r, m.System(), "/Boot/BootOrder")
}

// reordered asks the node, as a client, for the boot order given as a JSON list.
func reordered(t *testing.T, r *replay, m *machines.M, order string) {
	t.Helper()
	if got := r.fetch(t, "PATCH", m.System(), `{"Boot":{"BootOrder":`+order+`}}`); got.Status/100 != 2 {
		t.Fatalf("PATCH of the boot order = %d %s", got.Status, got.Body)
	}
}

// powerCycled is a power cycle a client asks of m's system.
func powerCycled(t *testing.T, r *replay, m *machines.M) {
	t.Helper()
	if got := r.fetch(t, "POST", m.System()+"/Actions/ComputerSystem.Reset", `{"ResetType":"PowerCycle"}`); got.Status/100 != 2 {
		t.Fatalf("PowerCycle = %d %s", got.Status, got.Body)
	}
	r.clk.Advance(time.Minute)
}

// swapped is an order that is not the one the machine holds, of the same two options.
func swapped(t *testing.T, r *replay, m *machines.M) (held, other string) {
	t.Helper()
	held = orderOf(t, r, m)
	var order []string
	if err := json.Unmarshal([]byte(held), &order); err != nil || len(order) != 2 {
		t.Fatalf("the boot order %s, want two options", held)
	}
	slices.Reverse(order)
	b, _ := json.Marshal(order)
	return held, string(b)
}

func TestDesyncNode(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-379", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			held, other := swapped(t, r, m)
			if code := armDesync(t, r, "boot-order"); code != 200 {
				t.Fatalf("arm = %d", code)
			}
			reordered(t, r, m, other)
			if got := orderOf(t, r, m); got != held {
				t.Fatalf("the controller shows %s after a deferred write, want the held %s", got, held)
			}
			if rep := desyncOf(t, r.n); len(rep) != 1 || len(rep[0].Deferred) != 1 || rep[0].Deferred[0].Until != "dc-cycle" {
				t.Fatalf("status %+v, want one write deferred until a DC cycle", rep)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`); code != 204 {
				t.Fatalf("reset = %d", code)
			}
			r.clk.Advance(bootOf(t, m, answerer.BMC))
			if rep := desyncOf(t, r.n); len(rep[0].Deferred) != 1 {
				t.Fatalf("after the controller's reset status %+v, want the deferred write kept", rep)
			}
			powerCycled(t, r, m)
			if got := orderOf(t, r, m); got != other {
				t.Errorf("after the cycle the controller shows %s, want the written %s", got, other)
			}
			if rep := desyncOf(t, r.n); len(rep[0].Deferred) != 0 {
				t.Errorf("after the cycle status %+v, want nothing deferred", rep)
			}
			reordered(t, r, m, held)
			powerCycled(t, r, m)
			if got := orderOf(t, r, m); got != held {
				t.Errorf("a second cycle left %s, want the later write %s: a landed write must not land again", got, held)
			}
		})
	})

	t.Run("T-MODEL-384", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			r := modelServed(t, desyncEdited(t, m, "bmc", "until: dc-cycle}", "until: dc-cycle, reports: asked}"))
			held, other := swapped(t, r, m)
			reordered(t, r, m, held) // the machine holds nothing of the order until it is written
			if code := armDesync(t, r, "boot-order"); code != 200 {
				t.Fatalf("arm = %d", code)
			}
			reordered(t, r, m, other)
			if got := orderOf(t, r, m); got != other {
				t.Fatalf("the controller shows %s, want the order asked", got)
			}
			const pinned = `["pinned"]`
			if code := pinAt(t, r.n, "set", pinJSON("bmc", m.System(), "/Boot/BootOrder", "", "", pinned)); code != 204 {
				t.Fatalf("pin = %d", code)
			}
			if got := orderOf(t, r, m); got != pinned {
				t.Errorf("the controller shows %s over a pin, want the pin", got)
			}
			rep := desyncOf(t, r.n)
			if len(rep) != 1 || len(rep[0].Differs) != 1 || rep[0].Differs[0].Belief == nil || rep[0].Differs[0].Truth == nil ||
				strings.ReplaceAll(*rep[0].Differs[0].Belief, " ", "") != strings.ReplaceAll(other, " ", "") ||
				strings.ReplaceAll(*rep[0].Differs[0].Truth, " ", "") != strings.ReplaceAll(held, " ", "") {
				t.Errorf("status %+v, want the belief %s against the truth %s, not the pin", rep, other, held)
			}
			if code := pinAt(t, r.n, "clear", pinJSON("bmc", m.System(), "/Boot/BootOrder", "", "", "")); code != 204 {
				t.Fatalf("clear = %d", code)
			}
			if got := orderOf(t, r, m); got != other {
				t.Errorf("with the pin cleared the controller shows %s, want the belief %s", got, other)
			}
		})
	})

	t.Run("T-MODEL-386", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			rep := desyncOf(t, r.n)
			if m.Has("desync") {
				if len(rep) != 1 || rep[0].Controller != "bmc" || len(rep[0].Armed) != 0 || len(rep[0].Deferred) != 0 {
					t.Errorf("status %+v, want the BMC's block with nothing armed", rep)
				}
				return
			}
			if rep != nil && !m.Has("surface-life") || m.Has("surface-life") && (len(rep) != 1 || len(rep[0].Differs) != 0) {
				t.Errorf("status %+v, want no desync member of a set that cannot desync, bar an empty block of a surface's", rep)
			}
			if code := armDesync(t, r, "boot-order"); code != 409 {
				t.Errorf("arm of a controller that cannot desync = %d, want 409", code)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/desync/clear", `{"all":true}`); code != 204 {
				t.Errorf("clear of nothing = %d, want 204", code)
			}
		})
	})

	t.Run("arming is refused for what the node cannot arm", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			for _, c := range []struct {
				body string
				want int
			}{
				{`{"controller":"nobody","effect":"boot-order"}`, 400},
				{`{"controller":"bmc","effect":"media"}`, 400},
				{`{"controller":"bmc","effect":"boot-order","count":-1}`, 400},
				{`{"controller":"bmc","effect":"boot-order"}`, 200},
			} {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/desync/arm", c.body); code != c.want {
					t.Errorf("arm %s = %d, want %d", c.body, code, c.want)
				}
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/desync/clear", `{"id":99999}`); code != 400 {
				t.Errorf("clear of an id nobody armed = %d, want 400", code)
			}
		})
	})

	t.Run("an absent count arms one attempt, and a count of nought all of them", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			held, other := swapped(t, r, m)
			armDesync(t, r, "boot-order")
			reordered(t, r, m, other)
			reordered(t, r, m, held)
			rep := desyncOf(t, r.n)
			if len(rep[0].Armed) != 1 || rep[0].Armed[0].Applied != 1 || rep[0].Armed[0].Count != 1 || len(rep[0].Deferred) != 0 {
				t.Errorf("status %+v, want the one attempt used, and the second taken and superseding it", rep)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/desync/clear", `{"all":true}`); code != 204 {
				t.Fatalf("clear = %d", code)
			}
			armDesync(t, r, "boot-order", `,"count":0`)
			for range 3 {
				reordered(t, r, m, other)
			}
			if rep := desyncOf(t, r.n); rep[0].Armed[0].Applied != 3 || rep[0].Armed[0].Count != 0 {
				t.Errorf("status %+v, want all three attempts used under no limit", rep)
			}
		})
	})

	t.Run("a restore of a snapshot that holds no desync drops what the controller held out of step", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			held, other := swapped(t, r, m)
			snap := snapshotOf(t, r.n)
			armDesync(t, r, "boot-order")
			reordered(t, r, m, other)
			armDesync(t, r, "boot-order")
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			rep := desyncOf(t, r.n)
			if len(rep[0].Armed) != 0 || len(rep[0].Deferred) != 0 {
				t.Errorf("after a restore status %+v, want nothing armed or deferred", rep)
			}
			powerCycled(t, r, m)
			if got := orderOf(t, r, m); got != held {
				t.Errorf("after a restore and a cycle the controller shows %s, want %s: the deferred write must be gone", got,
					held)
			}
			if strings.Contains(snap, "desync") {
				t.Error("a snapshot of a node with nothing armed names desync")
			}
		})
	})

	t.Run("a node's seed repeats its draws, and status reports it, a drawn one included", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
			var reported string
			run := func(seed string) string {
				cfg := halfDropped(t, m)
				cfg.Seed = []byte(seed)
				r := modelServed(t, cfg)
				reported = reportedSeed(t, r.n)
				return drops(t, r, m)
			}
			a, b, c := run("one"), run("one"), run("two")
			if a != b {
				t.Errorf("one seed gave %s and %s, want it to repeat", a, b)
			}
			if a == c || !strings.Contains(a, "d") {
				t.Errorf("seeds one and two gave %s and %s, want a draw that depends on the seed", a, c)
			}
			reps := replicasOf(t, halfDropped(t, m), "desync")
			if x, y := drops(t, reps[0], m), drops(t, reps[1], m); x == y {
				t.Errorf("two replicas of one seed gave %s and %s, want each node its own draws", x, y)
			}
			if reported != hex.EncodeToString([]byte("two")) {
				t.Errorf("status reports the seed %q, want the one given", reported)
			}
			drawn := run("")
			again, err := hex.DecodeString(reported)
			if err != nil || len(again) == 0 {
				t.Fatalf("status reports the drawn seed %q, want it in hex", reported)
			}
			if got := run(string(again)); got != drawn {
				t.Errorf("the reported seed gave %s, the run that drew it %s; want it to repeat", got, drawn)
			}
		})
	})
}

// reportedSeed is the seed the node's status reports.
func reportedSeed(t *testing.T, n *node.Node) string {
	t.Helper()
	code, b := adminGet(t, n, "/admin/v1/status", adminSecret)
	var got struct {
		Seed string `json:"seed"`
	}
	if err := json.Unmarshal(b, &got); code != 200 || err != nil {
		t.Fatalf("status = %d %q (%v), want 200 and a JSON body", code, b, err)
	}
	return got.Seed
}

// A snapshot holds what each controller holds out of step, and a restore puts it back with the machine, whole or not
// at all.
func TestDesyncSnapshot(t *testing.T) {
	machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
		r := firstModelled(t, m)
		held, other := swapped(t, r, m)
		armDesync(t, r, "boot-order")
		reordered(t, r, m, other)
		snap := snapshotOf(t, r.n)
		if !strings.Contains(snap, `"desync"`) {
			t.Fatalf("a snapshot of a node holding a deferred write names no desync: %s", snap)
		}
		want := desyncOf(t, r.n)
		powerCycled(t, r, m)
		if got := orderOf(t, r, m); got != other {
			t.Fatalf("the cycle left %s, want the deferred write landed", got)
		}
		t.Run("a restore puts it back", func(t *testing.T) {
			if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			// The restore is a minute after the save, and moves what it puts back by as much.
			want[0].Deferred[0].At = want[0].Deferred[0].At.Add(time.Minute)
			if got := desyncOf(t, r.n); !reflect.DeepEqual(got, want) {
				t.Errorf("after the restore status %+v, want %+v", got, want)
			}
			if got := orderOf(t, r, m); got != held {
				t.Errorf("after the restore the controller shows %s, want the held %s", got, held)
			}
			powerCycled(t, r, m)
			if got := orderOf(t, r, m); got != other {
				t.Errorf("after the restore and a cycle the controller shows %s, want the restored write landed", got)
			}
			if code := armDesync(t, r, "boot-order"); code != 200 {
				t.Fatalf("arm = %d", code)
			}
			if rep := desyncOf(t, r.n); rep[0].Armed[len(rep[0].Armed)-1].ID <= want[0].Armed[0].ID {
				t.Errorf("armed %+v, want a new id past the restored ones", rep[0].Armed)
			}
		})
		t.Run("a restore on another node hands out ids past the restored ones", func(t *testing.T) {
			fresh := firstModelled(t, m)
			if code, body := adminSend(t, fresh.n, "POST", "/admin/v1/restore", snap); code != 204 {
				t.Fatalf("restore = %d %s", code, body)
			}
			if code := armDesync(t, fresh, "boot-order"); code != 200 {
				t.Fatalf("arm = %d", code)
			}
			rep := desyncOf(t, fresh.n)
			if last := rep[0].Armed[len(rep[0].Armed)-1].ID; last <= want[0].Deferred[0].ID {
				t.Errorf("a new entry took id %d, want one past the restored %d", last, want[0].Deferred[0].ID)
			}
		})
		t.Run("a restore refused leaves the node as it was", func(t *testing.T) {
			before := desyncOf(t, r.n)
			bad := strings.Replace(snap, `"until":"dc-cycle"`, `"until":"host-reset"`, 1)
			if bad == snap {
				t.Fatal("the edit did not apply")
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", bad); code != 400 {
				t.Errorf("restore of a deferred effect the rules do not hold = %d, want 400", code)
			}
			if got := desyncOf(t, r.n); !reflect.DeepEqual(got, before) {
				t.Errorf("after a refused restore status %+v, want %+v", got, before)
			}
		})
	})
}

// believeOff restores r's own snapshot with controller believing its computer off, as only a restore can make a
// controller with no write of its own believe it.
func believeOff(t *testing.T, r *replay, controller string) {
	t.Helper()
	snap := strings.TrimSuffix(strings.TrimSpace(snapshotOf(t, r.n)), "}")
	believed := `,"desync":{"` + controller + `":{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":0,"overflow":0,` +
		`"armed":[],"deferred":[],"overlay":[{"key":"host.power","text":"off","validity":"valid","gone":false,` +
		`"entry":0,"cause":{"id":0,"effect":"boot-order","outcome":"dropped","by":"pattern",` +
		`"at":"2026-03-04T05:06:07Z"}}],"refused":[]}}}`
	if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap+believed); code != 204 {
		t.Fatalf("restore = %d %s", code, body)
	}
}

// A relayed controller answers on what it believes, never on what the BMC that relays it believes.
func TestDesyncRelayed(t *testing.T) {
	t.Parallel()
	const board = "/redfish/v1/Systems/Board_0"
	const rule = "capabilities:\n  desync: {effects: [{effect: boot-order, outcome: dropped, reports: asked}]}\n"
	machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
		t.Run("a relayed controller that desyncs", func(t *testing.T) {
			r := modelServed(t, desyncEdited(t, m, "satellite", "capabilities:\n", rule))
			if rep := desyncOf(t, r.n); len(rep) != 1 || rep[0].Controller != "satellite" {
				t.Fatalf("status %+v, want the satellite's block alone", rep)
			}
			believeOff(t, r, "satellite")
			if got := servedLiteral(t, r, board, "/PowerState"); got != `"Off"` {
				t.Errorf("the satellite renders %s, want the Off it believes", got)
			}
			if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"On"` {
				t.Errorf("the BMC renders %s, want the truth", got)
			}
			if rep := desyncOf(t, r.n); len(rep[0].Differs) != 1 {
				t.Errorf("status %+v, want the satellite's belief listed against the truth", rep)
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/desync/arm",
				`{"controller":"satellite","effect":"boot-order"}`); code != 200 {
				t.Errorf("arm of the satellite = %d", code)
			}
		})
		t.Run("a relayed controller under a BMC that desyncs", func(t *testing.T) {
			r := modelServed(t, desyncEdited(t, m, "bmc", "capabilities:\n", rule))
			believeOff(t, r, "bmc")
			if got := servedLiteral(t, r, m.System(), "/PowerState"); got != `"Off"` {
				t.Errorf("the BMC renders %s, want the Off it believes", got)
			}
			if got := servedLiteral(t, r, board, "/PowerState"); got != `"On"` {
				t.Errorf("the satellite renders %s, want the truth, not the BMC's belief", got)
			}
		})
	})
}

// A node whose controller can desync, written to and never armed, saves what the node that cannot saves.
func TestDesyncNeverArmedSnapshot(t *testing.T) {
	t.Parallel()
	machines.Each(t, []string{machines.Platform, "desync"}, func(t *testing.T, m *machines.M) {
		saved := func(cfg rig) string {
			r := modelServed(t, cfg)
			_, other := swapped(t, r, m)
			reordered(t, r, m, other)
			return snapshotOf(t, r.n)
		}
		can := saved(modelledCfg(t, m, m.Bundles(t)[0]))
		cannot := saved(desyncEdited(t, m, "bmc", "  desync:\n    effects:\n"+
			"      - {effect: boot-order, outcome: deferred, until: dc-cycle}\n"+
			"      - {effect: power-on, outcome: dropped}\n", ""))
		if can != cannot {
			t.Errorf("the node that can desync saved\n%s\nthe node that cannot\n%s", can, cannot)
		}
	})
}
