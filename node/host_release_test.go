// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package node

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/machine/vm"
)

// A release node opens its host's virtual machine through package vm, which refuses a program that is not there.
func TestReleaseHostOpens(t *testing.T) {
	cfg := levelsRig(t)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: filepath.Join(t.TempDir(), "absent")}, Directory: t.TempDir()}
	if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrHost) || !errors.Is(err, vm.ErrNoQEMU) {
		t.Errorf("the start = %v, want ErrHost naming the program", err)
	}
}

// A release node runs its host's process, with the directory and the computer that the node gives, and ends it with the node.
func TestReleaseHostRuns(t *testing.T) { hostEndsWithNode(t) }
