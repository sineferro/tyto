// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/generate"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/machines"
)

// bootOf is how long m's controller c boots, as its platform states it or by default.
func bootOf(t *testing.T, m *machines.M, c answerer.ID) time.Duration {
	t.Helper()
	return generate.BootTime(&m.PlatformAt(t, m.Bundles(t)[0]).Hardware, string(c))
}

// relayDated fails unless the answer's Date is the relay's.
func relayDated(t *testing.T, r *replay, what string, got *wire.Response) {
	t.Helper()
	skew := relayOf(r.profile).Skew.V
	if d := date(t, got); !d.Equal(epoch.Add(-skew)) {
		t.Errorf("%s: Date %v, want the relay's, %v behind %v", what, d, skew, epoch)
	}
}

// saidAgain is a snapshot of the machine's part m and the controllers' states ds, in the node's form.
func saidAgain(t *testing.T, m []byte, ds map[string]controller.Durable) []byte {
	t.Helper()
	again := snapshotForm{Format: 1, Machine: jsontext.Value(m), Controllers: map[string]jsontext.Value{}}
	for id, d := range ds {
		enc, err := d.Encode()
		if err != nil {
			t.Fatalf("an accepted controller does not write again: %v", err)
		}
		again.Controllers[id] = enc
	}
	out, err := jsonv2.Marshal(again, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatalf("an accepted snapshot does not write again: %v", err)
	}
	return out
}

// feedBody is the operator's body naming m's one external feed.
func feedBody(t *testing.T, m *machines.M) string {
	t.Helper()
	pl := m.PlatformAt(t, m.Bundles(t)[0])
	return fmt.Sprintf(`{"feed":%q}`, nodetest.OnlyKey(t, "power sources", pl.Hardware.Power.Sources))
}

// divergences is how many expands the node has refused at its own bounds, as run validity lists them.
func divergences(r *replay) int {
	n := 0
	for _, d := range r.n.Validity().Divergences {
		if d.Kind == operator.ExpandBounds {
			n += d.Count
		}
	}
	return n
}

// expandsAs fails unless the answer to target is 200 with want, a derived body, in the head of c: the relay's Date
// with it when c is the relayed controller.
func expandsAs(t *testing.T, r *replay, target string, want []byte, c answerer.ID) {
	t.Helper()
	got := r.fetch(t, "GET", target)
	if got.Status != 200 || !bytes.Equal(got.Body, want) {
		t.Errorf("GET %s = %d %.300q;\nwant 200 %.300q", target, got.Status, got.Body, want)
	}
	answeredBy(t, r.marks, "GET "+target, got, c)
	derived(t, "GET "+target, got)
	if c == relayedAs(r) {
		relayDated(t, r, "GET "+target, got)
	}
}
