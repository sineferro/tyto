// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// A child prints each line it flushes, so its parent can kill it knowing what is on disk.
func init() {
	childSetup = append(childSetup, func() {
		hooks.OnRecordFlush(func(seq int) { fmt.Printf("flushed %d\n", seq) })
	})
}

// flushes collects the seqs a run flushes in this process.
type flushes struct {
	ch chan int
}

func onFlush(t *testing.T) *flushes {
	t.Helper()
	f := &flushes{ch: make(chan int, 1024)}
	hooks.OnRecordFlush(func(seq int) { f.ch <- seq })
	t.Cleanup(func() { hooks.OnRecordFlush(nil) })
	return f
}

func (f *flushes) next(t *testing.T) int {
	t.Helper()
	select {
	case seq := <-f.ch:
		return seq
	case <-time.After(failsafe):
		t.Fatal("no line was flushed")
	}
	return 0
}

func TestKill(t *testing.T) {
	t.Run("T-REC-021", func(t *testing.T) {
		t.Run("a proxy killed mid-run leaves exactly the lines it flushed, whole, and no partial one", func(t *testing.T) {
			big := answer("GET", "/redfish/v1/Big", 200, strings.Repeat("b", 64<<10))
			big.Respond.Trickle = &stubbmc.Trickle{Bytes: 4 << 10, Every: time.Second}
			sc := script(stubbmc.Rule{Match: stubbmc.Match{Path: "/redfish/v1/Hang"}, Fault: stubbmc.FaultHang}, big)
			b := serveStub(t, sc, clock.NewDriven(epoch))
			ch := startChild(t, "https://"+b.Addr())
			done := []string{"/redfish/v1/", "/redfish/v1/Systems", "/redfish/v1/Chassis"}
			for _, p := range done {
				got, err := talk(t, ch.dial(t), get(p, ch.addr))
				if err != nil || !strings.HasPrefix(string(got), "HTTP/1.1 200 ") {
					t.Fatalf("GET %s: %q (%v)", p, got, err)
				}
			}
			var flushed []int
			for range done {
				line := ch.next(t)
				seq, err := strconv.Atoi(strings.TrimPrefix(line, "flushed "))
				if err != nil {
					t.Fatalf("the child printed %q", line)
				}
				flushed = append(flushed, seq)
			}
			for _, p := range []string{"/redfish/v1/Hang", "/redfish/v1/Big"} {
				send(t, ch.dial(t), get(p, ch.addr))
			}
			b.waitLog(t, "the open requests at the stub", func(log []stubbmc.Entry) bool { return len(log) == 5 })
			ch.kill(t)
			atRest(t, ch.out)
			tr := readTrace(t, ch.out)
			var seqs []int
			for _, l := range tr.Lines {
				seqs = append(seqs, l.Seq)
				if !slices.Contains(done, string(l.RawPath)) {
					t.Errorf("a line for %s, which never completed", l.RawPath)
				}
			}
			slices.Sort(flushed)
			slices.Sort(seqs)
			if !slices.Equal(seqs, flushed) || !slices.Equal(seqs, []int{1, 2, 3}) {
				t.Errorf("the trace holds seqs %v; the child flushed %v, want 1, 2 and 3", seqs, flushed)
			}
			whole, err := os.ReadFile(filepath.Join(ch.out, trace.File))
			testkit.Must(t, err)
			if _, err := trace.Read(strings.NewReader(string(whole)+`{"seq":4,"t":0`), trace.DefaultLimits); !errors.Is(err,
				trace.ErrPartial) {
				t.Errorf("the trace with a torn line after it: %v, want ErrPartial", err)
			}
		})
		t.Run("a line is on disk when its request completes, while a stream that arrived before it runs on", func(t *testing.T) {
			const sse = "/redfish/v1/EventService/SSE"
			stream := stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: sse}, Respond: stubbmc.Respond{Status: 200,
				Reason: "OK", Headers: []wire.Header{{Name: "Content-Type", Value: "text/event-stream"}},
				Body:   []byte("data: 1\n\n"),
				Repeat: time.Minute}}
			fl := onFlush(t)
			r := newRig(t, script(stream), nil)
			c := r.sent(get(sse, r.run.Addr()))
			seen := reading(c)
			seen.until(t, 1)
			r.clk.Advance(2 * time.Second)
			okGet := func(path string) {
				got, err := r.exchange(get(path, r.run.Addr()))
				if err != nil || !strings.HasPrefix(string(got), "HTTP/1.1 200 ") {
					t.Fatalf("GET %s: %q (%v)", path, got, err)
				}
			}
			okGet("/redfish/v1/")
			seq := fl.next(t)
			f, err := os.Open(filepath.Join(r.out, trace.File))
			testkit.Must(t, err)
			defer f.Close()
			rd, err := trace.NewReader(f, trace.DefaultLimits)
			testkit.Must(t, err)
			l, err := rd.Next()
			if err != nil || l.Seq != seq || string(l.RawPath) != "/redfish/v1/" || l.Seq != 2 || l.T != 2 {
				t.Fatalf("the first line on disk is seq %d t %v for %s (%v); want the GET's, seq 2 at t 2", l.Seq, l.T,
					l.RawPath, err)
			}
			if _, err := rd.Next(); err != io.EOF {
				t.Errorf("after the GET's line: %v, want io.EOF while the stream runs", err)
			}
			tr := r.finish()
			if s := lineFor(t, tr, "GET", sse); s.Seq != 1 || s.T != 0 {
				t.Errorf("the stream's line is seq %d at t %v, want 1 at 0: both are taken at arrival", s.Seq, s.T)
			}
		})
	})
}
