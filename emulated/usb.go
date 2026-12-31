// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"path/filepath"
	"strconv"

	"github.com/sineferro/libhootl/qemu/child"
	"github.com/sineferro/roost/platform"
)

// usbSocket is where the emulator listens for the host that joins the exported port of its virtual hub.
func usbSocket(dir string, port int) string {
	return filepath.Join(dir, "usb"+strconv.Itoa(port)+".sock")
}

// usbArgs are the emulator's arguments that export the ports of the firmware's virtual hub: a controller of the emulator's
// own with the hub on it, and for each port a socket it listens at in dir, which a host's machine joins.
func usbArgs(r *platform.Recipe, dir string) ([]string, error) {
	if r.USB == nil {
		return nil, nil
	}
	args := []string{"-device", "usb-export-hc,id=usbhc",
		"-device", r.USB.Driver + ",vhub=" + child.Quote(r.USB.Hub) + ",bus=usbhc.0,port=1"}
	for port := 1; port <= r.USB.Ports; port++ {
		path := usbSocket(dir, port)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		id := "usb" + strconv.Itoa(port)
		args = append(args, "-chardev", "socket,id="+id+",path="+child.Quote(path)+",server=on,wait=off",
			"-device", "usb-redir-export,hc=usbhc,port=1."+strconv.Itoa(port)+",chardev="+id)
	}
	return args, nil
}

// USBSockets is where the emulator listens for each exported port of the virtual hub, the first port's first; none where
// the recipe exports none.
func (c *Controller) USBSockets() []string {
	if c.cfg.Recipe.USB == nil {
		return nil
	}
	out := make([]string, c.cfg.Recipe.USB.Ports)
	for i := range out {
		out[i] = usbSocket(c.cfg.Directory, i+1)
	}
	return out
}
