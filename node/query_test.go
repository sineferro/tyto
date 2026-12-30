// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"runtime"
	"runtime/metrics"
	"sync"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/node/nodetest"
)

// An expand of more references than the node looks up is refused though every body is small, and counted once.
func TestExpandBodiesBound(t *testing.T) {
	t.Parallel()
	deep := qryQueries(t, servedQueries(6), servedQueries(6))
	for _, c := range []struct {
		n       int
		refused bool
	}{{expandBodies / 2, false}, {expandBodies + 100, true}} {
		s := fanned(t, qryCPUs+"/1/ProcessorMetrics", c.n, 0, 0)
		r := replaying(t, s, deep)
		want := wantInlined(t, s, resourceAt(t, s, qrySystem).Body, 1)
		if len(want) > expandBytes {
			t.Fatalf("%d references come to %d bytes, past the bytes bound too", c.n, len(want))
		}
		got := r.Fetch(t, "GET", qrySystem+"?"+levelsOne)
		if !c.refused {
			if got.Status != 200 || !bytes.Equal(got.Body, want) || divergences(r.n) != 0 {
				t.Errorf("%d references: GET = %d, %d divergences; want it served", c.n, got.Status, divergences(r.n))
			}
			continue
		}
		refusedAs(t, "GET past the bodies bound", got, r.Profile.Errors, r.Profile.Queries.Expand[""].V.Refusal)
		if d := divergences(r.n); d != 1 {
			t.Errorf("%d references: %d divergences listed, want 1", c.n, d)
		}
	}
}

// liveHeap is the heap the collector finds live, the most of tries collections.
func liveHeap(tries int) uint64 {
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	most := uint64(0)
	for range tries {
		runtime.GC()
		metrics.Read(sample)
		most = max(most, sample[0].Value.Uint64())
	}
	return most
}

// Expands served at once hold the node's memory together to a few at a time, each until its answer is written. The
// clients read the heads and then stall, so that the heap is measured while the expansions hold it and nothing else
// allocates.
func TestServedExpandsTogether(t *testing.T) {
	const size, clients = 64 << 10, 16
	s := fanned(t, qryCPUs+"/1/ProcessorMetrics", 120, 0, size)
	r := replaying(t, s, qryQueries(t, servedQueries(6), servedQueries(6)))
	want := wantInlined(t, s, resourceAt(t, s, qrySystem).Body, 1)
	if len(want) < expandBytes*7/8 || len(want) > expandBytes {
		t.Fatalf("each expand comes to %d bytes, want near the bound of %d", len(want), expandBytes)
	}
	base := liveHeap(1)
	heads, release := make(chan struct{}, clients), make(chan struct{})
	sums := make([][32]byte, clients)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c := wireClient(t, r.n.RedfishAddr().String())
			req := r.Request("GET", qrySystem+"?"+levelsOne, nil)
			h := sha256.New()
			if resp, _, err := c.Do(context.Background(), req, func(_ *wire.Response, b io.Reader) error {
				heads <- struct{}{}
				<-release
				_, err := io.Copy(h, b)
				return err
			}); err == nil && resp.Status == 200 {
				copy(sums[i][:], h.Sum(nil))
			}
		})
	}
	for range expandSlots {
		nodetest.Within(t, heads)
	}
	held := liveHeap(10)
	close(release)
	nodetest.Joined(t, &wg)
	for i, sum := range sums {
		if sum != sha256.Sum256(want) {
			t.Errorf("parallel expand %d was not served whole", i)
		}
	}
	if grew := held - min(base, held); grew > 2*expandSlots*expandBytes {
		t.Errorf("%d expands of %d bytes served at once hold %d bytes", clients, len(want), grew)
	}
}
