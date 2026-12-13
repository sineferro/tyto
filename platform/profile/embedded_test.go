// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// The families tyto serves with no roost are its baselines, and no other.
func TestEmbeddedFamilies(t *testing.T) {
	yamls := func(fsys fs.FS) int {
		files, err := fs.Glob(fsys, "*.yaml")
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	want := yamls(os.DirFS("baselines"))
	table, err := Families()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(table.Defaults); got != want || got < 1 {
		t.Errorf("Families holds %d families, the baselines hold %d", got, want)
	}
	if _, err := os.Stat(filepath.Join("baselines", DMTF+".yaml")); err != nil || !table.Has(DMTF) {
		t.Errorf("the %s baseline is not held: %v", DMTF, err)
	}
}
