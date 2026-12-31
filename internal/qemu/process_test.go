// SPDX-License-Identifier: BSD-3-Clause

package qemu

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/process/group"
	"github.com/sineferro/libhootl/qemu/child"
)

// told is what the program says of itself over its monitor.
type told struct {
	Leads bool // its process group, which its reaper does if it has one
	Env   []string
}

// TestMain is the reaper and the program under it too, as this binary is run again.
func TestMain(m *testing.M) {
	group.Reaper()
	if len(os.Args) > 1 && os.Args[1] == "program" {
		if json.NewEncoder(os.NewFile(3, "monitor")).Encode(told{syscall.Getpgrp() == os.Getpid(), os.Environ()}) != nil {
			os.Exit(9)
		}
		select {}
	}
	os.Exit(m.Run())
}

// ran is what a program says that New runs.
func ran(t *testing.T) told {
	t.Helper()
	p, err := Start(child.Command{Path: os.Args[0], Args: []string{"program"}})
	if err != nil {
		t.Fatalf("the program did not start: %v", err)
	}
	t.Cleanup(func() { p.Finish(clock.Real(), nil) })
	var got told
	if err := json.NewDecoder(p.Monitor).Decode(&got); err != nil {
		t.Fatalf("the monitor: %v", err)
	}
	return got
}

// A shell set up for capture holds a BMC's credentials, which the program is not to inherit.
func TestEnvironment(t *testing.T) {
	t.Setenv("TYTO_PASSWORD", "fake-pass")
	t.Setenv("QEMU_TEST_KEPT", "1")
	env := ran(t).Env
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") }) {
		t.Error("the program inherits a TYTO_ variable")
	}
	if !slices.Contains(env, "QEMU_TEST_KEPT=1") {
		t.Error("the program does not inherit the rest of the environment")
	}
}
