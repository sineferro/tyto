// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package command_test

import (
	"bytes"
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/testing/hooks"
)

// TestScaffoldInterrupted sends the process SIGINT while a scaffold reads its capture, so it must run alone: it is never
// parallel, and the signal is caught here too, so that a scaffold that does not take it leaves the test binary running.
func TestScaffoldInterrupted(t *testing.T) {
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, os.Interrupt)
	t.Cleanup(func() { signal.Stop(caught) })
	dir := authortest.Roost(t, "plain", "cap")
	hooks.OnScaffoldStep(func(ctx context.Context, step string) {
		if step != "read" {
			return
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Error(err)
			return
		}
		<-caught
		// The guard only ends a test the signal never reaches; the run waits on its context alone.
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
			t.Error("the scaffold's context did not end on SIGINT")
		}
	})
	t.Cleanup(func() { hooks.OnScaffoldStep(nil) })
	var out, errs bytes.Buffer
	args := []string{"roost", "scaffold", "--roost", dir, "--capture", "cap", "--platform", "scaf", "--machine", "mach"}
	code := command.Run(t.Context(), args, nil, strings.NewReader(""), &out, &errs)
	if code != 13 || out.String() != "" || errs.String() != "tyto roost scaffold: a signal ended the run; nothing was written\n" {
		t.Errorf("an interrupted scaffold exited %d, printing %q and saying %q", code, out.String(), errs.String())
	}
	for _, p := range []string{"platforms/scaf", "machines/mach.yaml"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
			t.Errorf("an interrupted scaffold left %s", p)
		}
	}
}
