// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
)

// runnable is the levels machine's settings, its host run by the fake program.
func runnable(t *testing.T) (rig, *qemutest.Program) {
	t.Helper()
	p := qemutest.NewProgram(t)
	cfg := levelsRig(t)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: p.Path, Code: p.Code, Vars: p.Vars, NoSandbox: qemutest.NoSandbox},
		Directory: filepath.Join(p.Root, "vms")}
	return cfg, p
}

// hostServed is a node that serves, its host's process running: the process, and what ends the node.
func hostServed(t *testing.T, cfg rig, p *qemutest.Program) (n *Node, host *qemutest.Proc, serve context.CancelFunc,
	done chan error) {
	t.Helper()
	n, err := cfg.New(t, clock.NewDriven(epoch))
	if err != nil {
		t.Fatal(err)
	}
	if proof := p.Next(); proof.Alive() {
		t.Fatal("the proof of the settings left its process")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(cancel)
	return n, p.Next(), cancel, done
}

func TestHostProcess(t *testing.T) {
	t.Run("Serve returning ends the host's process", func(t *testing.T) {
		cfg, p := runnable(t)
		_, host, cancel, done := hostServed(t, cfg, p)
		if !host.Alive() {
			t.Fatal("the host's process is not running")
		}
		cancel()
		if err := nodetest.Within(t, done); err != nil {
			t.Fatal(err)
		}
		if host.Alive() {
			t.Error("the host's process outlived the node")
		}
	})
	t.Run("Close of a node that never served ends it", func(t *testing.T) {
		cfg, p := runnable(t)
		n, err := cfg.New(t, clock.NewDriven(epoch))
		if err != nil {
			t.Fatal(err)
		}
		p.Next()
		host := p.Next()
		n.Close()
		if host.Alive() {
			t.Error("the host's process outlived the node")
		}
	})
	t.Run("a second node on the directory of the first refuses to start, naming the step", func(t *testing.T) {
		cfg, p := runnable(t)
		first, _, cancel, done := hostServed(t, cfg, p)
		defer func() { cancel(); nodetest.Within(t, done) }()
		_ = first
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrHost) || !errors.Is(err, vm.ErrInUse) {
			t.Errorf("a second node = %v, want ErrHost naming a directory in use", err)
		}
	})
	t.Run("a program that is not there refuses the start, naming the step", func(t *testing.T) {
		cfg, _ := runnable(t)
		cfg.Host.QEMU = filepath.Join(t.TempDir(), "absent")
		if _, err := cfg.New(t, clock.NewDriven(epoch)); !errors.Is(err, ErrHost) || !errors.Is(err, vm.ErrNoQEMU) {
			t.Errorf("the start = %v, want ErrHost naming the program", err)
		}
	})
}
