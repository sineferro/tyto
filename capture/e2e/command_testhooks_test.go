// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/hooks"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestCommandEndOverPipes(t *testing.T) {
	t.Run("a failed final write still reports the failed logout", inBubble(func(t *testing.T) {
		withCredentials(t)
		b := serve(t, func(sc *stubbmc.Script) {
			sc.Sessions.Delete = stubbmc.DeleteFail
			sc.Rules = append(sc.Rules, delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), time.Second))
		})
		hooks.OnCaptureDial(b.dial)
		t.Cleanup(func() { hooks.OnCaptureDial(nil) })
		out := filepath.Join(t.TempDir(), "out")
		var stderr bytes.Buffer
		stdin := devNull(t)
		done := make(chan error, 1)
		go func() {
			done <- invoked(t.Context(), stdin, &stderr, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
		}()
		held(t, b, done, time.Second)
		// A directory that is not empty where capture.json was: renaming the final one over it fails.
		if err := os.Rename(filepath.Join(out, "capture.json"), filepath.Join(t.TempDir(), "capture.json")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(out, "capture.json", "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := <-done
		if code := exit.Code(err); code != int(exit.Internal) {
			t.Fatalf("command exited %d, want %d (stderr %q)", code, exit.Internal, stderr.String())
		}
		if !slices.ContainsFunc(logLines(t, stderr.String()), func(l map[string]any) bool {
			return l["msg"] == "logout failed" && !mentions(l, session1) && mentions(l, "the capture's request log names it")
		}) {
			t.Fatalf("stderr %q; want the logout's failure reported, and the session to be deleted by hand", stderr.String())
		}
	}))
}
