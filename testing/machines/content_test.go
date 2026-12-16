// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A build that never returns, as one whose test is failed inside it, is not kept as done: the next caller builds again.
func TestAbortedBuildIsNotKept(t *testing.T) {
	t.Parallel()
	aborted, out := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	key := "aborted " + aborted // a key of this run's alone
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- BuiltOnce(key, aborted, func(string) error { runtime.Goexit(); return nil })
	}()
	if _, returned := <-done; returned {
		t.Fatal("the aborted build returned")
	}
	err := BuiltOnce(key, out, func(out string) error {
		if err := os.Mkdir(out, 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "f"), []byte("x"), 0o600)
	})
	if data, rerr := os.ReadFile(filepath.Join(out, "f")); err != nil || rerr != nil || string(data) != "x" {
		t.Errorf("after an aborted build, a build of the same key wrote %q (%v, %v), want it built", data, err, rerr)
	}
}
