// SPDX-License-Identifier: BSD-3-Clause

package generate_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

// The cases that run on each machine of a roost take what the machine file declares as their oracle and the capture its
// builder makes as their input; the simulator's reading of a machine is never the expectation.

// sanitized is the sanitizer's clean output of the marked capture in, in a new directory.
func sanitized(t *testing.T, in string) string {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "sanitize.key")
	if err := os.WriteFile(key, bytes.Repeat([]byte{0x5a}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "capture")
	err := sanitize.Main(sanitize.Env{Stdout: io.Discard, Stderr: io.Discard}, map[string]string{"in": in, "out": out,
		"key": key})
	if err != nil {
		t.Fatalf("the sanitizer exited %d on a synthetic capture", exit.Code(err))
	}
	return out
}

// capturedStore is the capture of m in form, imported as its family. Records carry no marker; a directory is
// sanitized first.
func capturedStore(t *testing.T, m *machines.M, form fixtures.Form) (*importer.Store, string) {
	t.Helper()
	path := m.Capture(t, form, m.Tree(t))
	if form != fixtures.CrawlDir {
		path = sanitized(t, path)
	}
	s, _, err := importer.Import(path, importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
	if err != nil {
		t.Fatalf("machine %s: import refused: %v", m.Name, err)
	}
	return s, path
}
