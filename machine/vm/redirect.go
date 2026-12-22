// SPDX-License-Identifier: BSD-3-Clause

package vm

import "strconv"

const (
	// redirectSlot is the PCI slot of the controller of the redirected ports, which no other device has.
	redirectSlot = 0x1c
	// redirectPorts is how many ports it has, whatever is joined, so that a port keeps its place in the guest.
	redirectPorts = "7"
)

// redirectArgs give the guest a USB controller of its own for the ports another program exports, and join the port i+1 of it
// to the socket socks[i], connecting again for as long as the process runs: the other side going is the device pulled out.
// A controller of their own leaves the ports of the images as they are. A process that does not join puts a chardev that
// leads nowhere behind each port, so that it proves the program can redirect without the other side seeing a host come and go.
func redirectArgs(socks []string, join bool) []string {
	if len(socks) == 0 {
		return nil
	}
	args := []string{"-device", "qemu-xhci,id=redir,addr=0x" + strconv.FormatInt(redirectSlot, 16) +
		",p2=" + redirectPorts + ",p3=" + redirectPorts}
	for i, path := range socks {
		port := strconv.Itoa(i + 1)
		chardev := "null,id=redir" + port
		if join {
			chardev = "socket,id=redir" + port + ",path=" + quote(path) + ",reconnect-ms=500"
		}
		args = append(args, "-chardev", chardev,
			"-device", "usb-redir,chardev=redir"+port+",bus=redir.0,port="+port)
	}
	return args
}
