// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/testkit"
)

// serveArgs are the arguments that serve path on any free ports.
func serveArgs(path string, more ...string) []string {
	return append([]string{"--replay", path, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()}, more...)
}

// --replay names a capture directory and nothing else; a mockup flag, a setting or a file in its place is exit 2.
func TestReplayNamesADirectory(t *testing.T) {
	const noDirectory = "tyto serve: --replay names no capture directory\n"
	file := filepath.Join(t.TempDir(), "capture.txt")
	testkit.Must(t, os.WriteFile(file, []byte("FORMAT VERSION 1\n"), 0o600))
	marked := filepath.Join(t.TempDir(), "marked.txt")
	testkit.Must(t, os.WriteFile(marked, nil, 0o600))
	testkit.Must(t, marker.CreateAt(marker.Beside(marked), marker.Capture, 1, epoch))
	empty := filepath.Join(t.TempDir(), "empty")
	testkit.Must(t, os.WriteFile(empty, nil, 0o600))
	link := filepath.Join(t.TempDir(), "link")
	testkit.Must(t, os.Symlink(file, link))
	t.Run("a regular file, empty, marked or linked to, is refused by its shape", func(t *testing.T) {
		for _, path := range []string{file, empty, marked, link} {
			refusedWithCode(t, "", 2, noDirectory, serveArgs(path)...)
		}
	})
	t.Run("a FIFO is refused without being opened", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "fifo")
		testkit.Must(t, syscall.Mkfifo(fifo, 0o600))
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		args := capturedAs(serveArgs(fifo))
		type ran struct {
			code           int
			stdout, stderr string
		}
		done := make(chan ran, 1)
		go func() {
			var out, errs bytes.Buffer
			err := invoked(t.Context(), Env{Stdout: &out, Stderr: &errs, Clock: clock.NewDriven(epoch)}, args...)
			done <- ran{exit.Code(err), out.String(), errs.String()}
		}()
		select {
		case r := <-done:
			if r.code != 2 || r.stdout != "" || r.stderr != noDirectory {
				t.Errorf("a FIFO: exit %d, stdout %q, stderr %q; want 2 and %q", r.code, r.stdout, r.stderr, noDirectory)
			}
		case <-time.After(failsafe):
			t.Fatal("serve did not return for a FIFO")
		}
	})
	t.Run("a marked directory is refused as unsanitized, exit 4", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Must(t, marker.CreateAt(filepath.Join(dir, marker.Name), marker.Capture, 1, epoch))
		refusedWithCode(t, "", 4, "UNSANITIZED", serveArgs(dir)...)
	})
	t.Run("the mockup flags are unknown, exit 2", func(t *testing.T) {
		const unknown = "tyto serve: a flag or an argument is unknown or malformed: see tyto serve --help\n"
		refusedWithCode(t, "", 2, unknown, "--mockup", t.TempDir())
		refusedWithCode(t, "", 2, unknown, "--replay", t.TempDir(), "--mockup-auth", file)
	})
	t.Run("the mockup settings of a settings file are refused, exit 2", func(t *testing.T) {
		for _, key := range []string{"mockup", "mockup-auth"} {
			conf := filepath.Join(t.TempDir(), "serve.yml")
			testkit.Must(t, os.WriteFile(conf, []byte(key+": x\n"), 0o600))
			refusedWithCode(t, "", 2, "a setting or the settings file is not as required", "--config", conf)
		}
	})
	t.Run("a capture named by nothing is refused, exit 2", func(t *testing.T) {
		refusedWithCode(t, "", 2, "name the capture directory to serve with --replay", "--addr", testkit.Loopback())
	})
}
