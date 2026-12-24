// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

var bmcSource = machine.Source{Kind: machine.Controller, ID: "bmc"}

// awaitFailures returns the failures of n once it lists want of them.
func awaitFailures(t *testing.T, n *Node, want int) []operator.Failure {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for {
		if f := n.Validity().Failures; len(f) >= want {
			return f
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node lists %d failures, not %d", len(n.Validity().Failures), want)
		}
		runtime.Gosched()
	}
}

// awaitLog returns once the log holds text. Nothing announces what the node writes to it, so this gives up the processor
// until it does.
func awaitLog(t *testing.T, log *guardedBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(failsafe)
	for !strings.Contains(log.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("the log never held %q: %q", text, log.String())
		}
		runtime.Gosched()
	}
}

func byOperator() machine.Source { return machine.Source{Kind: machine.Operator} }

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

// nodeCrashed crashes the node of r once, and returns when it serves again.
func nodeCrashed(t *testing.T, r *replay) {
	t.Helper()
	panicsOnce(t, 1, "redfish")
	addr := r.n.RedfishAddr().String()
	tried(t, addr, "/redfish/v1")
	servingAgain(t, addr)
}

// relayedEntry is the reports of r's relayed controller relayed, and the id of an entry they hold.
func relayedEntry(t *testing.T, r *replay, relayed string) (*controller.Reports, string) {
	t.Helper()
	r.n.mu.Lock()
	rep := r.n.life.relays[answerer.ID(relayed)].rep
	r.n.mu.Unlock()
	for _, e := range r.n.model.b.Entries() {
		path, _, _ := strings.Cut(e.ID, "#")
		if r.n.tree.Owner(path) == answerer.ID(relayed) {
			return rep, e.ID
		}
	}
	t.Fatal("the relayed controller holds no report entry")
	return nil, ""
}
