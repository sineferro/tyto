// SPDX-License-Identifier: BSD-3-Clause

// Package local reaches tyto's own test roost, whose artificial families the tests serve captures on.
package local

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/profile"
)

// TestRoostDir is the directory of tyto's own test roost.
func TestRoostDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "roost")
}

// TestRoost is the families of tyto's own test roost, beside tyto's own: the artificial ones its tests serve captures on.
func TestRoost(tb testing.TB) profile.Table {
	tb.Helper()
	table, err := roostdir.FamilyTable(TestRoostDir())
	if err != nil {
		tb.Fatal("the test roost does not load")
	}
	return table
}
