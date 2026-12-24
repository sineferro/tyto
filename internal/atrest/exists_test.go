// SPDX-License-Identifier: BSD-3-Clause

package atrest_test

import (
	"errors"
	"os"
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

func TestRetake(t *testing.T) {
	isolate(t)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	repo := workTree(t)
	made, err := atrest.Open("", filepath.Join(repo, "ignored", "out"), "x", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := atrest.Retake(made.Path); err != nil || got != made {
		t.Errorf("Retake of what Open made = %v, %v; want %v", got, err, made)
	}
	if err := os.Chmod(made.Path, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := atrest.Retake(made.Path); !errors.Is(err, atrest.ErrExists) {
		t.Errorf("Retake of a directory others may read: %v, want ErrExists", err)
	}
	tracked := filepath.Join(repo, "tracked", "out")
	if err := os.Mkdir(tracked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := atrest.Retake(tracked); err == nil {
		t.Error("Retake took a directory git does not ignore")
	}
}
