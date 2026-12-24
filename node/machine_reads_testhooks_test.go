// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

func adminRead[T any](t *testing.T, n *Node, path string) T {
	t.Helper()
	var out T
	testkit.Must(t, json.Unmarshal([]byte(adminOf(t, n, "GET", "/admin/v1/"+path)), &out))
	return out
}

func machineHolds(t *testing.T, n *Node) (operator.MachineState, map[string]string) {
	t.Helper()
	s, held := adminRead[operator.MachineState](t, n, "machine"), map[string]string{}
	for _, v := range s.State {
		if v.Value != nil {
			held[v.Key] = *v.Value
		}
	}
	return s, held
}

func TestMachineReads(t *testing.T) {
	t.Parallel()
	t.Run("the state read, with the changes since taken over it, is the state read again", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, held := machineHolds(t, n)
		if held["host.power"] != "on" || was.Seq != n.Machine().View().Seq() {
			t.Fatalf("the state is at %d with host.power %q, want %d and on", was.Seq, held["host.power"],
				n.Machine().View().Seq())
		}
		adminWant(t, n, 204, "POST", "/admin/v1/machine/ac-loss", feedA)
		got := adminRead[operator.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq))
		if !got.Whole || got.Life != was.Life || len(got.Changes) == 0 || got.Changes[0].Seq != was.Seq+1 {
			t.Fatalf("the changes are %+v, want them whole, of life %d, from %d", got, was.Life, was.Seq+1)
		}
		for _, c := range got.Changes {
			if delete(held, c.Key); !c.Gone && c.Value != nil {
				held[c.Key] = *c.Value
			}
		}
		now, want := machineHolds(t, n)
		if got.Seq != now.Seq || held["host.power"] != "off" || fmt.Sprint(held) != fmt.Sprint(want) {
			t.Errorf("the changes to %d give %v, want at %d %v", got.Seq, held, now.Seq, want)
		}
		if rest := adminRead[operator.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", now.Seq)); !rest.Whole ||
			rest.Seq != now.Seq || len(rest.Changes) != 0 {
			t.Errorf("the changes since the last are %+v, want none, whole, at %d", rest, now.Seq)
		}
	})
	t.Run("more changes than one read answers are read on from where it ends", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		for range 2000 {
			n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Feed{Feed: "feed-a"}})
			n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Feed{Feed: "feed-a", On: true}})
		}
		last, read := n.Machine().View().Seq(), was.Seq
		if last-read <= operator.MaxChanges {
			t.Fatalf("the acts made %d changes, want more than one read answers", last-read)
		}
		for reads := 0; read < last; reads++ {
			got := adminRead[operator.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", read))
			if want := min(last-read, operator.MaxChanges); !got.Whole || uint64(len(got.Changes)) != want ||
				got.Changes[0].Seq != read+1 || got.Seq != read+want {
				t.Fatalf("read %d after %d of %d: %d changes to %d, whole %t; want the next %d", reads, read, last,
					len(got.Changes), got.Seq, got.Whole, want)
			}
			read = got.Seq
		}
	})
	t.Run("changes the machine no longer keeps are not whole", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		for range 1<<11 + 1 {
			for _, health := range []string{machine.HealthCritical, machine.HealthOK} {
				n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Condition{Component: "bmc", Health: health}})
			}
		}
		got := adminRead[operator.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq))
		if got.Whole || got.Life != was.Life || len(got.Changes) == 0 || got.Changes[0].Seq <= was.Seq+1 ||
			got.Seq != got.Changes[len(got.Changes)-1].Seq {
			t.Errorf("the changes after %d are %d to %d of life %d, whole %t; want the kept ones of life %d, not whole",
				was.Seq, len(got.Changes), got.Seq, got.Life, got.Whole, was.Life)
		}
	})
	t.Run("changes past what the machine has are not whole", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		got := adminRead[operator.MachineChanges](t, n, "machine/changes?after=99999")
		if got.Whole || len(got.Changes) != 0 || got.Life != was.Life || got.Seq != 99999 {
			t.Errorf("the changes are %+v, want none, not whole, of life %d, at 99999", got, was.Life)
		}
	})
	t.Run("a move to another level is another life", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		adminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if now, _ := machineHolds(t, n); now.Life == was.Life {
			t.Errorf("the life is %d before the move and after it", now.Life)
		}
	})
	t.Run("a controller's clock is its own, and is read beside the node's", func(t *testing.T) {
		r, l := clocked(t)
		clocks := func() time.Time {
			t.Helper()
			got := adminRead[[]operator.ControllerClock](t, r.n, "controller/clocks")
			if len(got) != 1 || got[0].Controller != "bmc" {
				t.Fatalf("the clocks are %+v, want the bmc's", got)
			}
			return got[0].Now
		}
		if at := clocks(); !at.Equal(r.n.clk.Now()) {
			t.Errorf("a clock never set reads %v, want the node's %v", at, r.n.clk.Now())
		}
		l.ahead(r, time.Hour)
		if at := clocks(); at.Sub(r.n.clk.Now()).Round(time.Minute) != time.Hour {
			t.Errorf("a clock set an hour ahead reads %v, the node's %v", at, r.n.clk.Now())
		}
	})
}
