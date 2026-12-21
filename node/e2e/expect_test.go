// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform/answerer"
)

// relayDated fails unless the answer's Date is the relay's.
func relayDated(t *testing.T, r *replay, what string, got *wire.Response) {
	t.Helper()
	skew := relayOf(r.profile).Skew.V
	if d := date(t, got); !d.Equal(epoch.Add(-skew)) {
		t.Errorf("%s: Date %v, want the relay's, %v behind %v", what, d, skew, epoch)
	}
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
