// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/scenariofile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/guest"
)

// VMHost has each node run the host of its computer as a virtual machine of the program QEMU, booted from the guest image,
// which is built for a console on the first serial port: a machine whose host has its console on another is not applicable.
// The node's clock is real, and a scenario that takes an act such a node does not offer is not applicable either, judged
// before its node is made.
type VMHost struct {
	QEMU  string
	Image guest.Image
}

// padding is how much of the first disk lies past the guest's boot volume, for what the guest writes.
const padding = 8 << 20

// unoffered are the acts of the operator that a node with a VM does not offer: the console is the guest's, and its RTC
// follows no scale of the node's clock. The clock's advance is offered, as a wait on the real clock.
var unoffered = []string{"machine-console-write", "clock-scale"}

// onFirstPort says whether every host of the platform, where there is one, has its console on the first serial port, the
// guest's.
func onFirstPort(pl *platform.Platform) bool {
	if pl == nil {
		return true
	}
	for _, h := range pl.Hardware.Hosts {
		if h.ConsolePort != "" && h.ConsolePort != platform.FirstPort {
			return false
		}
	}
	return true
}

// serve judges what a VM cannot run before the node is made, and removes the node's directory once the node is closed,
// which the node's VM uses until then.
func (v *VMHost) serve(ctx context.Context, e *engine, s *scenariofile.Scenario, _ roostdir.Launch, rs *admission.Resolved) (
	Status, string, error) {
	if rep, ok := scenario.Unoffered(s, unoffered); ok {
		return NotApplicable, rep.Failure.String(), nil
	}
	if !onFirstPort(rs.Platform()) {
		return NotApplicable, whyConsole, nil
	}
	var n *served
	h, err := v.host()
	if err == nil {
		e.cleanup = append(e.cleanup, h.remove)
		n, err = serveOn(ctx, rs, clock.Real(), e.w.levelTo(e.m), func(c *node.Config) { c.Host = h.host })
	}
	if status, why := unserved(err); status != 0 {
		return status, why, nil
	}
	e.hold(n)
	if n.n.HostDisks() == 0 {
		return NotApplicable, whyNoDrive, nil
	}
	e.advance = vmAdvance(clock.Real(), n.n)
	status, why := e.schedule(s)
	return status, why, nil
}

// vmAdvance is the clock's advance on a node with a VM, where a wait's poll waits for the machine to come to rest, for no
// longer than its length.
func vmAdvance(clk clock.Clock, rest settler) func(context.Context, []byte, bool) (int, string, error) {
	return onClock(clk, func(ctx context.Context, by time.Duration) error { return waitSettled(ctx, clk, rest, by) })
}

// hosting is a node's VM directory, removed once the node is done with it.
type hosting struct {
	dir  string
	host *node.HostVM
}

// host makes the directory of one node, with the guest image as its first disk.
func (v *VMHost) host() (*hosting, error) {
	dir, err := os.MkdirTemp("", "roostrun-vm-")
	if err != nil {
		return nil, err
	}
	h := &hosting{dir: dir}
	data, err := os.ReadFile(v.Image.Path)
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "node-1"), 0o700)
	}
	if err == nil {
		//nolint:gosec // the directory is one this run made, and the name is fixed
		err = os.WriteFile(filepath.Join(dir, "node-1", "disk0.raw"), append(data, make([]byte, padding)...), 0o600)
	}
	if err != nil {
		h.remove()
		return nil, err
	}
	h.host = &node.HostVM{Settings: vm.Settings{QEMU: v.QEMU, Memory: 512, NoSandbox: runtime.GOOS != "linux"}, Directory: dir,
		Network: &vm.Network{TFTP: filepath.Dir(v.Image.Boot), Bootfile: filepath.Base(v.Image.Boot)}}
	return h, nil
}

func (h *hosting) remove() { _ = os.RemoveAll(h.dir) }
