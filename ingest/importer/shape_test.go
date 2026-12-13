// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/marker"
)

// An import reads a capture directory and nothing else: a file is refused by its shape, before any marker beside it
// is read, and a FIFO is refused without being opened.
func TestImportShape(t *testing.T) {
	t.Run("a capture directory imports", func(t *testing.T) {
		dir := crawlOf(t, "", markedFamily, native(root, serviceRoot))
		if s, _ := imported(t, dir, importer.Options{}); len(s.Resources()) != 1 {
			t.Errorf("%d resources, want the root", len(s.Resources()))
		}
	})
	t.Run("a file is refused as not in the format, however sound its contents", func(t *testing.T) {
		file := fileOf(t, []byte(serviceRoot))
		refused(t, file, byMarked(), importer.ErrMalformed)
	})
	t.Run("a marked file is refused by its shape before its marker", func(t *testing.T) {
		file := fileOf(t, []byte(serviceRoot))
		if err := marker.CreateAt(marker.Beside(file), marker.Capture, 1, when); err != nil {
			t.Fatal(err)
		}
		refused(t, file, byMarked(), importer.ErrMalformed)
	})
	t.Run("a FIFO is refused without being opened", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, _, err := importer.Import(fifo, byMarked())
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, importer.ErrMalformed) {
				t.Errorf("a FIFO: %v, want ErrMalformed", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the import of a FIFO did not return")
		}
	})
}
