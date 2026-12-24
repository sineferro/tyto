// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
	"github.com/sineferro/tyto/machine/vm"
)

// fakeHost stands in for the virtual machine of a node: it records the orders its host is given and how it was opened.
type fakeHost struct {
	*machinetest.Backend
	set    vm.Settings
	cfg    vm.Config
	closed atomic.Int32
	unmet  []string
}

func (f *fakeHost) Close() { f.closed.Add(1) }

func (f *fakeHost) Unmet() []string { return f.unmet }

func (f *fakeHost) tell(a machine.Act) machine.Result { return f.cfg.Tell(a) }

// fakes are the hosts the nodes of a test opened, in order.
type fakes struct {
	mu    sync.Mutex
	hosts []*fakeHost
}

func (fs *fakes) opened() []*fakeHost {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]*fakeHost(nil), fs.hosts...)
}

// adminOf is the body the operator listener answers 200 to.
func adminOf(t *testing.T, n *Node, method, path string) string {
	t.Helper()
	return adminWant(t, n, 200, method, path, "")
}

// hostCfg is the levels machine's settings with a host in a virtual machine.
func hostCfg(t *testing.T) rig {
	t.Helper()
	cfg := levelsRig(t)
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
	return cfg
}

// hostSettled advances the node's base clock past every transition that waits on it: the operator's advance is refused for
// a node whose host runs.
func hostSettled(t *testing.T, r *replay) {
	t.Helper()
	r.clk.Advance(time.Hour)
}

// hostsFaked has every node the test starts open a fake in place of a virtual machine, until the test ends.
func hostsFaked(t *testing.T) *fakes {
	t.Helper()
	fs := &fakes{}
	openVMWith(func(s vm.Settings, c vm.Config) (vm.Host, error) {
		f := &fakeHost{Backend: machinetest.NewBackend(), set: s, cfg: c}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		fs.hosts = append(fs.hosts, f)
		return f, nil
	})
	t.Cleanup(func() { openVMWith(nil) })
	return fs
}
