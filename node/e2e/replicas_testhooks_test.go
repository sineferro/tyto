// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
)

func TestNodeIsolation(t *testing.T) {
	t.Run("T-REPLAY-214", func(t *testing.T) { machines.Each(t, nil, nodeIsolation) })
}

// nodeIsolation serves m on three nodes: one whose view panics mid-request closes that request and restarts, losing its
// sessions, while the other two keep theirs, their requests in flight and their failure lists clear.
func nodeIsolation(t *testing.T, m *machines.M) {
	var panicking, holding atomic.Bool
	held, release := make(chan int, 2), make(chan struct{})
	faulting(t, func(node int, unit string) {
		switch {
		case unit != "redfish":
		case node == 2 && panicking.CompareAndSwap(true, false):
			panic("node 2's view, mid-request")
		case node != 2 && holding.Load():
			held <- node
			<-release
		}
	})
	table := m.Families(t)
	store, err := importedMachine(t, m, fixtures.CrawlDir, nil, table)
	if err != nil {
		t.Fatal(err)
	}
	rf, admin, stderr := launchedNodes(t, rig{Capture: store, Profiles: table,
		Accounts: []controller.Account{replayAccount}}, node.Replicas{Count: 3})
	system := m.System()
	var tokens, bodies [3]string
	for i, addr := range rf {
		tokens[i] = loginAt(t, addr, replayAccount)
		var status int
		if status, bodies[i] = getWith(t, addr, system, tokens[i]); status != 200 {
			t.Fatalf("node %d: GET %s = %d before the panic", i+1, system, status)
		}
	}

	// A request in flight on nodes 1 and 3 while node 2 panics.
	holding.Store(true)
	inFlight := map[int][2]any{}
	for _, i := range []int{0, 2} {
		c, br := sent(t, rf[i], system, tokens[i])
		inFlight[i] = [2]any{c, br}
	}
	for range 2 {
		select {
		case <-held:
		case <-time.After(failsafe):
			t.Fatal("the requests to nodes 1 and 3 never reached their controllers")
		}
	}
	holding.Store(false)

	panicking.Store(true)
	c, br := sent(t, rf[1], system, tokens[1])
	if status, closed := answerOrClose(t, c, br); status != 0 || !closed {
		t.Errorf("the request whose view panicked was answered %d, want the connection closed", status)
	}
	servingAgain(t, rf[1])
	if status, body := getWith(t, rf[1], system, tokens[1]); status == 200 {
		t.Errorf("node 2 still knows its session after the restart: %d %q, want it lost as after an AC restore",
			status, body)
	}
	if status, body := getWith(t, rf[1], system, loginAt(t, rf[1], replayAccount)); status != 200 ||
		body != bodies[1] {
		t.Errorf("node 2 after the restart serves %s as %d %q, want 200 and its own identity as before", system,
			status, body)
	}

	close(release)
	for _, i := range []int{0, 2} {
		status, body := readWhole(t, inFlight[i][0].(net.Conn), inFlight[i][1].(*bufio.Reader))
		if status != 200 || body != bodies[i] {
			t.Errorf("node %d's request in flight = %d %q, want 200 and the body served before", i+1, status, body)
		}
		if status, _ := getWith(t, rf[i], system, tokens[i]); status != 200 {
			t.Errorf("node %d's session after node 2's panic = %d, want it kept", i+1, status)
		}
	}

	f := failuresAt(t, admin[1])
	if len(f) != 1 || f[0].Kind != "panic" || f[0].Unit != "redfish" || f[0].Marker != "crash-1" ||
		!f[0].At.Equal(epoch) {
		t.Errorf("node 2 lists failures %+v, want the one panic in its view, crash-1, at %v", f, epoch)
	}
	for _, i := range []int{0, 2} {
		if f := failuresAt(t, admin[i]); f != nil {
			t.Errorf("node %d lists failures %+v, want none", i+1, f)
		}
	}
	if log := stderr.String(); !strings.Contains(log, "node 2: crash-1: a panic in its redfish") ||
		strings.Contains(log, "node 1:") || strings.Contains(log, "node 3:") || strings.Contains(log, "mid-request") {
		t.Errorf("the log %q, want node 2's crash marker alone, and nothing the panic held", log)
	}
}
