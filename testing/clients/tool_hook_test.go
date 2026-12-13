// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package clients_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sineferro/tyto/testing/clients"
)

func TestToolBuildCopiesOnlyToBuild(t *testing.T) {
	dir, cache := makeRoost(t, "probe", built, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	copies := 0
	clients.OnSourcesHashed(t, func() { copies++ })
	for range 2 {
		if _, err := installFrom(dir, "probe", cache); err != nil {
			t.Fatal(err)
		}
	}
	if copies != 1 {
		t.Fatalf("the sources were copied %d times for a build and a hit, want once", copies)
	}
}

func TestToolBuildSourcesChangedDuringTheCopy(t *testing.T) {
	dir, cache := makeRoost(t, "probe", built, map[string]string{"tool.sh": script}), filepath.Join(t.TempDir(), "cache")
	clients.OnSourcesHashed(t, func() {
		// the same size, other bytes: only the copy's own hash can tell
		other := []byte("#!/bin/sh\necho HELLO\n")
		if err := os.WriteFile(filepath.Join(dir, "tools", "probe", "tool.sh"), other, 0o750); err != nil {
			t.Error(err)
		}
	})
	if _, err := installFrom(dir, "probe", cache); !errors.Is(err, clients.ErrToolChanged) {
		t.Fatalf("InstallTool = %v, want %v", err, clients.ErrToolChanged)
	}
	if k, o := cached(t, cache); len(k) != 0 || len(o) != 0 {
		t.Fatalf("the cache holds %v and %v", k, o)
	}
}
