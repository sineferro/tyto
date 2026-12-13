// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	testkit.Must(t, os.Mkdir(dir, 0o700))
	w, err := trace.Create(dir, trace.Header{Format: trace.Format, Proxy: "tyto record test", Mode: "local", Label: label,
		Start: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), Upstream: "192.0.2.10:443", Intent: "write"}, 1<<20)
	testkit.Must(t, err)
	return w, dir
}
