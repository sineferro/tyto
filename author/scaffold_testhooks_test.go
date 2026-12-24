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
			OnStep(func(_ context.Context, step string) {
				switch {
				case seen:
					t.Errorf("the scaffold went on to %s once its context ended", step)
				case step == at:
					seen = true
					cancel()
				}
			})
			t.Cleanup(func() { OnStep(nil) })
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

func TestMachineBounds(t *testing.T) {
	t.Run("T-ROOST-021", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		calls := 0
		was := decodeBody
		t.Cleanup(func() { decodeBody = was })
		decodeBody = func(b []byte) (Map, bool) { calls++; return was(b) }
		scaffold := func(platform string) error {
			calls = 0
			_, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: platform, Machine: platform})
			return err
		}
		if err := scaffold("all"); err != nil {
			t.Fatal(err)
		}
		all := calls
		wasMax := maxMachineBytes
		t.Cleanup(func() { maxMachineBytes = wasMax })
		maxMachineBytes = 6000
		if err := scaffold("some"); !errors.Is(err, ErrBounds) {
			t.Fatalf("Scaffold = %v, want %v", err, ErrBounds)
		}
		if calls >= all/2 {
			t.Errorf("the machine file was built from %d of %d bodies before the bound refused it", calls, all)
		}
		maxMachineBytes = 5
		if err := scaffold("none"); !errors.Is(err, ErrBounds) || calls != 0 {
			t.Errorf("a body over the bound was decoded: Scaffold = %v after %d decodes", err, calls)
		}
		maxMachineBytes = wasMax
		write(t, dir, "machines/there.yaml", "kept\n")
		if err := scaffold("there"); !errors.Is(err, ErrExists) || calls != 0 {
			t.Errorf("a machine file that is there: Scaffold = %v after %d decodes, want %v before any", err, calls, ErrExists)
		}
	})
}
