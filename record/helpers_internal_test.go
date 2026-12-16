// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

func fzSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fzFeed writes b to w in pieces of n bytes.
func fzFeed(t *testing.T, w interface{ Write([]byte) (int, error) }, b []byte, n int) {
	t.Helper()
	if n < 1 {
		n = 1
	}
	for len(b) > 0 {
		k := min(n, len(b))
		if got, err := w.Write(b[:k]); got != k || err != nil {
			t.Fatalf("Write took %d of %d: %v", got, k, err)
		}
		b = b[k:]
	}
}

// testTrace is a trace writer in a new directory, its header a local write run labelled label, and the directory.
func testTrace(t *testing.T, label string) (*trace.Writer, string) {
	return storedTrace(t, label, 1<<20)
}

// storedTrace is testTrace with its sidecars held to stored bytes together.
func storedTrace(t *testing.T, label string, stored int64) (*trace.Writer, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	testkit.Must(t, os.Mkdir(dir, 0o700))
	w, err := trace.Create(dir, trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: label,
		Start: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), Upstream: "192.0.2.10:443", Intent: "write"}, stored)
	testkit.Must(t, err)
	return w, dir
}

// limitedServer is a server and its queue, writing to a trace whose sidecars hold stored bytes together, held to lim
// when it is set, its run's log written to log and its debug log, when set, to debug; the trace's directory; and what
// waits for the bodies stored, ends the queue and closes the trace, which the test's end does too.
func limitedServer(t *testing.T, stored int64, lim *trace.Limits, log, debug io.Writer) (*server, string, func()) {
	t.Helper()
	w, dir := storedTrace(t, "q", stored)
	if lim != nil {
		w.Limit(*lim)
	}
	s := &server{w: w, queueMax: 4, log: slog.New(slog.NewTextHandler(log, nil))}
	if debug != nil {
		s.debug = slog.New(slog.NewJSONHandler(debug, nil))
	}
	s.q = newQueue(s)
	var once sync.Once
	end := func() {
		once.Do(func() {
			s.wg.Wait()
			s.q.finish(trace.Stop{T: 9})
			<-s.q.done
			_ = w.Close()
		})
	}
	t.Cleanup(end)
	return s, dir, end
}

// testLine is the line of a GET answered 200, seq on connection 3.
func testLine(seq int) trace.Line {
	return trace.Line{Seq: seq, T: 1, Label: "q", Conn: 3, Method: "GET", Path: "/redfish/v1/", RawPath: "/redfish/v1/",
		Auth: "none", ReqHeaderList: []trace.Field{}, RespHeaderList: []trace.Field{}, Status: trace.Status{Code: 200}}
}

// readTrace is the trace in dir, and the bytes it and its sidecars hold.
func readTrace(t *testing.T, dir string) (*trace.Trace, int64) {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, trace.File))
	testkit.Must(t, err)
	defer f.Close()
	tr, err := trace.Read(f, trace.DefaultLimits)
	testkit.Must(t, err)
	var total int64
	for _, name := range []string{trace.File, "bodies"} {
		_ = filepath.WalkDir(filepath.Join(dir, name), func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				info, err := d.Info()
				testkit.Must(t, err)
				total += info.Size()
			}
			return nil
		})
	}
	return tr, total
}
