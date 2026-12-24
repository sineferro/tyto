// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/exit"
)

func init() {
	promptless = append(promptless, trip{"(k) a locked or unresumable capture is refused before the prompt",
		func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			killedChild(t, nil, "journal", 4, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
			locked := copyCapture(t, out)
			f, err := dirlock.Lock(clock.Real(), locked, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { f.Close() })
			ended := copyCapture(t, out)
			editJournal(t, ended, func(j map[string]any) { j["stop"] = "auth" })
			os.Unsetenv("TYTO_PASSWORD")
			for name, dir := range map[string]string{"locked": locked, "unresumable": ended} {
				control, term := openPTY(t)
				go func() { _, _ = io.Copy(io.Discard, control) }() // the terminal's output, so a write never blocks
				done := make(chan error, 1)
				go func() { done <- invoked(t.Context(), term, term, "--resume", dir, "--target", "https://"+b.Addr()) }()
				refusedUnprompted(t, name, control, term, done)
			}
		}})
}

// refusedUnprompted holds when the command done reports ends with exit 2 and never turns echo off on term
// to ask for the password; one that asks is answered on control, so it ends.
func refusedUnprompted(t *testing.T, name string, control, term *os.File, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(wallLimit(t))
	for {
		select {
		case err := <-done:
			if code := exit.Code(err); code != 2 {
				t.Errorf("%s: exited %d, want 2", name, code)
			}
			return
		default:
		}
		switch {
		case !echoing(t, term):
			t.Errorf("%s: asked for the password before refusing", name)
			if _, err := io.WriteString(control, "\n"); err != nil {
				t.Fatal(err)
			}
			<-done
			return
		case time.Now().After(deadline):
			t.Fatalf("%s: the resume did not end", name)
		}
	}
}
