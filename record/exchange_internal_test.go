// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestTaskTable(t *testing.T) {
	t.Run("a monitor up to 2 KiB is linked, a longer one is not", func(t *testing.T) {
		var tt taskTable
		fits, long := "/"+strings.Repeat("t", 2<<10-1), "/"+strings.Repeat("t", 2<<10)
		tt.add(fits, 7)
		tt.add(long, 8)
		if got := tt.of(fits); got != 7 {
			t.Errorf("a monitor of 2 KiB links to %d, want 7", got)
		}
		if got := tt.of(long); got != 0 {
			t.Errorf("a monitor over 2 KiB links to %d, want none", got)
		}
	})
	t.Run("the table holds MaxTokens monitors; past them a new one links nothing, the old ones still do", func(t *testing.T) {
		var tt taskTable
		for i := 1; i <= MaxTokens; i++ {
			tt.add(fmt.Sprintf("/m/%d", i), i)
		}
		tt.add("/m/next", MaxTokens+1)
		if got := tt.of("/m/next"); got != 0 {
			t.Errorf("a monitor past the cap links to %d", got)
		}
		var spare taskTable
		for i := 1; i < MaxTokens; i++ {
			spare.add(fmt.Sprintf("/m/%d", i), i)
		}
		spare.add("/"+strings.Repeat("t", 2<<10), MaxTokens)
		if spare.add("/m/last", MaxTokens+1); spare.of("/m/last") != MaxTokens+1 {
			t.Error("a monitor too long to link took the table's last place")
		}
		if got := tt.of(fmt.Sprintf("/m/%d", MaxTokens)); got != MaxTokens {
			t.Errorf("the last monitor in the table links to %d, want %d", got, MaxTokens)
		}
	})
	t.Run("a monitor costs the table a hash, never its path", func(t *testing.T) {
		var tt taskTable
		const n = 8000
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := range n {
			tt.add(fmt.Sprintf("/%06d%s", i, strings.Repeat("t", 2<<10-8)), i+1)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if kept := int64(after.HeapInuse) - int64(before.HeapInuse); kept > 4<<20 {
			t.Errorf("%d monitors of 2 KiB keep %d MiB in the table", n, kept>>20)
		}
	})
}

func TestDroppedBodies(t *testing.T) {
	const n = 512 << 10
	bodies := map[string]func(t *testing.T, x *exch) (resp *recorder, respType, contentType string){
		"an answer's body": func(t *testing.T, x *exch) (*recorder, string, string) {
			rec := x.store("bodies/1.resp", MaxBodyStored)
			fzFeed(t, rec, bytes.Repeat([]byte("a"), n), 32<<10)
			return rec, "application/octet-stream", ""
		},
		"an upload's part": func(t *testing.T, x *exch) (*recorder, string, string) {
			const ct = "multipart/form-data; boundary=b"
			body := "--b\r\nContent-Disposition: form-data; name=\"p\"\r\n\r\n" + strings.Repeat("a", n) + "\r\n--b--\r\n"
			x.s.uploads, x.path, x.cl = []string{"/up"}, "/up", int64(len(body))
			x.reqRec = x.requestRecorder(ct)
			fzFeed(t, x.reqRec, []byte(body), 32<<10)
			return nil, "", ct
		},
	}
	bounds := map[string]struct {
		stored int64
		lim    *trace.Limits
	}{
		"the sidecars' cap": {n, nil},
		"the trace's limit": {1 << 30, &trace.Limits{Lines: 1 << 20, Bytes: n + n/2, Cost: 1 << 30}},
	}
	for body, stored := range bodies {
		for bound, b := range bounds {
			t.Run(body+" lost with its line to the queue's bytes is removed, and what it held of "+bound+" given back",
				func(t *testing.T) {
					s, dir, _ := limitedServer(t, b.stored, b.lim, io.Discard, nil)
					x := &exch{s: s, seq: 1, line: testLine(1)}
					resp, respType, ct := stored(t, x)
					s.q.mu.Lock()
					s.q.bytes = maxQueueBytes
					s.q.mu.Unlock()
					x.complete(resp, respType, ct)
					s.wg.Wait()
					if left, err := os.ReadDir(filepath.Join(dir, "bodies")); err != nil || len(left) != 0 {
						t.Errorf("the sidecars %v (%v) are left of a line lost", left, err)
					}
					s.q.mu.Lock()
					s.q.bytes = 0
					s.q.mu.Unlock()
					side, err := s.w.Sidecar("bodies/2.resp", MaxBodyStored)
					testkit.Must(t, err)
					fzFeed(t, side, bytes.Repeat([]byte("b"), n), 32<<10)
					if got, err := side.Close(); err != nil || got.Stored != n {
						t.Errorf("a body of the same length stored after it to %d of %d (%v)", got.Stored, n, err)
					}
				})
		}
	}
}

func TestLostAtLimitDebug(t *testing.T) {
	t.Run("an exchange the trace's limit leaves no room for is named in the debug log by its seq, conn and status",
		func(t *testing.T) {
			var debug bytes.Buffer
			s, _, end := limitedServer(t, 1<<20, &trace.Limits{Lines: 1 << 20, Bytes: 1, Cost: 1 << 30}, io.Discard, &debug)
			l := testLine(7)
			l.Status.Code = 503
			x := &exch{s: s, seq: 7, line: l}
			x.complete(nil, "", "")
			end()
			if got := debug.String(); !strings.Contains(got, `"seq":7,"conn":3,"status":503`) {
				t.Errorf("the debug log %q does not name seq 7 on conn 3, answered 503", got)
			}
		})
}
