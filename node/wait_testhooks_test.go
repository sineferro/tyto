// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock/clocktest"
	"github.com/sineferro/roost/testing/testkit"

	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

const waitFor = 59 * time.Second // of no other timer

func TestChangesWaitEnds(t *testing.T) {
	// waiting serves a node that holds a call for the changes of its machine after those that it has.
	served := func(t *testing.T) (*Node, *clocktest.ByHand) {
		t.Helper()
		clk := clocktest.NewByHand(epoch)
		return servingOn(t, levelsRig(t), clk), clk
	}
	holding := func(t *testing.T, n *Node, clk *clocktest.ByHand) <-chan bodies.MachineChanges {
		t.Helper()
		path := fmt.Sprintf("/admin/v1/machine/changes?wait=59s&after=%d", n.Machine().View().Seq())
		got := make(chan bodies.MachineChanges, 1)
		go func() {
			var c bodies.MachineChanges
			code, body := adminSend(t, n, "GET", path, "")
			if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil {
				t.Errorf("the wait is answered %d %s", code, body)
			}
			got <- c
		}()
		clk.AwaitArms(t, waitFor, 1)
		return got
	}
	waiting := func(t *testing.T) (*Node, <-chan bodies.MachineChanges) {
		t.Helper()
		n, clk := served(t)
		return n, holding(t, n, clk)
	}
	to := func(t *testing.T, n *Node, bundle string) {
		t.Helper()
		adminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
	}
	// The new life numbers its changes as far as the one before did, so the numbers alone tell of none.
	t.Run("at a move to another level", func(t *testing.T) {
		n, clk := served(t)
		to(t, n, "b2")
		got := holding(t, n, clk)
		to(t, n, "b1")
		if c := <-got; c.Life != 2 || len(c.Changes) != 0 || !c.Whole {
			t.Errorf("it answers %+v, want life 2 and nothing else", c)
		}
	})
	t.Run("at a failure that ends no life", func(t *testing.T) {
		n, got := waiting(t)
		n.failedAs(operator.KindListen, "redfish")
		if c := <-got; c.Life != 0 || len(c.RunValidity.Failures) != 1 {
			t.Errorf("it answers %+v, want the failure", c)
		}
	})
	t.Run("at a new life that a wait from before it was asked in", func(t *testing.T) {
		n, clk := served(t)
		held := make(chan (<-chan bodies.MachineChanges), 1)
		faulting(t, func(_ int, unit string) {
			if unit == "restart" {
				held <- holding(t, n, clk)
			}
		})
		n.crashNow("admin")
		if c := <-<-held; c.Life != 1 {
			t.Errorf("it answers %+v, want life 1", c)
		}
	})
	t.Run("at a crash, which it tells", func(t *testing.T) {
		n, got := waiting(t)
		n.crashNow("admin")
		if c := <-got; len(c.RunValidity.Failures) != 1 || c.RunValidity.Failures[0].Unit != "admin" {
			t.Errorf("it answers %+v, want the failure", c)
		}
	})
	t.Run("at a restore that changes nothing", func(t *testing.T) {
		n, got := waiting(t)
		saved := adminOf(t, n, "GET", "/admin/v1/snapshot")
		adminWant(t, n, 204, "POST", "/admin/v1/restore", saved)
		if c := <-got; len(c.Changes) != 0 || !c.Whole {
			t.Errorf("it answers %+v, want nothing", c)
		}
	})
	t.Run("at a scheduled act that fails, which it tells", func(t *testing.T) {
		n, got := waiting(t)
		adminWant(t, n, 200, "POST", "/admin/v1/schedule/add",
			`{"after":"0s","act":"machine-ac-loss","body":{"feed":"none"}}`)
		if c := <-got; c.RunValidity.ScheduleFailed != 1 {
			t.Errorf("it answers %+v, want one failed entry", c)
		}
	})
}

// The node is served here, so that its end reaches the request as it does a client's.
func TestChangesWaitEndsWithTheNode(t *testing.T) {
	clk := clocktest.NewByHand(epoch)
	cfg := levelsRig(t)
	n, err := cfg.New(t, clk)
	testkit.Must(t, err)
	stop := nodetest.Serving(t, n)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		fmt.Sprintf("http://%s/admin/v1/machine/changes?wait=59s&after=%d", n.AdminAddr(), n.Machine().View().Seq()), nil)
	testkit.Must(t, err)
	req.Header.Set("Authorization", "Bearer "+cfg.AdminToken)
	answered := make(chan string, 1)
	go func() {
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			answered <- err.Error()
			return
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		answered <- fmt.Sprint(resp.StatusCode, err)
	}()
	clk.AwaitArms(t, waitFor, 1)
	stop()
	if got := <-answered; got != "200 <nil>" {
		t.Errorf("the wait ends with %s", got)
	}
}

