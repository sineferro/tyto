// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// A pin table with no room is a conflict with the node's state, and no other failure is.
func TestPinFullIsConflict(t *testing.T) {
	t.Parallel()
	if err := fullIsConflict(fmt.Errorf("set: %w", pins.ErrFull)); !errors.Is(err, operator.ErrConflict) {
		t.Errorf("a full table is %v, want a conflict", err)
	}
	other := errors.New("no")
	if err := fullIsConflict(other); err != other || errors.Is(err, operator.ErrConflict) {
		t.Errorf("another failure is %v, want it as it was", err)
	}
	if fullIsConflict(nil) != nil {
		t.Error("no failure is a failure")
	}
}

// The operator document publishes the restore cap a modelled node gives the operator.
func TestRestoreCap(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../docs/reference/operator-api.json")
	testkit.Must(t, err)
	var doc struct {
		Paths map[string]map[string]struct {
			Cap int64 `json:"x-max-body-bytes"`
		}
	}
	testkit.Must(t, json.Unmarshal(raw, &doc))
	b := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n.backend()
	if published := doc.Paths["/admin/v1/restore"]["post"].Cap; int64(b.RestoreBytes) != published || published == 0 {
		t.Errorf("the node reads a restore to %d bytes, the document says %d", b.RestoreBytes, published)
	}
}

// The operator listener makes its API as it begins to serve, which the node's own watch does not wait for. The race
// detector alone sees a model read there without its lock.
func TestBackendBesideMove(t *testing.T) {
	t.Parallel()
	n := servedMachine(t, machines.Named(t, "levels"), bundleStep{Bundle: "b1"}, epoch).r.n
	made := n.backend()
	moved := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-moved:
				return
			default:
				made = n.backend()
			}
		}
	})
	err := n.level("b2")
	close(moved)
	nodetest.Joined(t, &wg)
	if err != nil || made.Level == nil {
		t.Errorf("the move = %v beside a backend that can move levels: %v, want none and true", err, made.Level != nil)
	}
}
