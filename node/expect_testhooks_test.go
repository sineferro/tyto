// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
)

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
