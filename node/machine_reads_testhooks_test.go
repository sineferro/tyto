// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

func adminRead[T any](t *testing.T, n *Node, path string) T {
	t.Helper()
	var out T
	testkit.Must(t, json.Unmarshal([]byte(adminOf(t, n, "GET", "/admin/v1/"+path)), &out))
	return out
}

func TestMachineReads(t *testing.T) {
	t.Parallel()
	boots := []machine.Boot{{Computer: "host", Target: "Pxe", Continuous: true}, {Computer: "host"}} // each of several changes
	t.Run("the state read, with the changes since taken over it, is the state read again", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, held := machineHolds(t, n)
		if held["host.power"] != "on" || was.Seq != n.Machine().View().Seq() {
			t.Fatalf("the state is at %d with host.power %q, want %d and on", was.Seq, held["host.power"],
				n.Machine().View().Seq())
		}
		adminWant(t, n, 204, "POST", "/admin/v1/machine/ac-loss", feedA)
		got := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq))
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
		if rest := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", now.Seq)); !rest.Whole ||
			rest.Seq != now.Seq || len(rest.Changes) != 0 {
			t.Errorf("the changes since the last are %+v, want none, whole, at %d", rest, now.Seq)
		}
	})
	t.Run("more changes than one read answers are read on from where it ends, at an instant's end", func(t *testing.T) {
		r := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r
		was, _ := machineHolds(t, r.n)
		for i := range 4000 {
			r.clk.Advance(time.Millisecond)
			r.n.Machine().Do(machine.Command{From: byOperator(), Act: boots[i%2]})
		}
		last, read, pages := r.n.Machine().View().Seq(), was.Seq, 0
		var at time.Time
		for more := true; more; pages++ {
			got := adminRead[bodies.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", read))
			if !got.Whole || len(got.Changes) == 0 || len(got.Changes) > nodeapi.MaxChanges ||
				got.Changes[0].Seq != read+1 || got.Changes[0].At.Equal(at) {
				t.Fatalf("page %d after %d: %d changes, whole %t; want the next instants", pages, read, len(got.Changes),
					got.Whole)
			}
			more, read, at = got.More, got.Seq, got.Changes[len(got.Changes)-1].At
		}
		if pages < 2 || read != last {
			t.Errorf("%d pages lead to %d, want several, to %d", pages, read, last)
		}
	})
	t.Run("an instant of too many changes is read as the state", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		for i := range 4000 {
			n.Machine().Do(machine.Command{From: byOperator(), Act: boots[i%2]})
		}
		got := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq))
		if got.Whole || !got.More || len(got.Changes) != 0 || got.Seq != was.Seq {
			t.Fatalf("%d changes to %d, whole %t, more %t; want none, not whole, to %d, and more", len(got.Changes), got.Seq,
				got.Whole, got.More, was.Seq)
		}
		now, _ := machineHolds(t, n)
		on := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", now.Seq))
		if !on.Whole || on.More {
			t.Errorf("the changes after the state are %+v, want them whole, and no more", on)
		}
	})
	t.Run("changes the machine no longer keeps are not whole", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		for range 1<<11 + 1 {
			for _, health := range []string{statekey.HealthCritical, statekey.HealthOK} {
				n.Machine().Do(machine.Command{From: byOperator(), Act: machine.Condition{Component: "bmc", Health: health}})
			}
		}
		got := adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq))
		if got.Whole || got.Life != was.Life || len(got.Changes) == 0 || got.Changes[0].Seq <= was.Seq+1 ||
			got.Seq != got.Changes[len(got.Changes)-1].Seq {
			t.Errorf("the changes after %d are %d to %d of life %d, whole %t; want the kept ones of life %d, not whole",
				was.Seq, len(got.Changes), got.Seq, got.Life, got.Whole, was.Life)
		}
	})
	t.Run("changes past what the machine has are not whole", func(t *testing.T) {
		n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
		was, _ := machineHolds(t, n)
		got := adminRead[bodies.MachineChanges](t, n, "machine/changes?after=99999")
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
			got := adminRead[[]nodeapi.ControllerClock](t, r.n, "controller/clocks")
			if len(got) != 1 || got[0].Controller != "bmc" {
				t.Fatalf("the clocks are %+v, want the bmc's", got)
			}
			return got[0].Now
		}
		if at := clocks(); !at.Equal(r.n.clk.Now()) {
			t.Errorf("a clock never set reads %v, want the node's %v", at, r.n.clk.Now())
		}
		l.Ahead(r.n, time.Hour)
		if at := clocks(); at.Sub(r.n.clk.Now()).Round(time.Minute) != time.Hour {
			t.Errorf("a clock set an hour ahead reads %v, the node's %v", at, r.n.clk.Now())
		}
	})
	t.Run("a controller that is out, by itself or with its board, has no clock and says so", func(t *testing.T) {
		n := modelServed(t, levelRig(t, "relay")).n
		is := func(what string, out ...string) {
			t.Helper()
			got := adminRead[[]nodeapi.ControllerClock](t, n, "controller/clocks")
			if len(got) != 2 || got[0].Controller != "bmc" || got[1].Controller != "satellite" {
				t.Fatalf("%s: the clocks are %+v, want those of the two controllers", what, got)
			}
			for _, c := range got {
				gone := slices.Contains(out, c.Controller)
				if c.Now.IsZero() != gone || (c.Reason == "absent") != gone || !gone && c.Reason != "" {
					t.Errorf("%s: the clock of %s is %+v", what, c.Controller, c)
				}
			}
		}
		is("in")
		adminWant(t, n, 204, "POST", removeAt, theBMC)
		is("the BMC out", "bmc")
		adminWant(t, n, 204, "POST", removeAt, `{"component":"board"}`)
		is("the board out too", "bmc", "satellite")
		adminWant(t, n, 204, "POST", reseatAt, theBMC)
		adminWant(t, n, 204, "POST", reseatAt, `{"component":"board"}`)
		is("back in")
	})
	t.Run("every instant of every read is in UTC, whatever the zone of the host", func(t *testing.T) {
		zone := time.FixedZone("", 5*3600)
		r := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch.In(zone)).r
		r.Fetch(t, "GET", "/redfish/v1", "")
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-loss", feedA)
		adminWant(t, r.n, 200, "POST", "/admin/v1/protocol/faults/add", `{"kind":"reset"}`)
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
			`{"at":"`+epoch.Add(time.Hour).In(zone).Format(time.RFC3339)+`","act":"clock-scale","body":{"scale":1}}`)
		offset := regexp.MustCompile(`T\d\d:\d\d:\d\d(\.\d+)?[+-]\d\d:\d\d"`)
		for _, path := range []string{"clock", "requests", "protocol/faults", "schedule", "machine", "machine/changes?after=0",
			"machine/structure", "controller/clocks", "snapshot", "status"} {
			got := adminOf(t, r.n, "GET", "/admin/v1/"+path)
			if at := offset.FindString(got); at != "" || !strings.Contains(got, `Z"`) {
				t.Errorf("%s gives the instant %q, or none in UTC", path, at)
			}
		}
	})
}
