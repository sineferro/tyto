// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/hooks"
)

func TestPlanStoppedMidRun(t *testing.T) {
	t.Run("a run stopped while it writes takes away its output and report and nothing it found there", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		before := snapshot(t, r)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var staged string
		writes := 0
		hooks.OnSanitizeStep(func(step, path string) {
			switch step {
			case "output":
				staged = path
			case "write":
				writes++
				cancel()
			}
		})
		t.Cleanup(func() { hooks.OnSanitizeStep(nil) })
		p, _, _ := prepared(t, settingsIn(t, r))
		err := p.Run(ctx, in, false)
		if staged == "" {
			t.Fatal("the run never made its output")
		}
		if exit.Code(err) != 2 || !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v (exit %d), want a usage error that wraps the cancellation", err, exit.Code(err))
		}
		if writes != 1 {
			t.Errorf("%d bodies were written, want the run to stop at the next one after the cancellation", writes)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
	t.Run("a run stopped while it reads stops at the next body, with nothing made", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		before := snapshot(t, r)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reads := 0
		atPoint(t, "read", func(string) {
			reads++
			cancel()
		})
		p, _, _ := prepared(t, settingsIn(t, r))
		if err := p.Run(ctx, in, false); exit.Code(err) != 2 || !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want a usage error that wraps the cancellation", err)
		}
		if reads != 1 {
			t.Errorf("%d bodies were read, want the run to stop at the next one after the cancellation", reads)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
	t.Run("a run stopped once it has reported takes away its output and report and promotes nothing", func(t *testing.T) {
		r := aRoost(t)
		in, _ := rawIn(t, r, "unit-1")
		before := snapshot(t, r)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reached := false
		atPoint(t, "reported", func(string) {
			reached = true
			cancel()
		})
		p, _, _ := prepared(t, settingsIn(t, r))
		err := p.Run(ctx, in, false)
		if !reached || exit.Code(err) != 2 || !errors.Is(err, context.Canceled) {
			t.Errorf("reported %v, Run = %v; want a usage error that wraps the cancellation", reached, err)
		}
		sameSnapshot(t, "the roost", before, snapshot(t, r))
	})
	t.Run("the staging root a stopped run made stays, empty, and the raw output is not touched", func(t *testing.T) {
		r := aRoost(t)
		in, _ := slimBuild(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		atPoint(t, "write", func(string) { cancel() })
		p, _, _ := prepared(t, settingsIn(t, r))
		if err := p.Run(ctx, in, false); exit.Code(err) != 2 {
			t.Fatalf("Run = %v, want a usage error", err)
		}
		if got := entries(t, filepath.Join(r, "captures", "raw")); len(got) != 0 {
			t.Errorf("captures/raw holds %v, want nothing", got)
		}
		if !absent(t, filepath.Join(r, "captures", "sanitized")) {
			t.Error("a stopped run made captures/sanitized")
		}
	})
}
