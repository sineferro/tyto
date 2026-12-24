// SPDX-License-Identifier: BSD-3-Clause

package emutest

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RecordDir is the environment variable that names the directory which keeps what a live run records.
const RecordDir = "TYTO_TEST_RECORD"

// Record is a file that takes the console of the firmware that who names, nil where RecordDir is unset. A test asks for it
// before it makes what writes the console, so that the file closes after that has stopped.
func Record(t testing.TB, who string) io.Writer {
	t.Helper()
	dir := os.Getenv(RecordDir)
	if dir == "" {
		return nil
	}
	name := strings.ReplaceAll(t.Name(), "/", "_") + "-" + who + "-console.log"
	dir, err := filepath.Abs(dir) // the log names the file for whoever ran the test from elsewhere
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Logf("the firmware's console is recorded in %s", f.Name())
	return f
}
