// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/node/nodetest"
)

func TestNodeAddresses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addr string
		i    int
		want string
		ok   bool
	}{
		{"127.0.0.1:8443", 1, "127.0.0.1:8443", true},
		{"127.0.0.1:8443", 3, "127.0.0.1:8445", true},
		{":8443", 2, ":8444", true},
		{"[::1]:9443", 2, "[::1]:9444", true},
		{"127.0.0.1:0", 5, "127.0.0.1:0", true},
		{"unix:/run/a.sock", 1, "unix:/run/a.sock", true},
		{"unix:/run/a.sock", 2, "unix:/run/a.sock.2", true},
		{"127.0.0.1:65535", 1, "127.0.0.1:65535", true},
		{"127.0.0.1:65535", 2, "", false},
		{"127.0.0.1:https", 2, "", false},
		{"no-port", 2, "", false},
	} {
		got, err := nth(c.addr, c.i)
		if got != c.want || (err == nil) != c.ok {
			t.Errorf("nth(%q, %d) = %q, %v; want %q, ok %v", c.addr, c.i, got, err, c.want, c.ok)
		}
	}
}

// Both relays of a replay answer from the capture, and neither is supervised: the node lists no relayed controller of a
// replay to reset or revive, the BMC alone.
func TestPairReplay(t *testing.T) {
	t.Parallel()
	m := pairOf(t)
	r := replayMachine(t, m, fixtures.CrawlDir)
	marks := marksOf(m.Families(t), r.store)
	for id, p := range map[answerer.ID]string{nearID: nearPath, farID: farPath} {
		got := r.Fetch(t, "GET", p)
		if got.Status != 200 {
			t.Errorf("GET %s = %d, want 200", p, got.Status)
		}
		answeredBy(t, marks, "GET "+p, got, id)
	}
	r.n.mu.Lock()
	listed := slices.Sorted(maps.Keys(r.n.life.controllers()))
	r.n.mu.Unlock()
	if !slices.Equal(listed, []string{"bmc"}) {
		t.Errorf("the replay lists the controllers %v, want the BMC alone", listed)
	}
}

// A panic in one relay halts its reports alone: those of the other relay refresh on.
func TestCrashHaltsItsOwnReports(t *testing.T) {
	t.Parallel()
	clk := clock.NewDriven(epoch)
	ok := func(text string) machine.Value { return machine.Value{Text: text, Validity: machine.Valid} }
	a, b := statekey.Quantity("near.q"), statekey.Quantity("far.q")
	mach := machinetest.New(clk, map[statekey.Key]machine.Value{a: ok("0"), b: ok("0")})
	reports := func(id, of string) *controller.Reports {
		rep, err := controller.NewReports(mach, clk, []controller.Entry{{ID: id, Of: of, Every: time.Second, Captured: epoch}})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	near := &relay{id: nearID, rep: reports("n", "near.q")}
	far := &relay{id: farID, rep: reports("f", "far.q")}
	n := &Node{clk: nodeclock.NewScaled(clk), life: &life{relays: map[answerer.ID]*relay{nearID: near, farID: far}}}
	near.n, far.n = n, n
	near.crashed(nil)
	for i := 1; i <= 3; i++ {
		clk.Advance(time.Second)
		mach.Publish(machine.Command{}, machine.Change{Key: a, Value: ok(fmt.Sprint(i))},
			machine.Change{Key: b, Value: ok(fmt.Sprint(i))})
	}
	clk.Advance(time.Second)
	if v, _, _ := near.rep.Read("n"); v.Text != "0" {
		t.Errorf("the crashed relay's entry reads %q, want it held at 0", v.Text)
	}
	if v, _, _ := far.rep.Read("f"); v.Text != "3" {
		t.Errorf("the other relay's entry reads %q, want it refreshed to 3", v.Text)
	}
	if far.down || !near.down {
		t.Errorf("down: near %v, far %v; want near alone", near.down, far.down)
	}
}

// A node bound alone under its number is that node to all that tells nodes apart, on the addresses it was given.
func TestFirstReplica(t *testing.T) {
	cfg := identified(t, machines.Named(t, "counted"))
	cfg.Seed = []byte("seed")
	bound := func(first, count int) *Node {
		t.Helper()
		nodes, err := cfg.Bind(t, Replicas{Count: count, First: first, Deployment: "lab", Deployed: true}, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			nodetest.Serving(t, n)
		}
		return nodes[count-1]
	}
	alone, among := bound(3, 1), bound(1, 3)
	if alone.index != 3 || among.index != 3 || alone.att.Node != 3 || !slices.Equal(alone.lifeSeed(1), among.lifeSeed(1)) {
		t.Errorf("the third node alone is numbered %d and attests as %d; want 3, and the draws that it has among three",
			alone.index, alone.att.Node)
	}
}
