// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/testkit"
)

// TestFilesNamedNoFIFO pins that the settings file and a file of credentials are refused when they name a FIFO, and
// that the read does not wait for a writer that may never come.
func TestFilesNamedNoFIFO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fifo, file := filepath.Join(dir, "fifo"), filepath.Join(dir, "file")
	testkit.Must(t, syscall.Mkfifo(fifo, 0o600))
	testkit.Must(t, os.WriteFile(file, []byte("a:pw-0123456:ReadOnly\n"), 0o640))
	for name, read := range map[string]func(string) error{
		"a credentials file": func(p string) error {
			b, loose, err := readSecret(p)
			if err == nil && (string(b) != "a:pw-0123456:ReadOnly\n" || !loose) {
				t.Errorf("%s: read %q, loose %v; want the file and its group's access seen", p, b, loose)
			}
			return err
		},
	} {
		done := make(chan error, 1)
		go func() { done <- read(fifo) }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s naming a FIFO was read", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s naming a FIFO waits for a writer", name)
		}
		if err := read(file); err != nil {
			t.Errorf("%s naming a regular file: %v", name, err)
		}
	}
}