// atOnce is what call gives, which must not wait: the timer that would end a wait is the test's own to take.
func atOnce[T any](t *testing.T, clk *clocktest.ByHand, call func() T) T {
	t.Helper()
	rung := make(chan struct{})
	go func() {
		clk.Ring(t, waitFor)
		close(rung)
	}()
	v := call()
	mine := clk.NewTimer(waitFor)
	select {
	case <-mine.C():
		<-rung
	case <-rung:
		mine.Stop()
		t.Error("the call was held")
	}
	return v
}

// What came between two calls ends the wait of the second at once, where that gives the mark of the first.
func TestChangesWaitMark(t *testing.T) {
	read := func(t *testing.T, n *Node, query string) (c bodies.MachineChanges) {
		t.Helper()
		code, body := adminSend(t, n, "GET", "/admin/v1/machine/changes?"+query, "")
		if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil {
			t.Fatalf("the changes are answered %d %s", code, body)
		}
		return c
	}
	served := func(t *testing.T) (*Node, *clocktest.ByHand) {
		t.Helper()
		clk := clocktest.NewByHand(epoch)
		cfg := levelsRig(t)
		cfg.Seed = []byte("one seed for every run")
		return servingOn(t, cfg, clk), clk
	}
	to := func(t *testing.T, n *Node, bundle string) {
		t.Helper()
		adminWant(t, n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
	}
	for _, c := range []struct {
		name   string
		before func(*testing.T, *Node)
		then   func(*testing.T, *Node, *clocktest.ByHand) (*Node, *clocktest.ByHand)
	}{
		{"a failure", nil, func(_ *testing.T, n *Node, clk *clocktest.ByHand) (*Node, *clocktest.ByHand) {
			n.failedAs(operator.KindListen, "redfish")
			return n, clk
		}},
		{"a scheduled act that failed", nil,
			func(t *testing.T, n *Node, clk *clocktest.ByHand) (*Node, *clocktest.ByHand) {
				adminWant(t, n, 200, "POST", "/admin/v1/schedule/add",
					`{"after":"0s","act":"machine-ac-loss","body":{"feed":"none"}}`)
				adminWant(t, n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
				return n, clk
			}},
		{"a new life", func(t *testing.T, n *Node) { to(t, n, "b2") },
			func(t *testing.T, n *Node, clk *clocktest.ByHand) (*Node, *clocktest.ByHand) {
				to(t, n, "b1")
				return n, clk
			}},
		{"another run of the program", nil, func(t *testing.T, _ *Node, _ *clocktest.ByHand) (*Node, *clocktest.ByHand) {
			return served(t)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, clk := served(t)
			if c.before != nil {
				c.before(t, n)
			}
			first := read(t, n, fmt.Sprintf("after=%d", n.Machine().View().Seq()))
			n, clk = c.then(t, n, clk)
			query := fmt.Sprintf("after=%d&wait=59s&mark=%s", n.Machine().View().Seq(), first.Mark)
			got := atOnce(t, clk, func() bodies.MachineChanges { return read(t, n, query) })
			if got.Mark == first.Mark || got.Mark == "" || len(got.Changes) != 0 {
				t.Errorf("it answers %+v, want nothing but another mark than %q", got, first.Mark)
			}
		})
	}
	t.Run("the mark of the last answer waits as none does", func(t *testing.T) {
		n, clk := served(t)
		n.failedAs(operator.KindListen, "redfish")
		first := read(t, n, fmt.Sprintf("after=%d", n.Machine().View().Seq()))
		query := fmt.Sprintf("after=%d&wait=59s&mark=%s", first.Seq, first.Mark)
		got := make(chan bodies.MachineChanges, 1)
		go func() { got <- read(t, n, query) }()
		clk.Ring(t, waitFor)
		if c := <-got; c.Mark != first.Mark {
			t.Errorf("the mark became %q from %q with nothing between", c.Mark, first.Mark)
		}
	})
}
