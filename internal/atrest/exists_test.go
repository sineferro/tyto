// SPDX-License-Identifier: BSD-3-Clause

package atrest_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
)

func TestOpenExists(t *testing.T) {
	isolate(t)
	dir := plainDir(t)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	if _, err := atrest.Open("", filepath.Join(dir, "new"), "x", now); err != nil {
		t.Fatal(err)
	}
	if _, err := atrest.Open("", filepath.Join(dir, "new"), "x", now); !errors.Is(err, atrest.ErrExists) {
		t.Errorf("a second Open of the same path: %v, want ErrExists", err)
	}
	if _, err := atrest.Open("", filepath.Join(dir, "other"), "a/b", now); err == nil || errors.Is(err, atrest.ErrExists) {
		t.Errorf("a refusal for another reason: %v, want a refusal that is not ErrExists", err)
	}
}
