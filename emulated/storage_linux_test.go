// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildOnAFullDisk(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Every write to the device is refused as a full disk's is.
	if err := os.Symlink("/dev/full", filepath.Join(r.dir, "flash0.img.part")); err != nil {
		t.Fatal(err)
	}
	if err := build(r.dir, r.image, recipe(time.Minute), nil); !errors.Is(err, ErrStorage) || errors.Is(err, ErrDirectory) {
		t.Errorf("build: %v", err)
	}
}
