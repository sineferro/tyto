// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
)

var stageEpoch = time.Date(2026, 12, 5, 6, 7, 8, 0, time.UTC)

func TestStagingCleanup(t *testing.T) {
	t.Run("a run's cleanup takes away its own directory and leaves the shared staging root", func(t *testing.T) {
		raw := filepath.Join(t.TempDir(), "captures", "raw")
		dir, err := atrest.Open("", filepath.Join(raw, "unit.sanitized"), "sanitized", stageEpoch)
		if err != nil {
			t.Fatal(err)
		}
		removing(dir.Path)()
		if _, err := os.Lstat(dir.Path); err == nil {
			t.Errorf("the run's own directory %s is left", dir.Path)
		}
		if got, err := os.ReadDir(raw); err != nil || len(got) != 0 {
			t.Errorf("captures/raw = %v, %v; want it there and empty", got, err)
		}
	})
}

func TestOutputCleanupRace(t *testing.T) {
	t.Run("runs making outputs under one missing parent and cleaning up never lose it under one another", func(t *testing.T) {
		shared := filepath.Join(t.TempDir(), "shared")
		var failed atomic.Int32
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Go(func() {
				for i := range 500 {
					out := filepath.Join(shared, "new", fmt.Sprintf("run-%d-%d", g, i))
					d, err := atrest.Open("", out, "sanitized", stageEpoch)
					if err != nil {
						failed.Add(1)
						continue
					}
					removing(d.Path)()
				}
			})
		}
		wg.Wait()
		if n := failed.Load(); n != 0 {
			t.Errorf("%d runs failed to make their output while others cleaned up; want none", n)
		}
	})
}
