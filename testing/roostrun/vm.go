// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/platform"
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
