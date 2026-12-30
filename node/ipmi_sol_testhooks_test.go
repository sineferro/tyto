// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/node/nodetest"
)

// A life that ended sends nothing more and waits for nothing, whether its context or its door says so.
func TestIPMISerialLeft(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "levels", append(nodetest.WithAccounts("levels"), machines.Replace(
		"platforms/levels/controllers/bmc/L1.yaml", "stated:", "ipmi: {sol: {}}\nstated:"))...))
	c := lanOf(t, r)
	c.Activates("as opened", c.As(replayAccount, rmcp.PrivilegeAdministrator))
	l := r.n.lifeNow()
	left := func(what string, ctx context.Context) {
		t.Helper()
		if !l.ipmi.engine.Streaming().IsValid() {
			t.Fatalf("%s: no console is active, so that nothing is told", what)
		}
		if next, on, served := r.n.stream(ctx, l); served || !next.IsZero() || on[1] != nil || on[2] != nil {
			t.Errorf("%s: served: %v, with the next at %v", what, served, next)
		}
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	left("its context over", over)
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	hostWrites(t, r.n, "unseen")
	left("its door moved", t.Context())
}

// A stale console shows as much of what it had as the machine still keeps, from where that starts, and never what came after.
func TestIPMIStaleConsole(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", serialOf("")...))
	const kept, end = 64 << 10, 1000
	text := strings.Repeat("0123456", (end+kept)/7+1)
	at := 0
	writes := func(to int) {
		for ; at < to; at = min(at+3000, to) {
			hostWrites(t, r.n, text[at:min(at+3000, to)])
		}
	}
	writes(end)
	stale := console{r.n.model.m, "host"}.frozen()
	for _, c := range []struct {
		name            string
		wrote           int
		after, from, to uint64
	}{
		{"all that it had", end, 0, 0, end},
		{"what came after it left out", end + 500, 400, 400, end},
		{"and past its end", end + 500, end + 100, end, end},
		{"part of it dropped", kept + 600, 400, 600, end},
		{"all of it dropped, which is none that it can tell of", kept + end, 400, 400, 400},
	} {
		writes(c.wrote)
		b, from, more := stale.Output(c.after)
		if from != c.from || string(b) != text[c.from:c.to] || more != nil {
			t.Errorf("%s: %d characters from %d, want %d from %d", c.name, len(b), from, c.to-c.from, c.from)
		}
	}
}

// The status says what serial over LAN is served with, and whose that is.
func TestIPMISerialRows(t *testing.T) {
	t.Parallel()
	rows := func(n *Node) (out []string) {
		for _, s := range n.Validity().Source {
			if name, ok := strings.CutPrefix(s.Name, "IPMI SOL "); ok {
				out = append(out, fmt.Sprint(name, "=", s.Value, " ", s.From))
			}
		}
		return out
	}
	want := func(n *Node, what string, want ...string) {
		t.Helper()
		if got := rows(n); !slices.Equal(got, want) {
			t.Errorf("%s: the status has\n%q\nwant\n%q", what, got, want)
		}
	}
	want(modelServed(t, levelRig(t, "counted")).n, "stated", "computer=host manual", "bit rate=115200 manual",
		"enabled=true manual", "level=operator manual", "accumulate interval=50ms manual", "send threshold=96 manual",
		"retries=3 manual", "retry interval=200ms manual")
	none := modelServed(t, levelRig(t, "surface")).n
	want(none, "none served")
	r := modelServed(t, levelRig(t, "surface", serialOf("level: operator")...))
	defaults := []string{"computer=host provisional", "bit rate=not told provisional", "enabled=true provisional",
		"level=operator manual", "accumulate interval=100ms provisional", "send threshold=1 provisional",
		"retries=7 provisional", "retry interval=100ms provisional"}
	want(r.n, "by default", defaults...)
	before := r.n.Validity().Source
	after := slices.Clone(before)
	r.n.model.solNow(after, none.current())
	if !reflect.DeepEqual(after, before) {
		t.Error("a controller that serves none changes the rows")
	}
	snap := snapshotOf(t, r.n)
	l := lanOf(t, r)
	s := l.As(replayAccount, rmcp.PrivilegeAdministrator)
	l.Answers("the retries", s, 0, ipmitable.NetFnTransport, setSerial, 1, 4, 2, 10)
	changed := slices.Clone(defaults)
	changed[6] = "retries=2 client"
	want(r.n, "set by a client", changed...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	bmcBooted(t, r.n)
	want(r.n, "after a reset of the controller", changed...)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	want(r.n, "restored", defaults...)
}
