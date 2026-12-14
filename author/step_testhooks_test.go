// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/testing/hooks"
)

func TestScaffoldInterruptedBeforeWrite(t *testing.T) {
	// nothing says whether the roost holds none of what a scaffold of scaf with the machine mach writes.
	nothing := func(t *testing.T, dir string) {
		t.Helper()
		for _, p := range []string{"platforms/scaf", "machines/mach.yaml"} {
			if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
				t.Errorf("an interrupted scaffold left %s", p)
			}
		}
	}
	for _, at := range []string{"read", "shaped", "emitted"} {
		t.Run("ended once "+at, func(t *testing.T) {
			dir := authortest.Roost(t, "relay", "cap")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := false
			hooks.OnScaffoldStep(func(_ context.Context, step string) {
				switch {
				case seen:
					t.Errorf("the scaffold went on to %s once its context ended", step)
				case step == at:
					seen = true
					cancel()
				}
			})
			t.Cleanup(func() { hooks.OnScaffoldStep(nil) })
			_, err := Scaffold(ctx, Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
			if !seen || !errors.Is(err, ErrInterrupted) {
				t.Errorf("a scaffold whose context ended once %s (reached %v) = %v, want %v", at, seen, err, ErrInterrupted)
			}
			nothing(t, dir)
		})
	}
	t.Run("ended while the machine's bodies are read", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		was := decodeBody
		t.Cleanup(func() { decodeBody = was })
		decodeBody = func(b []byte) (Map, bool) {
			if calls++; calls == 2 {
				cancel()
			}
			return was(b)
		}
		_, err := Scaffold(ctx, Request{Roost: dir, Capture: "cap", Platform: "scaf", Machine: "mach"})
		if !errors.Is(err, ErrInterrupted) || calls != 2 {
			t.Errorf("a scaffold whose context ended at the second body = %v after %d bodies, want %v after 2", err, calls,
				ErrInterrupted)
		}
		nothing(t, dir)
	})
}
