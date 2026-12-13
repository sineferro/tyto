// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/testkit"
)

// holdWrites holds every write to a file of the trace whose name starts with prefix, once armed, until the test
// ends or release is called; held reports each write it holds.
type holdWrites struct {
	armed   chan struct{}
	held    chan string
	gate    chan struct{}
	release func()
	arm     func()
}

func onHoldWrites(t *testing.T, prefix string) *holdWrites {
	t.Helper()
	h := &holdWrites{armed: make(chan struct{}), held: make(chan string, 4096), gate: make(chan struct{})}
	var armOnce, releaseOnce sync.Once
	h.arm = func() { armOnce.Do(func() { close(h.armed) }) }
	h.release = func() { releaseOnce.Do(func() { close(h.gate) }) }
	hooks.OnTraceWrite(func(file string, n int) (int, error) {
		select {
		case <-h.armed:
		default:
			return n, nil
		}
		if strings.HasPrefix(file, prefix) {
			select {
			case h.held <- file:
			default:
			}
			<-h.gate
		}
		return n, nil
	})
	t.Cleanup(func() {
		h.release()
		hooks.OnTraceWrite(nil)
	})
	return h
}

// descriptors is how many files the process has open.
func descriptors(t *testing.T) int {
	t.Helper()
	es, err := os.ReadDir("/dev/fd")
	testkit.Must(t, err)
	return len(es)
}

// footprint is the process's goroutines, open descriptors and live heap, after a collection.
type footprint struct {
	goroutines, fds int
	heap            uint64
}

func measure(t *testing.T) footprint {
	t.Helper()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return footprint{runtime.NumGoroutine(), descriptors(t), m.HeapAlloc}
}

// heldLineNextAnswer runs a GET whose line's write the disk holds, then a GET whose answer has a body to store:
// that answer arrives whole while the first line is still held.
func heldLineNextAnswer(t *testing.T) {
	hold := onHoldWrites(t, trace.File)
	body := strings.Repeat("a", 64<<10)
	r := newRig(t, script(answer("GET", "/redfish/v1/Big", 200, body)), nil)
	path := filepath.Join(r.out, trace.File)
	before, err := os.ReadFile(path)
	testkit.Must(t, err)
	hold.arm()
	answered(t, r, get("/redfish/v1/", r.run.Addr()), 200)
	await(t, hold.held, "the first line's write held")
	got := okExchange(t, r, get("/redfish/v1/Big", r.run.Addr()))
	if !bytes.HasSuffix(got, []byte(body)) {
		t.Errorf("the answer behind the held line: %d bytes, want the stub's %d-byte body whole", len(got), len(body))
	}
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, before) {
		t.Errorf("the trace changed while its write was held (%v)", err)
	}
	hold.release()
	tr := r.finish()
	if len(tr.Lines) != 2 || len(tr.Gaps) != 0 {
		t.Errorf("%d lines, gaps %+v, want both lines and no gap", len(tr.Lines), tr.Gaps)
	}
}

// heldBodiesBounded runs many exchanges, on one kept connection, through a run whose body writes the disk
// holds: what the run keeps for them is bounded by its queue, not by how many there are.
func heldBodiesBounded(t *testing.T) {
	pads := make([]wire.Header, 15)
	for i := range pads {
		pads[i] = wire.Header{Name: fmt.Sprintf("X-Pad-%d", i), Value: strings.Repeat("p", 60<<10)}
	}
	for _, c := range []struct {
		name    string
		queue   int
		sends   int
		target  string
		maxHeap uint64
	}{
		{"small answers", 16, 300, "/redfish/v1/", 8 << 20},
		// Each answer's head is 900 KiB: the queue's lines alone hold 16 of them. The sends hold about twice the
		// ceiling, and cost 900 KiB each under the race detector, so no more are sent than show it.
		{"answers with large heads", 16, 100, "/redfish/v1/Padded", 48 << 20},
		// With places for every exchange, the queue's 64 MiB of lines bounds what is kept.
		{"answers with large heads and the default queue", 0, 160, "/redfish/v1/Padded", 96 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			hold := onHoldWrites(t, "bodies/")
			r := newRig(t, script(answer("GET", "/redfish/v1/Padded", 200, `{"x":1}`, pads...)),
				func(p *record.Proxy) { p.Queue = c.queue })
			client := r.wireClient()
			for range 3 {
				r.do(client, "GET", c.target)
			}
			base := measure(t)
			hold.arm()
			for range c.sends {
				if resp, _ := r.do(client, "GET", c.target); resp.Status != 200 {
					t.Fatalf("an answer while the bodies are held: %d", resp.Status)
				}
			}
			got := measure(t)
			if n := got.goroutines - base.goroutines; c.queue > 0 && n > 2*c.queue+8 {
				t.Errorf("%d goroutines more after %d exchanges, want at most %d", n, c.sends, 2*c.queue+8)
			}
			if n := got.fds - base.fds; c.queue > 0 && n > c.queue+8 {
				t.Errorf("%d descriptors more after %d exchanges, want at most %d", n, c.sends, c.queue+8)
			}
			if got.heap > base.heap && got.heap-base.heap > c.maxHeap {
				t.Errorf("the heap grew %d KiB over %d exchanges, want at most %d KiB", (got.heap-base.heap)>>10, c.sends,
					c.maxHeap>>10)
			}
			hold.release()
			tr, e := r.stop()
			lost := 0
			for _, g := range tr.Gaps {
				lost += g.Lost
			}
			if len(tr.Lines)+lost != 3+c.sends || e.code != 10 {
				t.Errorf("%d lines and %d lost of %d, exit %d; want every one accounted for, and 10", len(tr.Lines), lost,
					3+c.sends, e.code)
			}
		})
	}
}
