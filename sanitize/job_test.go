// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// An output holds a file for every body, so hashing it reads them all through one buffer. It measures what the process
// allocates, so it runs alone.
func TestTreeLinesOneBuffer(t *testing.T) {
	const files = 64
	dir := t.TempDir()
	for i := range files {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	lines, err := treeLines(dir, "", func(string) bool { return false })
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; err != nil || len(lines) != files || n > files*(16<<10) {
		t.Errorf("hashing %d files (%v) allocated %d bytes, want far fewer than a buffer a file", len(lines), err, n)
	}
}
