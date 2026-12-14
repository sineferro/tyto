// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package serve

import (
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/testkit"
)

// nodeStarts counts the nodes that start until the test ends.
func nodeStarts(t *testing.T) func() int32 {
	t.Helper()
	var n atomic.Int32
	hooks.OnNodeStart(func() error { n.Add(1); return nil })
	t.Cleanup(func() { hooks.OnNodeStart(nil) })
	return n.Load
}

// The count sees a node that serve starts, so a refusal it finds at none is no blind count.
func TestNodeStartsCounts(t *testing.T) {
	started := nodeStarts(t)
	launched(t, rootDump(t), "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
	if started() != 1 {
		t.Errorf("%d nodes counted started, want 1", started())
	}
}
