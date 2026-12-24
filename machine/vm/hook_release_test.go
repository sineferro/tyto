// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package vm

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/machine/backend"
)

// A release build has no tap: the monitor's stream is the process's own, and the console is drained.
func TestReleaseRunsUnrecorded(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	if v.cur.Monitor != v.tapConn(v.cur) {
		t.Error("the monitor's stream is wrapped")
	}
	f.Tell(map[string]any{"console": "text"})
	v.Do(order(backend.NMI, 1))
	if got := f.Sync(); !slices.Equal(got, []string{"inject-nmi"}) {
		t.Errorf("the process was asked %v", got)
	}
}
